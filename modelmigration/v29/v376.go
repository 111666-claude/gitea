// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"

	"xorm.io/xorm"
)

func AddExpiredUnixToCollaboration(_ctx context.Context, x base.EngineMigration) error {
	type Collaboration struct {
		ExpiredUnix timeutil.TimeStamp `xorm:"expired_unix INDEX NOT NULL DEFAULT 0"`
	}
	_, err := x.SyncWithOptions(xorm.SyncOptions{
		IgnoreConstrains:  true,
		IgnoreDropIndices: true,
	}, new(Collaboration))
	return err
}
