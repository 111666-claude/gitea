// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
)

func AddIssueRedirectTable(_ctx context.Context, engine base.EngineMigration) error {
	type IssueRedirect struct {
		ID             int64 `xorm:"pk autoincr"`
		RepoID         int64 `xorm:"UNIQUE(s) INDEX NOT NULL"`
		Index          int64 `xorm:"UNIQUE(s) NOT NULL"`
		RedirectRepoID int64 `xorm:"INDEX NOT NULL"`
		RedirectIndex  int64 `xorm:"NOT NULL"`
	}
	return engine.Sync(new(IssueRedirect))
}
