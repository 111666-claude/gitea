// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"

	"xorm.io/xorm"
)

// AddPriorityToActionRunJob stores the workflow job's scheduling priority.
// Existing rows default to 0 (normal), preserving the historical queue order.
func AddPriorityToActionRunJob(_ context.Context, x base.EngineMigration) error {
	type ActionRunJob struct {
		Priority int `xorm:"NOT NULL DEFAULT 0"`
	}

	_, err := x.SyncWithOptions(xorm.SyncOptions{
		IgnoreConstrains:  true,
		IgnoreDropIndices: true,
	}, new(ActionRunJob))
	return err
}
