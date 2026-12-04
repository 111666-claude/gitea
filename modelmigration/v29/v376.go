// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"

	"xorm.io/xorm"
)

func AddSortSettingsToProjectBoard(_ context.Context, x base.EngineMigration) error {
	// ProjectBoard maps to the project_board table via xorm's snake-case naming;
	// the zero values keep every existing column on its current manual order.
	type ProjectBoard struct {
		SortMode          uint8 `xorm:"NOT NULL DEFAULT 0"`
		AutoSortField     uint8 `xorm:"NOT NULL DEFAULT 0"`
		AutoSortDirection uint8 `xorm:"NOT NULL DEFAULT 0"`
	}
	_, err := x.SyncWithOptions(xorm.SyncOptions{
		IgnoreDropIndices: true,
		IgnoreConstrains:  true,
	}, new(ProjectBoard))
	return err
}
