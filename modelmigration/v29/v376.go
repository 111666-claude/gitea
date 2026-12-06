// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"

	"xorm.io/xorm"
)

func AddScheduledPublishToRelease(_ctx context.Context, x base.EngineMigration) error {
	type Release struct {
		ScheduledUnix timeutil.TimeStamp `xorm:"scheduled_unix INDEX NOT NULL DEFAULT 0"`
		ScheduledByID int64              `xorm:"scheduled_by_id NOT NULL DEFAULT 0"`
	}
	_, err := x.SyncWithOptions(xorm.SyncOptions{
		IgnoreConstrains:  true,
		IgnoreDropIndices: true,
	}, new(Release))
	return err
}
