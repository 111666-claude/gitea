// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package git

import (
	"context"
	"fmt"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// MaintenanceWindowStatus is the lifecycle state of a branch maintenance window.
type MaintenanceWindowStatus string

const (
	MaintenanceWindowActive  MaintenanceWindowStatus = "active"
	MaintenanceWindowStopped MaintenanceWindowStatus = "stopped"
	MaintenanceWindowExpired MaintenanceWindowStatus = "expired"
)

var (
	// ErrBranchInMaintenanceWindow is returned when a write hits a branch covered by an
	// active window whose explicit maintainer allowlist does not contain the actor.
	ErrBranchInMaintenanceWindow = util.ErrorWrap(util.ErrPermissionDenied, "branch is in a maintenance window")
	// ErrMaintenanceWindowVersionConflict is returned by an optimistic-concurrency CAS.
	ErrMaintenanceWindowVersionConflict = util.ErrorWrap(util.ErrAlreadyExist, "maintenance window was modified concurrently")
	// ErrMaintenanceWindowNotFound is returned when no window row exists for the branch.
	ErrMaintenanceWindowNotFound = util.ErrorWrap(util.ErrNotExist, "maintenance window does not exist")
	// ErrMaintenanceWindowActiveExists is returned when starting a window while one is active.
	ErrMaintenanceWindowActiveExists = util.ErrorWrap(util.ErrAlreadyExist, "an active maintenance window already exists for the branch")
)

// BranchMaintenanceWindow is a time-bounded freeze overlay for one concrete branch.
//
// It is an additional gate on top of the ProtectedBranch rule: the window never
// mutates the rule. While active, every write to the branch is rejected unless the
// actor is in AllowedUserIDs. When the window is stopped or its end time passes, the
// gate simply stops applying, so protection configuration edits made before, during
// or after the window are never rolled back.
//
// There is at most one row per (RepoID, BranchName); a new window after a terminal
// one reuses the row and appends an event. Version is the optimistic lock for
// start/stop/update transitions.
type BranchMaintenanceWindow struct {
	ID             int64                   `xorm:"pk autoincr"`
	RepoID         int64                   `xorm:"UNIQUE(repo_branch) NOT NULL"`
	BranchName     string                  `xorm:"'branch_name' UNIQUE(repo_branch) VARCHAR(255) NOT NULL"`
	Status         MaintenanceWindowStatus `xorm:"VARCHAR(16) NOT NULL DEFAULT 'active'"`
	Version        int64                   `xorm:"NOT NULL DEFAULT 0"`
	StartUnix      timeutil.TimeStamp      `xorm:"NOT NULL"`
	EndUnix        timeutil.TimeStamp      `xorm:"NOT NULL"`
	AllowedUserIDs []int64                 `xorm:"JSON LONGTEXT"`
	Note           string                  `xorm:"VARCHAR(255)"`
	CreatedByID    int64                   `xorm:"NOT NULL DEFAULT 0"`
	StoppedByID    int64                   `xorm:"NOT NULL DEFAULT 0"`
	StoppedUnix    timeutil.TimeStamp
	CreatedUnix    timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix    timeutil.TimeStamp `xorm:"updated"`
}

func (*BranchMaintenanceWindow) TableName() string {
	return "branch_maintenance_window"
}

// IsActiveAt reports whether the window enforces at the given time.
func (w *BranchMaintenanceWindow) IsActiveAt(at time.Time) bool {
	if w == nil || w.Status != MaintenanceWindowActive {
		return false
	}
	now := timeutil.TimeStamp(at.Unix())
	return w.StartUnix <= now && now < w.EndUnix
}

// MaintenanceWindowAction is the kind of lifecycle transition recorded in the audit table.
type MaintenanceWindowAction string

const (
	MaintenanceWindowActionStart  MaintenanceWindowAction = "start"
	MaintenanceWindowActionUpdate MaintenanceWindowAction = "update"
	MaintenanceWindowActionStop   MaintenanceWindowAction = "stop"
	MaintenanceWindowActionExpire MaintenanceWindowAction = "expire"
)

// BranchMaintenanceWindowEvent is an append-only audit record of a window transition.
type BranchMaintenanceWindowEvent struct {
	ID          int64                   `xorm:"pk autoincr"`
	RepoID      int64                   `xorm:"INDEX NOT NULL"`
	WindowID    int64                   `xorm:"INDEX NOT NULL"`
	Action      MaintenanceWindowAction `xorm:"VARCHAR(16) NOT NULL"`
	ActorID     int64                   `xorm:"NOT NULL DEFAULT 0"` // zero means the system expiry reaper
	Version     int64                   `xorm:"NOT NULL DEFAULT 0"` // window version after the transition
	Message     string                  `xorm:"VARCHAR(255)"`
	Detail      string                  `xorm:"LONGTEXT JSON"`
	CreatedUnix timeutil.TimeStamp      `xorm:"created INDEX"`
}

func (*BranchMaintenanceWindowEvent) TableName() string {
	return "branch_maintenance_window_event"
}

func init() {
	db.RegisterModel(new(BranchMaintenanceWindow))
	db.RegisterModel(new(BranchMaintenanceWindowEvent))
}

// GetMaintenanceWindowByBranch returns the current window row for a concrete branch, or nil.
func GetMaintenanceWindowByBranch(ctx context.Context, repoID int64, branchName string) (*BranchMaintenanceWindow, error) {
	w, exist, err := db.Get[BranchMaintenanceWindow](ctx, builder.Eq{"repo_id": repoID, "branch_name": branchName})
	if err != nil {
		return nil, err
	} else if !exist {
		return nil, nil //nolint:nilnil // nil means no window row exists
	}
	return w, nil
}

// FindMaintenanceWindowsByRepo returns every window row of a repository, newest update first.
func FindMaintenanceWindowsByRepo(ctx context.Context, repoID int64) ([]*BranchMaintenanceWindow, error) {
	windows := make([]*BranchMaintenanceWindow, 0)
	err := db.GetEngine(ctx).Where("repo_id = ?", repoID).
		OrderBy("updated_unix DESC, id DESC").Find(&windows)
	return windows, err
}

// InsertMaintenanceWindow inserts a new window row.
func InsertMaintenanceWindow(ctx context.Context, w *BranchMaintenanceWindow) error {
	_, err := db.GetEngine(ctx).Insert(w)
	return err
}

// UpdateMaintenanceWindowCAS persists w with an optimistic version condition.
// expectedVersion is the version the caller loaded; w.Version is advanced to
// expectedVersion+1 and the UPDATE only matches the row while its version is unchanged.
// The returned affected count is zero when a concurrent transition won the race.
func UpdateMaintenanceWindowCAS(ctx context.Context, w *BranchMaintenanceWindow, expectedVersion int64) (int64, error) {
	w.Version = expectedVersion + 1
	affected, err := db.GetEngine(ctx).
		ID(w.ID).
		Where("repo_id = ? AND version = ?", w.RepoID, expectedVersion).
		AllCols().
		Update(w)
	if err != nil {
		return 0, fmt.Errorf("UpdateMaintenanceWindowCAS: %w", err)
	}
	return affected, nil
}

// FindDueActiveMaintenanceWindows returns active windows whose end time has passed.
func FindDueActiveMaintenanceWindows(ctx context.Context, nowUnix timeutil.TimeStamp) ([]*BranchMaintenanceWindow, error) {
	windows := make([]*BranchMaintenanceWindow, 0)
	err := db.GetEngine(ctx).
		Where("status = ? AND end_unix <= ?", MaintenanceWindowActive, nowUnix).
		Find(&windows)
	return windows, err
}

// InsertMaintenanceWindowEvent appends an audit event.
func InsertMaintenanceWindowEvent(ctx context.Context, e *BranchMaintenanceWindowEvent) error {
	_, err := db.GetEngine(ctx).Insert(e)
	return err
}

// FindMaintenanceWindowEventsByRepo returns the most recent audit events of a repository.
func FindMaintenanceWindowEventsByRepo(ctx context.Context, repoID int64, limit int) ([]*BranchMaintenanceWindowEvent, error) {
	events := make([]*BranchMaintenanceWindowEvent, 0)
	err := db.GetEngine(ctx).
		Where("repo_id = ?", repoID).
		OrderBy("id DESC").
		Limit(limit).
		Find(&events)
	return events, err
}
