// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package git

import (
	"testing"
	"time"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBranchMaintenanceWindowIsActiveAt(t *testing.T) {
	start := time.Unix(1_700_000_000, 0).UTC()
	end := start.Add(time.Hour)
	w := &BranchMaintenanceWindow{
		Status:    MaintenanceWindowActive,
		StartUnix: timeutil.TimeStamp(start.Unix()),
		EndUnix:   timeutil.TimeStamp(end.Unix()),
	}

	assert.False(t, w.IsActiveAt(start.Add(-time.Second)), "before start is inactive")
	assert.True(t, w.IsActiveAt(start), "at start is active")
	assert.True(t, w.IsActiveAt(start.Add(30*time.Minute)), "inside window is active")
	assert.False(t, w.IsActiveAt(end), "at end is already recovered")
	assert.False(t, w.IsActiveAt(end.Add(time.Second)), "after end is inactive")

	w.Status = MaintenanceWindowStopped
	assert.False(t, w.IsActiveAt(start.Add(30*time.Minute)), "stopped window is inactive even inside the range")
	w.Status = MaintenanceWindowExpired
	assert.False(t, w.IsActiveAt(start.Add(30*time.Minute)), "expired window is inactive")
	assert.False(t, (*BranchMaintenanceWindow)(nil).IsActiveAt(start), "nil window is inactive")
}

func TestBranchMaintenanceWindowCASAndEvents(t *testing.T) {
	unittest.PrepareTestEnv(t)
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})

	branchName := "unit-maintenance-cas"
	// Clean up any leftover row from a previous run.
	_, err := db.GetEngine(t.Context()).Where("repo_id = ? AND branch_name = ?", repo.ID, branchName).
		Delete(&BranchMaintenanceWindow{})
	require.NoError(t, err)

	now := time.Now()
	w := &BranchMaintenanceWindow{
		RepoID:         repo.ID,
		BranchName:     branchName,
		Status:         MaintenanceWindowActive,
		Version:        1,
		StartUnix:      timeutil.TimeStamp(now.Unix()),
		EndUnix:        timeutil.TimeStamp(now.Add(time.Hour).Unix()),
		AllowedUserIDs: []int64{2},
		CreatedByID:    2,
	}
	require.NoError(t, InsertMaintenanceWindow(t.Context(), w))
	require.NotZero(t, w.ID)

	loaded, err := GetMaintenanceWindowByBranch(t.Context(), repo.ID, branchName)
	require.NoError(t, err)
	require.Equal(t, int64(1), loaded.Version)

	// A stale version condition must not update anything.
	stale := *loaded
	stale.Note = "stale edit"
	affected, err := UpdateMaintenanceWindowCAS(t.Context(), &stale, 99)
	require.NoError(t, err)
	assert.Equal(t, int64(0), affected)

	// The correct version advances the row and bumps the version.
	loaded.Note = "concurrent-safe edit"
	affected, err = UpdateMaintenanceWindowCAS(t.Context(), loaded, 1)
	require.NoError(t, err)
	assert.Equal(t, int64(1), affected)
	assert.Equal(t, int64(2), loaded.Version)

	reloaded, err := GetMaintenanceWindowByBranch(t.Context(), repo.ID, branchName)
	require.NoError(t, err)
	assert.Equal(t, int64(2), reloaded.Version)
	assert.Equal(t, "concurrent-safe edit", reloaded.Note)

	require.NoError(t, InsertMaintenanceWindowEvent(t.Context(), &BranchMaintenanceWindowEvent{
		RepoID:   repo.ID,
		WindowID: w.ID,
		Action:   MaintenanceWindowActionStart,
		ActorID:  2,
		Version:  1,
		Message:  "Started maintenance window",
	}))
	events, err := FindMaintenanceWindowEventsByRepo(t.Context(), repo.ID, 50)
	require.NoError(t, err)
	require.NotEmpty(t, events)
	assert.Equal(t, MaintenanceWindowActionStart, events[0].Action)
	assert.Equal(t, w.ID, events[0].WindowID)
	assert.Equal(t, int64(1), events[0].Version)
}
