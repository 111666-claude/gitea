// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"fmt"

	"gitea.dev/models/db"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// ErrIssueRedirectNotExist represents an error that the issue redirect does not exist.
type ErrIssueRedirectNotExist struct {
	RepoID int64
	Index  int64
}

// IsErrIssueRedirectNotExist checks if an error is an ErrIssueRedirectNotExist.
func IsErrIssueRedirectNotExist(err error) bool {
	_, ok := err.(ErrIssueRedirectNotExist)
	return ok
}

func (err ErrIssueRedirectNotExist) Error() string {
	return fmt.Sprintf("issue redirect does not exist [repo_id: %d, index: %d]", err.RepoID, err.Index)
}

func (err ErrIssueRedirectNotExist) Unwrap() error {
	return util.ErrNotExist
}

// IssueRedirect records where an issue has been moved, so the old URL can redirect.
type IssueRedirect struct {
	ID             int64 `xorm:"pk autoincr"`
	RepoID         int64 `xorm:"UNIQUE(s) INDEX NOT NULL"`
	Index          int64 `xorm:"UNIQUE(s) NOT NULL"`
	RedirectRepoID int64 `xorm:"INDEX NOT NULL"`
	RedirectIndex  int64 `xorm:"NOT NULL"`
}

func init() {
	db.RegisterModel(new(IssueRedirect))
}

// NewIssueRedirect creates an issue redirect.
func NewIssueRedirect(ctx context.Context, r *IssueRedirect) error {
	_, err := db.GetEngine(ctx).Insert(r)
	return err
}

// GetIssueRedirect looks up where an issue index has been redirected to.
func GetIssueRedirect(ctx context.Context, repoID, index int64) (*IssueRedirect, error) {
	r, has, err := db.Get[IssueRedirect](ctx, builder.Eq{"repo_id": repoID, "`index`": index})
	if err != nil {
		return nil, err
	} else if !has {
		return nil, ErrIssueRedirectNotExist{RepoID: repoID, Index: index}
	}
	return r, nil
}
