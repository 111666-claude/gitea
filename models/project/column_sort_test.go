// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package project

import (
	"testing"

	"gitea.dev/models/unittest"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
)

func TestColumnSortSettingsValidation(t *testing.T) {
	assert.NoError(t, ValidateColumnSortSettings(ColumnSortModeManual, ColumnAutoSortFieldCreated, ColumnSortDirectionDesc))
	assert.NoError(t, ValidateColumnSortSettings(ColumnSortModeAutomatic, ColumnAutoSortFieldClosed, ColumnSortDirectionAsc))

	err := ValidateColumnSortSettings(ColumnSortMode(9), ColumnAutoSortFieldCreated, ColumnSortDirectionDesc)
	assert.ErrorIs(t, err, util.ErrUnprocessableContent)
	err = ValidateColumnSortSettings(ColumnSortModeAutomatic, ColumnAutoSortField(9), ColumnSortDirectionDesc)
	assert.ErrorIs(t, err, util.ErrUnprocessableContent)
	err = ValidateColumnSortSettings(ColumnSortModeManual, ColumnAutoSortFieldCreated, ColumnSortDirection(9))
	assert.ErrorIs(t, err, util.ErrUnprocessableContent)
}

func TestColumnSortEnumStrings(t *testing.T) {
	assert.Equal(t, "manual", ColumnSortModeManual.String())
	assert.Equal(t, "automatic", ColumnSortModeAutomatic.String())
	assert.Equal(t, "created", ColumnAutoSortFieldCreated.String())
	assert.Equal(t, "updated", ColumnAutoSortFieldUpdated.String())
	assert.Equal(t, "closed", ColumnAutoSortFieldClosed.String())
	assert.Equal(t, "desc", ColumnSortDirectionDesc.String())
	assert.Equal(t, "asc", ColumnSortDirectionAsc.String())

	mode, ok := ParseColumnSortMode("automatic")
	assert.True(t, ok)
	assert.Equal(t, ColumnSortModeAutomatic, mode)
	_, ok = ParseColumnSortMode("nope")
	assert.False(t, ok)

	field, ok := ParseColumnAutoSortField("closed")
	assert.True(t, ok)
	assert.Equal(t, ColumnAutoSortFieldClosed, field)
	_, ok = ParseColumnAutoSortField("nope")
	assert.False(t, ok)

	direction, ok := ParseColumnSortDirection("asc")
	assert.True(t, ok)
	assert.Equal(t, ColumnSortDirectionAsc, direction)
	_, ok = ParseColumnSortDirection("nope")
	assert.False(t, ok)
}

func TestColumnAutoSortType(t *testing.T) {
	column := &Column{AutoSortField: ColumnAutoSortFieldClosed, AutoSortDirection: ColumnSortDirectionDesc}
	assert.Equal(t, "project-column-auto-closed-desc", column.AutoSortType())
	column.AutoSortDirection = ColumnSortDirectionAsc
	assert.Equal(t, "project-column-auto-closed-asc", column.AutoSortType())
}

func TestUpdateColumnPersistsSortSettings(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	column := unittest.AssertExistsAndLoadBean(t, &Column{ID: 2})
	assert.False(t, column.IsAutomatic())

	column.SortMode = ColumnSortModeAutomatic
	column.AutoSortField = ColumnAutoSortFieldUpdated
	column.AutoSortDirection = ColumnSortDirectionAsc
	assert.NoError(t, UpdateColumn(t.Context(), column))

	reloaded := unittest.AssertExistsAndLoadBean(t, &Column{ID: 2})
	assert.True(t, reloaded.IsAutomatic())
	assert.Equal(t, ColumnAutoSortFieldUpdated, reloaded.AutoSortField)
	assert.Equal(t, ColumnSortDirectionAsc, reloaded.AutoSortDirection)
}
