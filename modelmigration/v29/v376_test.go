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

type collaborationBeforeMigration struct {
	ID     int64 `xorm:"pk autoincr"`
	RepoID int64
	UserID int64
	Mode   int
}

func (collaborationBeforeMigration) TableName() string { return "collaboration" }

type collaborationAfterMigration struct {
	ID          int64              `xorm:"pk"`
	ExpiredUnix timeutil.TimeStamp `xorm:"expired_unix"`
}

func (collaborationAfterMigration) TableName() string { return "collaboration" }

func TestAddExpiredUnixToCollaboration(t *testing.T) {
	x, deferrable := migrationtest.PrepareTestEnv(t, 0, new(collaborationBeforeMigration))
	defer deferrable()
	if x == nil || t.Failed() {
		return
	}

	_, err := x.Insert(&collaborationBeforeMigration{RepoID: 1, UserID: 2, Mode: 2})
	require.NoError(t, err)

	require.NoError(t, AddExpiredUnixToCollaboration(t.Context(), x))

	var got collaborationAfterMigration
	has, err := x.ID(1).Get(&got)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, timeutil.TimeStamp(0), got.ExpiredUnix)
}
