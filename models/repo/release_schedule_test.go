// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScheduledReleaseClaim(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	now := timeutil.TimeStamp(1_800_000_000)
	mkRelease := func(tag string, draft bool, scheduled timeutil.TimeStamp) *Release {
		return &Release{
			RepoID:        1,
			PublisherID:   2,
			TagName:       tag,
			LowerTagName:  tag,
			Title:         tag,
			IsDraft:       draft,
			IsTag:         false,
			ScheduledUnix: scheduled,
			ScheduledByID: 2,
			CreatedUnix:   now,
		}
	}

	due := mkRelease("sched-claim-due", true, now-60)
	future := mkRelease("sched-claim-future", true, now+3600)
	published := mkRelease("sched-claim-published", false, 0)
	cancelled := mkRelease("sched-claim-cancelled", true, 0)
	for _, rel := range []*Release{due, future, published, cancelled} {
		require.NoError(t, db.Insert(t.Context(), rel))
		t.Cleanup(func() { _, _ = db.DeleteByID[Release](t.Context(), rel.ID) })
	}

	// Only the due scheduled draft is selected.
	dueRels, err := FindDueScheduledReleases(t.Context(), now, 100)
	require.NoError(t, err)
	var foundDue bool
	for _, rel := range dueRels {
		if rel.ID == due.ID {
			foundDue = true
		}
		assert.NotEqual(t, future.ID, rel.ID)
		assert.NotEqual(t, published.ID, rel.ID)
		assert.NotEqual(t, cancelled.ID, rel.ID)
	}
	assert.True(t, foundDue)

	// A future schedule cannot be claimed yet.
	won, err := ClaimScheduledReleasePublish(t.Context(), future.ID, now)
	require.NoError(t, err)
	assert.False(t, won)
	futureRel, err := GetReleaseByID(t.Context(), future.ID)
	require.NoError(t, err)
	assert.True(t, futureRel.IsDraft)
	assert.Equal(t, now+3600, futureRel.ScheduledUnix)

	// The due release is claimed exactly once: a duplicate claim loses.
	won, err = ClaimScheduledReleasePublish(t.Context(), due.ID, now)
	require.NoError(t, err)
	assert.True(t, won)
	won, err = ClaimScheduledReleasePublish(t.Context(), due.ID, now)
	require.NoError(t, err)
	assert.False(t, won)

	dueRel, err := GetReleaseByID(t.Context(), due.ID)
	require.NoError(t, err)
	assert.False(t, dueRel.IsDraft)
	assert.Equal(t, timeutil.TimeStamp(0), dueRel.ScheduledUnix)
	assert.Equal(t, now, dueRel.PublishedUnix)

	// After the claim the row is no longer due.
	dueRels, err = FindDueScheduledReleases(t.Context(), now+7200, 100)
	require.NoError(t, err)
	for _, rel := range dueRels {
		assert.NotEqual(t, due.ID, rel.ID)
	}

	// Clearing a schedule keeps the draft.
	require.NoError(t, ClearReleaseSchedule(t.Context(), future.ID))
	futureRel, err = GetReleaseByID(t.Context(), future.ID)
	require.NoError(t, err)
	assert.True(t, futureRel.IsDraft)
	assert.Equal(t, timeutil.TimeStamp(0), futureRel.ScheduledUnix)
	assert.Equal(t, int64(0), futureRel.ScheduledByID)
}
