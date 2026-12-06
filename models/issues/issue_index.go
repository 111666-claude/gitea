// Copyright 2017 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"

	"gitea.dev/models/db"

	"xorm.io/builder"
)

// RecalculateIssueIndexForRepo create issue_index for repo if not exist and
// update it based on highest index of existing issues assigned to a repo
func RecalculateIssueIndexForRepo(ctx context.Context, repoID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		var maxIndex int64
		if _, err := db.GetEngine(ctx).Select(" MAX(`index`)").Table("issue").Where("repo_id=?", repoID).Get(&maxIndex); err != nil {
			return err
		}

		return db.SyncMaxResourceIndex(ctx, "issue_index", repoID, maxIndex)
	})
}

// PeekNextIssueIndex returns the index the next new issue in the repository will get,
// without consuming it.
func PeekNextIssueIndex(ctx context.Context, repoID int64) (int64, error) {
	idx, has, err := db.Get[IssueIndex](ctx, builder.Eq{"group_id": repoID})
	if err != nil {
		return 0, err
	}
	if !has {
		return 1, nil
	}
	return idx.MaxIndex + 1, nil
}
