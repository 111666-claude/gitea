// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

// FindDueScheduledReleases returns draft releases whose one-time schedule has come due.
// Only real releases (is_tag=false) are scheduled, never pure tag rows.
func FindDueScheduledReleases(ctx context.Context, now timeutil.TimeStamp, limit int) ([]*Release, error) {
	var releases []*Release
	err := db.GetEngine(ctx).
		Where("is_draft = ? AND is_tag = ? AND scheduled_unix > 0 AND scheduled_unix <= ?", true, false, now).
		OrderBy("scheduled_unix ASC, id ASC").
		Limit(limit).
		Find(&releases)
	return releases, err
}

// UpdateReleaseSchedule sets or clears the schedule columns of a release.
func UpdateReleaseSchedule(ctx context.Context, releaseID, scheduledByID int64, scheduledUnix timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).
		ID(releaseID).
		Cols("scheduled_unix", "scheduled_by_id").
		Update(&Release{ScheduledUnix: scheduledUnix, ScheduledByID: scheduledByID})
	return err
}

// ClearReleaseSchedule removes the schedule without changing the draft state.
func ClearReleaseSchedule(ctx context.Context, releaseID int64) error {
	return UpdateReleaseSchedule(ctx, releaseID, 0, 0)
}

// ClaimScheduledReleasePublish atomically transitions a due scheduled draft into the
// published state. The conditional UPDATE is the serialization point for duplicate
// workers and a manual early publish: only the caller whose row matches wins and is
// responsible for the publication side effects (events, notifications, webhooks).
// It returns claimed=false when the release was already published or its schedule
// was cancelled before this caller got there.
func ClaimScheduledReleasePublish(ctx context.Context, releaseID int64, now timeutil.TimeStamp) (bool, error) {
	affected, err := db.GetEngine(ctx).
		ID(releaseID).
		Where("is_draft = ? AND scheduled_unix > 0 AND scheduled_unix <= ?", true, now).
		Cols("is_draft", "published_unix", "scheduled_unix").
		Update(&Release{
			IsDraft:       false,
			PublishedUnix: now,
			ScheduledUnix: 0,
		})
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

// RollbackScheduledReleaseClaim restores a claimed release to its scheduled draft
// state after publication finalization failed, so a later run can retry it.
func RollbackScheduledReleaseClaim(ctx context.Context, releaseID int64, scheduledUnix timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).
		ID(releaseID).
		Where("is_draft = ? AND scheduled_unix = ?", false, 0).
		Cols("is_draft", "published_unix", "scheduled_unix").
		Update(&Release{
			IsDraft:       true,
			PublishedUnix: 0,
			ScheduledUnix: scheduledUnix,
		})
	return err
}
