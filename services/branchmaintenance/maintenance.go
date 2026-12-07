// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package branchmaintenance implements expirable maintenance windows that freeze
// writes to one concrete branch while allowing an explicit maintainer allowlist.
package branchmaintenance

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
)

// NowFunc is the clock used by window lifecycle and enforcement. Tests replace it
// with test.MockVariableValue to freeze time deterministically.
var NowFunc = time.Now

const maxNoteLength = 255

// WindowOptions describes a window to start (or re-start after a terminal state).
type WindowOptions struct {
	BranchName     string
	Start          time.Time // zero means the current time
	End            time.Time // required and must be after Start and in the future
	AllowedUserIDs []int64   // explicit maintainers who may keep writing during the window
	Note           string
}

// UpdateWindowOptions describes a concurrent-safe full update of the mutable fields.
type UpdateWindowOptions struct {
	ExpectedVersion int64
	End             time.Time
	AllowedUserIDs  []int64
	Note            string
}

// CheckWriteAllowed returns nil when the actor may write to the branch. An active
// window rejects every actor except the explicitly designated maintainers. The
// check is an additional gate; the ordinary branch protection checks still run.
func CheckWriteAllowed(ctx context.Context, repoID int64, branchName string, doer *user_model.User) error {
	window, err := git_model.GetMaintenanceWindowByBranch(ctx, repoID, branchName)
	if err != nil {
		return fmt.Errorf("GetMaintenanceWindowByBranch: %w", err)
	}
	if window == nil || !window.IsActiveAt(NowFunc()) {
		return nil
	}
	if doer != nil && slices.Contains(window.AllowedUserIDs, doer.ID) {
		return nil
	}
	return util.ErrorWrap(git_model.ErrBranchInMaintenanceWindow,
		"Branch %q is frozen by a maintenance window until %s; only the designated maintainers can write",
		branchName, window.EndUnix.AsTime().Format("2006-01-02 15:04 MST"))
}

// ListWindows returns all window rows of a repository.
func ListWindows(ctx context.Context, repoID int64) ([]*git_model.BranchMaintenanceWindow, error) {
	return git_model.FindMaintenanceWindowsByRepo(ctx, repoID)
}

// ListEvents returns the recent window audit events of a repository.
func ListEvents(ctx context.Context, repoID int64, limit int) ([]*git_model.BranchMaintenanceWindowEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	return git_model.FindMaintenanceWindowEventsByRepo(ctx, repoID, limit)
}

