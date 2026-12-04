// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// legacyProjectBoard maps onto the project_board table without the new sort columns.
type legacyProjectBoard struct {
	ID        int64 `xorm:"pk autoincr"`
	Title     string
	ProjectID int64
}

func (legacyProjectBoard) TableName() string { return "project_board" }

func TestAddSortSettingsToProjectBoard(t *testing.T) {
	type ProjectBoardAfter struct {
		ID                int64 `xorm:"pk autoincr"`
		SortMode          uint8
		AutoSortField     uint8
		AutoSortDirection uint8
	}

	x, deferrable := migrationtest.PrepareTestEnv(t, 0, new(legacyProjectBoard))
	defer deferrable()
	if x == nil || t.Failed() {
		return
	}

	_, err := x.Insert(&legacyProjectBoard{ID: 1, Title: "Done", ProjectID: 1})
	require.NoError(t, err)
	require.NoError(t, AddSortSettingsToProjectBoard(t.Context(), x))

	rows := make([]*ProjectBoardAfter, 0)
	require.NoError(t, x.Table("project_board").Find(&rows))
	require.Len(t, rows, 1)
	assert.Zero(t, rows[0].SortMode)
	assert.Zero(t, rows[0].AutoSortField)
	assert.Zero(t, rows[0].AutoSortDirection)
}
