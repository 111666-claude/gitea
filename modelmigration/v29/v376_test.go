// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddIsDraftToIssue(t *testing.T) {
	type Issue struct {
		ID    int64 `xorm:"pk autoincr"`
		Title string
	}

	x, deferrable := migrationtest.PrepareTestEnv(t, 0, new(Issue))
	defer deferrable()
	if x == nil || t.Failed() {
		return
	}

	_, err := x.Insert(&Issue{ID: 1, Title: "existing issue"})
	require.NoError(t, err)

	require.NoError(t, AddIsDraftToIssue(t.Context(), x))

	type IssueWithDraft struct {
		ID      int64 `xorm:"pk autoincr"`
		Title   string
		IsDraft bool `xorm:"NOT NULL DEFAULT false"`
	}
	issues := make([]IssueWithDraft, 0)
	require.NoError(t, x.Table("issue").Find(&issues))
	require.Len(t, issues, 1)
	assert.False(t, issues[0].IsDraft)
}
