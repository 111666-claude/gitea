// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package release

import (
	"context"
	"fmt"
	"time"

	git_model "gitea.dev/models/git"
	"gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	notify_service "gitea.dev/services/notify"
)

// maxScheduledReleasesPerRun bounds one cron pass; leftovers are picked up on the next run.
const maxScheduledReleasesPerRun = 100

// SetReleaseSchedule sets the one-time publication time of a draft release.
func SetReleaseSchedule(ctx context.Context, doer *user_model.User, rel *repo_model.Release, scheduledUnix timeutil.TimeStamp) error {
	if rel.IsTag || !rel.IsDraft {
		return util.NewInvalidArgumentErrorf("only draft releases can be scheduled")
	}
	if scheduledUnix <= 0 {
		return util.NewInvalidArgumentErrorf("scheduled publication time is required")
	}
	rel.ScheduledUnix = scheduledUnix
	rel.ScheduledByID = doer.ID
	return repo_model.UpdateReleaseSchedule(ctx, rel.ID, doer.ID, scheduledUnix)
}

// CancelReleaseSchedule removes a pending schedule while keeping the release a draft.
func CancelReleaseSchedule(ctx context.Context, rel *repo_model.Release) error {
	if rel.ScheduledUnix == 0 {
		return nil
	}
	rel.ScheduledUnix = 0
	rel.ScheduledByID = 0
	return repo_model.ClearReleaseSchedule(ctx, rel.ID)
}