// StartWindow creates the window for a branch or reactivates the terminal row of
// that branch. An already active window is rejected; use UpdateWindow/StopWindow.
func StartWindow(ctx context.Context, repo *repo_model.Repository, actor *user_model.User, opts WindowOptions) (*git_model.BranchMaintenanceWindow, error) {
	if actor == nil || actor.ID == 0 {
		return nil, util.NewInvalidArgumentErrorf("maintenance window requires an actor")
	}
	if err := repo.MustNotBeArchived(); err != nil {
		return nil, err
	}
	branchName, err := normalizeBranchName(opts.BranchName)
	if err != nil {
		return nil, err
	}
	now := NowFunc()
	start := opts.Start
	if start.IsZero() {
		start = now
	}
	if err := validateTimeRange(start, opts.End, now); err != nil {
		return nil, err
	}
	allowedUserIDs, err := resolveMaintainerIDs(ctx, repo, opts.AllowedUserIDs)
	if err != nil {
		return nil, err
	}
	note := util.TruncateRunes(strings.TrimSpace(opts.Note), maxNoteLength)

	var window *git_model.BranchMaintenanceWindow
	err = db.WithTx(ctx, func(ctx context.Context) error {
		existing, err := git_model.GetMaintenanceWindowByBranch(ctx, repo.ID, branchName)
		if err != nil {
			return err
		}
		if existing != nil && existing.Status == git_model.MaintenanceWindowActive {
			return git_model.ErrMaintenanceWindowActiveExists
		}

		if existing == nil {
			w := &git_model.BranchMaintenanceWindow{
				RepoID:         repo.ID,
				BranchName:     branchName,
				Status:         git_model.MaintenanceWindowActive,
				Version:        1,
				StartUnix:      timeutil.TimeStamp(start.Unix()),
				EndUnix:        timeutil.TimeStamp(opts.End.Unix()),
				AllowedUserIDs: allowedUserIDs,
				Note:           note,
				CreatedByID:    actor.ID,
			}
			if err := git_model.InsertMaintenanceWindow(ctx, w); err != nil {
				return fmt.Errorf("InsertMaintenanceWindow: %w", err)
			}
			window = w
			return recordEvent(ctx, w, git_model.MaintenanceWindowActionStart, actor.ID, "Started maintenance window", nil)
		}

		// Reuse the row: a new window after stop/expiry keeps the history in the event table.
		expectedVersion := existing.Version
		existing.Status = git_model.MaintenanceWindowActive
		existing.StartUnix = timeutil.TimeStamp(start.Unix())
		existing.EndUnix = timeutil.TimeStamp(opts.End.Unix())
		existing.AllowedUserIDs = allowedUserIDs
		existing.Note = note
		existing.StoppedByID = 0
		existing.StoppedUnix = 0
		affected, err := git_model.UpdateMaintenanceWindowCAS(ctx, existing, expectedVersion)
		if err != nil {
			return err
		}
		if affected == 0 {
			return git_model.ErrMaintenanceWindowVersionConflict
		}
		window = existing
		return recordEvent(ctx, window, git_model.MaintenanceWindowActionStart, actor.ID, "Started maintenance window", nil)
	})
	if err != nil {
		return nil, err
	}

	recordPlatformAudit(ctx, actor, repo, audit_model.RepositoryBranchMaintenanceStart, window)
	return window, nil
}

// UpdateWindow applies a full mutable-field update with an optimistic version condition.
func UpdateWindow(ctx context.Context, repo *repo_model.Repository, actor *user_model.User, branchName string, opts UpdateWindowOptions) (*git_model.BranchMaintenanceWindow, error) {
	if actor == nil || actor.ID == 0 {
		return nil, util.NewInvalidArgumentErrorf("maintenance window requires an actor")
	}
	if err := repo.MustNotBeArchived(); err != nil {
		return nil, err
	}
	branchName, err := normalizeBranchName(branchName)
	if err != nil {
		return nil, err
	}
	now := NowFunc()
	if err := validateTimeRange(now, opts.End, now); err != nil {
		return nil, err
	}
	allowedUserIDs, err := resolveMaintainerIDs(ctx, repo, opts.AllowedUserIDs)
	if err != nil {
		return nil, err
	}
	note := util.TruncateRunes(strings.TrimSpace(opts.Note), maxNoteLength)

	var window *git_model.BranchMaintenanceWindow
	err = db.WithTx(ctx, func(ctx context.Context) error {
		existing, err := git_model.GetMaintenanceWindowByBranch(ctx, repo.ID, branchName)
		if err != nil {
			return err
		}
		if existing == nil {
			return git_model.ErrMaintenanceWindowNotFound
		}
		if existing.Status != git_model.MaintenanceWindowActive {
			return util.NewInvalidArgumentErrorf("maintenance window for branch %q is not active; start a new window instead", branchName)
		}
		if existing.Version != opts.ExpectedVersion {
			return git_model.ErrMaintenanceWindowVersionConflict
		}

		existing.EndUnix = timeutil.TimeStamp(opts.End.Unix())
		existing.AllowedUserIDs = allowedUserIDs
		existing.Note = note
		affected, err := git_model.UpdateMaintenanceWindowCAS(ctx, existing, opts.ExpectedVersion)
		if err != nil {
			return err
		}
		if affected == 0 {
			return git_model.ErrMaintenanceWindowVersionConflict
		}
		window = existing
		return recordEvent(ctx, window, git_model.MaintenanceWindowActionUpdate, actor.ID, "Updated maintenance window", map[string]any{
			"expected_version": opts.ExpectedVersion,
		})
	})
	if err != nil {
		return nil, err
	}

	recordPlatformAudit(ctx, actor, repo, audit_model.RepositoryBranchMaintenanceUpdate, window)
	return window, nil
}

