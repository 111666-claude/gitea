// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"testing"

	"gitea.dev/modelmigration/migrationtest"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type releaseBeforeMigration struct {
	ID      int64 `xorm:"pk autoincr"`
	RepoID  int64
	TagName string
	IsDraft bool
}

func (releaseBeforeMigration) TableName() string { return "release" }

type releaseAfterMigration struct {
	ID            int64              `xorm:"pk"`
	ScheduledUnix timeutil.TimeStamp `xorm:"scheduled_unix"`
	ScheduledByID int64              `xorm:"scheduled_by_id"`
}

func (releaseAfterMigration) TableName() string { return "release" }

func TestAddScheduledPublishToRelease(t *testing.T) {
	x, deferrable := migrationtest.PrepareTestEnv(t, 0, new(releaseBeforeMigration))
	defer deferrable()
	if x == nil || t.Failed() {
		return
	}

	_, err := x.Insert(&releaseBeforeMigration{RepoID: 1, TagName: "v1.0", IsDraft: true})
	require.NoError(t, err)

	require.NoError(t, AddScheduledPublishToRelease(t.Context(), x))

	var got releaseAfterMigration
	has, err := x.ID(1).Get(&got)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, timeutil.TimeStamp(0), got.ScheduledUnix)
	assert.Equal(t, int64(0), got.ScheduledByID)
}
