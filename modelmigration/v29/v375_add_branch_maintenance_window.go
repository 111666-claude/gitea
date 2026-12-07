// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"

	"xorm.io/xorm"
)

func AddBranchMaintenanceWindow(_ctx context.Context, engine base.EngineMigration) error {
	type BranchMaintenanceWindow struct {
		ID             int64              `xorm:"pk autoincr"`
		RepoID         int64              `xorm:"UNIQUE(repo_branch) NOT NULL"`
		BranchName     string             `xorm:"'branch_name' UNIQUE(repo_branch) VARCHAR(255) NOT NULL"`
		Status         string             `xorm:"VARCHAR(16) NOT NULL DEFAULT 'active'"`
		Version        int64              `xorm:"NOT NULL DEFAULT 0"`
		StartUnix      timeutil.TimeStamp `xorm:"NOT NULL"`
		EndUnix        timeutil.TimeStamp `xorm:"NOT NULL"`
		AllowedUserIDs []int64            `xorm:"JSON LONGTEXT"`
		Note           string             `xorm:"VARCHAR(255)"`
		CreatedByID    int64              `xorm:"NOT NULL DEFAULT 0"`
		StoppedByID    int64              `xorm:"NOT NULL DEFAULT 0"`
		StoppedUnix    timeutil.TimeStamp
		CreatedUnix    timeutil.TimeStamp `xorm:"created"`
		UpdatedUnix    timeutil.TimeStamp `xorm:"updated"`
	}
	if err := engine.Sync(new(BranchMaintenanceWindow)); err != nil {
		return err
	}

	type BranchMaintenanceWindowEvent struct {
		ID          int64              `xorm:"pk autoincr"`
		RepoID      int64              `xorm:"INDEX NOT NULL"`
		WindowID    int64              `xorm:"INDEX NOT NULL"`
		Action      string             `xorm:"VARCHAR(16) NOT NULL"`
		ActorID     int64              `xorm:"NOT NULL DEFAULT 0"`
		Version     int64              `xorm:"NOT NULL DEFAULT 0"`
		Message     string             `xorm:"VARCHAR(255)"`
		Detail      string             `xorm:"LONGTEXT JSON"`
		CreatedUnix timeutil.TimeStamp `xorm:"created INDEX"`
	}
	if err := engine.Sync(new(BranchMaintenanceWindowEvent)); err != nil {
		return err
	}

	// Optimistic lock version for concurrent branch protection rule edits.
	// The column name is derived from the field name; do not use the literal
	// "version" tag token, which xorm interprets as its built-in optimistic lock.
	type ProtectedBranchVersion struct {
		Version int64 `xorm:"BIGINT NOT NULL DEFAULT 0"`
	}
	_, err := engine.SyncWithOptions(xorm.SyncOptions{
		IgnoreConstrains:  true,
		IgnoreDropIndices: true,
	}, new(ProtectedBranchVersion))
	return err
}