// PublishDueScheduledReleases runs one pass over all due scheduled releases.
// It is the entry point of the "publish_scheduled_releases" cron task and is safe
// to invoke repeatedly: each release is claimed atomically and published at most once.
func PublishDueScheduledReleases(ctx context.Context) error {
	releases, err := repo_model.FindDueScheduledReleases(ctx, timeutil.TimeStampNow(), maxScheduledReleasesPerRun)
	if err != nil {
		return fmt.Errorf("FindDueScheduledReleases: %w", err)
	}

	var firstErr error
	for _, rel := range releases {
		if err := PublishScheduledRelease(ctx, rel); err != nil {
			log.Error("Publish scheduled release %d (%s): %v", rel.ID, rel.TagName, err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// PublishScheduledRelease publishes a single due scheduled release.
// Before the atomic claim it re-verifies the repository, the scheduler's release
// permission and the tag/target; the conditional claim then serializes this run
// against duplicate workers and a manual early publish. The public release event,
// notifications and webhooks are emitted only by the caller that wins the claim.
func PublishScheduledRelease(ctx context.Context, rel *repo_model.Release) error {
	now := timeutil.TimeStampNow()
	originalSchedule := rel.ScheduledUnix

	// Re-verify the repository still exists and accepts writes.
	if err := rel.LoadRepo(ctx); err != nil {
		if repo_model.IsErrRepoNotExist(err) {
			log.Warn("Scheduled release %d belongs to a missing repository, skipping", rel.ID)
			return nil
		}
		return fmt.Errorf("LoadRepo: %w", err)
	}
	if err := rel.Repo.MustNotBeArchived(); err != nil {
		log.Warn("Scheduled release %d: repository %d is archived, skipping: %v", rel.ID, rel.RepoID, err)
		return nil
	}

	// Re-verify the user who set the schedule still has release write permission.
	doer, err := scheduledPublisherDoer(ctx, rel)
	if err != nil {
		return err
	}
	perm, err := access.GetDoerRepoPermission(ctx, rel.Repo, doer)
	if err != nil {
		return fmt.Errorf("GetDoerRepoPermission: %w", err)
	}
	if !perm.CanWrite(unit.TypeReleases) {
		log.Warn("Scheduled release %d: scheduler %d no longer has write permission on releases of repo %d, skipping", rel.ID, doer.ID, rel.RepoID)
		return nil
	}

	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, rel.Repo)
	if err != nil {
		return fmt.Errorf("open repository: %w", err)
	}
	defer closer.Close()

	// Re-verify the tag/target before claiming: an existing tag must resolve, and a
	// missing tag is created from the target with the same protected-tag checks as
	// a manual publish.
	if err := verifyScheduledTag(ctx, gitRepo, doer, rel); err != nil {
		return err
	}

	claimed, err := repo_model.ClaimScheduledReleasePublish(ctx, rel.ID, now)
	if err != nil {
		return fmt.Errorf("claim scheduled release: %w", err)
	}
	if !claimed {
		// Another worker or a manual early publish already transitioned this draft.
		log.Trace("Scheduled release %d was already published or cancelled", rel.ID)
		return nil
	}

	rel.IsDraft = false
	rel.ScheduledUnix = 0
	rel.PublishedUnix = now

	failAndRollback := func(cause error) error {
		if rbErr := repo_model.RollbackScheduledReleaseClaim(ctx, rel.ID, originalSchedule); rbErr != nil {
			log.Error("Rollback scheduled release claim %d failed: %v (original error: %v)", rel.ID, rbErr, cause)
		}
		return cause
	}

	// createTag creates the tag if it does not exist yet and fills sha/commits/dates;
	// it also emits the tag ref push notifications, guarded by git tag existence.
	if err := createTag(ctx, gitRepo, doer, rel, ""); err != nil {
		return failAndRollback(fmt.Errorf("createTag: %w", err))
	}

	if err := repo_model.UpdateRelease(ctx, rel); err != nil {
		return failAndRollback(fmt.Errorf("UpdateRelease: %w", err))
	}

	if err := UpdateLatestRelease(ctx, rel.Repo, rel, false, api.MakeLatest("")); err != nil {
		return failAndRollback(fmt.Errorf("UpdateLatestRelease: %w", err))
	}

	// Exactly one NewRelease fanout per claimed transition: activity event,
	// release notifications and release webhooks all originate here.
	notify_service.NewRelease(ctx, doer, rel)
	log.Info("Published scheduled release %d (%s) of repo %d at %s", rel.ID, rel.TagName, rel.RepoID, now.AsTime().Format("2006-01-02 15:04:05"))
	return nil
}

func scheduledPublisherDoer(ctx context.Context, rel *repo_model.Release) (*user_model.User, error) {
	if rel.ScheduledByID > 0 {
		scheduler, err := user_model.GetUserByID(ctx, rel.ScheduledByID)
		if err == nil {
			return scheduler, nil
		}
		if !user_model.IsErrUserNotExist(err) {
			return nil, fmt.Errorf("GetUserByID(scheduler): %w", err)
		}
		log.Warn("Scheduled release %d: scheduler %d no longer exists, falling back to publisher %d", rel.ID, rel.ScheduledByID, rel.PublisherID)
	}
	if rel.Publisher != nil {
		return rel.Publisher, nil
	}
	if rel.PublisherID > 0 {
		publisher, err := user_model.GetUserByID(ctx, rel.PublisherID)
		if err == nil {
			return publisher, nil
		}
		if !user_model.IsErrUserNotExist(err) {
			return nil, fmt.Errorf("GetUserByID(publisher): %w", err)
		}
	}
	return user_model.NewGhostUser(), nil
}

// verifyScheduledTag performs the tag/target checks that a publish would enforce,
// so a claim is not consumed by a release that cannot be published.
func verifyScheduledTag(ctx context.Context, gitRepo *git.Repository, doer *user_model.User, rel *repo_model.Release) error {
	if git.IsTagExist(ctx, rel.Repo, rel.TagName) {
		return nil
	}

	protectedTags, err := git_model.GetProtectedTags(ctx, rel.Repo.ID)
	if err != nil {
		return fmt.Errorf("GetProtectedTags: %w", err)
	}
	isAllowed, err := git_model.IsUserAllowedToControlTag(ctx, protectedTags, rel.TagName, doer.ID)
	if err != nil {
		return err
	}
	if !isAllowed {
		return ErrProtectedTagName{TagName: rel.TagName}
	}

	target := util.IfZero(rel.Target, rel.Repo.DefaultBranch)
	if _, err := gitRepo.GetCommit(ctx, target); err != nil {
		return fmt.Errorf("target commit %q: %w", target, err)
	}
	return nil
}

// ScheduledTimeFromOption converts an API schedule option. A present option with a
// nil value means the schedule is explicitly cancelled; a missing option leaves
// the existing schedule untouched.
func ScheduledTimeFromOption(value optional.Option[*time.Time]) (scheduledUnix timeutil.TimeStamp, hasValue, cancel bool) {
	if !value.Has() {
		return 0, false, false
	}
	t := value.Value()
	if t == nil {
		return 0, true, true
	}
	return timeutil.TimeStamp(t.Unix()), true, false
}
