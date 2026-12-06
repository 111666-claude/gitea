// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/require"
)

func TestAddIssueRedirectTable(t *testing.T) {
	x, deferrable := migrationtest.PrepareTestEnv(t, 0)
	defer deferrable()
	if x == nil || t.Failed() {
		return
	}

	require.NoError(t, AddIssueRedirectTable(t.Context(), x))
	exist, err := x.IsTableExist("issue_redirect")
	require.NoError(t, err)
	require.True(t, exist)
}