// StopWindow ends an active window early. The version condition guards concurrent stops/edits.
func StopWindow(ctx context.Context, repo *repo_model.Repository, actor *user_model.User, branchName string, expectedVersion int64) (*git_model.BranchMaintenanceWindow, error) {
	if actor == nil || actor.ID == 0 {
		return nil, util.NewInvalidArgumentErrorf("maintenance window requires an actor")
	}
	if err := repo.MustNotBeArchived(); err != nil {
		return nil, err
	}
	branchName, err := normalizeBranchName(branchName)
	if err != nil {
		return nil, err
	}

	var window *git_model.BranchMaintenanceWindow
	err = db.WithTx(ctx, func(ctx context.Context) error {
		existing, err := git_model.GetMaintenanceWindowByBranch(ctx, repo.ID, branchName)
		if err != nil {
			return err
		}
		if existing == nil {
			return git_model.ErrMaintenanceWindowNotFound
		}
		if existing.Status != git_model.MaintenanceWindowActive {
			return util.NewInvalidArgumentErrorf("maintenance window for branch %q is not active", branchName)
		}
		if existing.Version != expectedVersion {
			return git_model.ErrMaintenanceWindowVersionConflict
		}

		nowUnix := timeutil.TimeStamp(NowFunc().Unix())
		existing.Status = git_model.MaintenanceWindowStopped
		existing.StoppedByID = actor.ID
		existing.StoppedUnix = nowUnix
		affected, err := git_model.UpdateMaintenanceWindowCAS(ctx, existing, expectedVersion)
		if err != nil {
			return err
		}
		if affected == 0 {
			return git_model.ErrMaintenanceWindowVersionConflict
		}
		window = existing
		return recordEvent(ctx, window, git_model.MaintenanceWindowActionStop, actor.ID, "Stopped maintenance window", nil)
	})
	if err != nil {
		return nil, err
	}

	recordPlatformAudit(ctx, actor, repo, audit_model.RepositoryBranchMaintenanceStop, window)
	return window, nil
}

// ExpireDueWindows flips active windows whose end time has passed to expired and
// records the system audit event. Enforcement is time-based and does not depend on
// this reaper; the reaper only keeps the persisted state and audit trail accurate.
// It returns the number of windows transitioned.
func ExpireDueWindows(ctx context.Context) (int, error) {
	now := NowFunc()
	due, err := git_model.FindDueActiveMaintenanceWindows(ctx, timeutil.TimeStamp(now.Unix()))
	if err != nil {
		return 0, err
	}
	expired := 0
	for _, window := range due {
		transitioned := false
		err := db.WithTx(ctx, func(ctx context.Context) error {
			expectedVersion := window.Version
			window.Status = git_model.MaintenanceWindowExpired
			affected, err := git_model.UpdateMaintenanceWindowCAS(ctx, window, expectedVersion)
			if err != nil {
				return err
			}
			if affected == 0 {
				return nil // a concurrent stop/update won the race
			}
			if err := recordEvent(ctx, window, git_model.MaintenanceWindowActionExpire, 0, "Maintenance window expired", nil); err != nil {
				return err
			}
			transitioned = true
			return nil
		})
		if err != nil {
			return expired, err
		}
		if transitioned {
			expired++
			repo, err := repo_model.GetRepositoryByID(ctx, window.RepoID)
			if err != nil {
				return expired, err
			}
			recordPlatformAudit(ctx, &user_model.User{ID: 0, Name: "system"}, repo, audit_model.RepositoryBranchMaintenanceExpire, window)
		}
	}
	return expired, nil
}

