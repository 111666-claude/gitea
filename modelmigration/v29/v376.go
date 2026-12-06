// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"

	"xorm.io/xorm"
)

func AddColumnWIPLimitToProjectBoard(_ context.Context, x base.EngineMigration) error {
	type ProjectBoard struct {
		WIPLimit int `xorm:"wip_limit INT NOT NULL DEFAULT 0"`
	}
	_, err := x.SyncWithOptions(xorm.SyncOptions{
		IgnoreConstrains:  true,
		IgnoreDropIndices: true,
	}, new(ProjectBoard))
	return err
}
