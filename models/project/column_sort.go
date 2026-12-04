// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package project

import "gitea.dev/modules/util"

// ColumnSortMode chooses whether a column keeps the manual card order or sorts itself
// by an issue timestamp. Stored on the column, never on the issues themselves.
type ColumnSortMode uint8

const (
	// ColumnSortModeManual keeps the project_issue.sorting order maintained by drag and drop.
	ColumnSortModeManual ColumnSortMode = iota
	// ColumnSortModeAutomatic orders cards by the column's selected issue timestamp field.
	ColumnSortModeAutomatic
)

// ColumnAutoSortField is the issue timestamp an automatic column orders by.
type ColumnAutoSortField uint8

const (
	ColumnAutoSortFieldCreated ColumnAutoSortField = iota
	ColumnAutoSortFieldUpdated
	ColumnAutoSortFieldClosed
)

// ColumnSortDirection is the timestamp direction of an automatic column. The issue ID
// tiebreaker follows the same direction, so equal timestamps keep a stable total order.
type ColumnSortDirection uint8

const (
	ColumnSortDirectionDesc ColumnSortDirection = iota
	ColumnSortDirectionAsc
)

func IsColumnSortModeValid(mode ColumnSortMode) bool {
	return mode == ColumnSortModeManual || mode == ColumnSortModeAutomatic
}

func IsColumnAutoSortFieldValid(field ColumnAutoSortField) bool {
	switch field {
	case ColumnAutoSortFieldCreated, ColumnAutoSortFieldUpdated, ColumnAutoSortFieldClosed:
		return true
	default:
		return false
	}
}

func IsColumnSortDirectionValid(direction ColumnSortDirection) bool {
	return direction == ColumnSortDirectionDesc || direction == ColumnSortDirectionAsc
}

// IsAutomatic reports whether the column orders cards by timestamp instead of manual sorting.
func (c *Column) IsAutomatic() bool {
	return c.SortMode == ColumnSortModeAutomatic
}

// SortType returns the issue search sort type implementing the column's automatic order,
// including the issue ID tiebreaker that makes paginated queries stable.
func (c *Column) AutoSortType() string {
	direction := "desc"
	if c.AutoSortDirection == ColumnSortDirectionAsc {
		direction = "asc"
	}
	return "project-column-auto-" + c.autoSortFieldName() + "-" + direction
}

func (c *Column) autoSortFieldName() string {
	switch c.AutoSortField {
	case ColumnAutoSortFieldUpdated:
		return "updated"
	case ColumnAutoSortFieldClosed:
		return "closed"
	default:
		return "created"
	}
}

// ValidateColumnSortSettings rejects unknown enum values instead of persisting them.
func ValidateColumnSortSettings(mode ColumnSortMode, field ColumnAutoSortField, direction ColumnSortDirection) error {
	return validateColumnSortSettings(mode, field, direction)
}

func validateColumnSortSettings(mode ColumnSortMode, field ColumnAutoSortField, direction ColumnSortDirection) error {
	if !IsColumnSortModeValid(mode) || !IsColumnSortDirectionValid(direction) {
		return util.ErrorWrap(util.ErrUnprocessableContent, "invalid column sort settings")
	}
	if mode == ColumnSortModeAutomatic && !IsColumnAutoSortFieldValid(field) {
		return util.ErrorWrap(util.ErrUnprocessableContent, "invalid automatic column sort field")
	}
	return nil
}

// SortModeString names the mode for API responses and templates.
func (m ColumnSortMode) String() string {
	if m == ColumnSortModeAutomatic {
		return "automatic"
	}
	return "manual"
}

// AutoSortFieldString names the timestamp field for API responses and templates.
func (f ColumnAutoSortField) String() string {
	switch f {
	case ColumnAutoSortFieldUpdated:
		return "updated"
	case ColumnAutoSortFieldClosed:
		return "closed"
	default:
		return "created"
	}
}

// AutoSortDirectionString names the direction for API responses and templates.
func (d ColumnSortDirection) String() string {
	if d == ColumnSortDirectionAsc {
		return "asc"
	}
	return "desc"
}

// ParseColumnSortMode parses an API or form value, rejecting unknown names.
func ParseColumnSortMode(value string) (ColumnSortMode, bool) {
	switch value {
	case "manual":
		return ColumnSortModeManual, true
	case "automatic":
		return ColumnSortModeAutomatic, true
	default:
		return 0, false
	}
}

// ParseColumnAutoSortField parses an API or form value, rejecting unknown names.
func ParseColumnAutoSortField(value string) (ColumnAutoSortField, bool) {
	switch value {
	case "created":
		return ColumnAutoSortFieldCreated, true
	case "updated":
		return ColumnAutoSortFieldUpdated, true
	case "closed":
		return ColumnAutoSortFieldClosed, true
	default:
		return 0, false
	}
}

// ParseColumnSortDirection parses an API or form value, rejecting unknown names.
func ParseColumnSortDirection(value string) (ColumnSortDirection, bool) {
	switch value {
	case "desc":
		return ColumnSortDirectionDesc, true
	case "asc":
		return ColumnSortDirectionAsc, true
	default:
		return 0, false
	}
}