func normalizeBranchName(branchName string) (string, error) {
	branchName = strings.TrimSpace(branchName)
	if branchName == "" || len(branchName) > 255 {
		return "", util.NewInvalidArgumentErrorf("invalid branch name for maintenance window")
	}
	if strings.ContainsAny(branchName, "\x00\n\r") {
		return "", util.NewInvalidArgumentErrorf("invalid branch name for maintenance window")
	}
	return branchName, nil
}

func validateTimeRange(start, end, now time.Time) error {
	if end.IsZero() {
		return util.NewInvalidArgumentErrorf("maintenance window end time is required")
	}
	if !end.After(start) {
		return util.NewInvalidArgumentErrorf("maintenance window end time must be after the start time")
	}
	if !end.After(now) {
		return util.NewInvalidArgumentErrorf("maintenance window end time must be in the future")
	}
	return nil
}

// resolveMaintainerIDs validates that every designated maintainer exists and has
// code write access to the repository, then returns a sorted deduplicated list.
func resolveMaintainerIDs(ctx context.Context, repo *repo_model.Repository, userIDs []int64) ([]int64, error) {
	seen := make(map[int64]struct{}, len(userIDs))
	ids := make([]int64, 0, len(userIDs))
	for _, userID := range userIDs {
		if userID == 0 {
			continue
		}
		if _, ok := seen[userID]; ok {
			continue
		}
		seen[userID] = struct{}{}
		user, err := user_model.GetUserByID(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("GetUserByID(%d): %w", userID, err)
		}
		if !user.IsActive || user.ProhibitLogin {
			return nil, util.NewInvalidArgumentErrorf("maintenance maintainer %s is not active", user.Name)
		}
		canWrite, err := access_model.HasAccessUnit(ctx, user, repo, unit.TypeCode, perm.AccessModeWrite)
		if err != nil {
			return nil, fmt.Errorf("HasAccessUnit(%s): %w", user.Name, err)
		}
		if !canWrite {
			return nil, util.NewInvalidArgumentErrorf("maintenance maintainer %s does not have write access to %s", user.Name, repo.FullName())
		}
		ids = append(ids, userID)
	}
	slices.Sort(ids)
	return ids, nil
}

func windowDetail(window *git_model.BranchMaintenanceWindow, extra map[string]any) string {
	detail := map[string]any{
		"status":           string(window.Status),
		"version":          window.Version,
		"start_unix":       window.StartUnix,
		"end_unix":         window.EndUnix,
		"allowed_user_ids": window.AllowedUserIDs,
		"note":             window.Note,
	}
	maps.Copy(detail, extra)
	b, err := json.Marshal(detail)
	if err != nil {
		return ""
	}
	return string(b)
}

func recordEvent(ctx context.Context, window *git_model.BranchMaintenanceWindow, action git_model.MaintenanceWindowAction, actorID int64, message string, extra map[string]any) error {
	return git_model.InsertMaintenanceWindowEvent(ctx, &git_model.BranchMaintenanceWindowEvent{
		RepoID:      window.RepoID,
		WindowID:    window.ID,
		Action:      action,
		ActorID:     actorID,
		Version:     window.Version,
		Message:     util.TruncateRunes(message, 255),
		Detail:      windowDetail(window, extra),
		CreatedUnix: timeutil.TimeStamp(NowFunc().Unix()),
	})
}

func recordPlatformAudit(ctx context.Context, actor *user_model.User, repo *repo_model.Repository, action audit_model.Action, window *git_model.BranchMaintenanceWindow) {
	audit.RecordAs(ctx, actor, action, repo,
		"rule", window.BranchName,
		"end_at", window.EndUnix.AsTime().Format(time.RFC3339),
		"version", window.Version,
		"allowed_user_ids", fmt.Sprint(window.AllowedUserIDs),
	)
}
