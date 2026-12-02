// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/require"
)

func TestAddPriorityToActionRunJob(t *testing.T) {
	type ActionRunJob struct {
		ID   int64  `xorm:"pk autoincr"`
		Name string `xorm:"VARCHAR(255)"`
	}

	x, deferable := migrationtest.PrepareTestEnv(t, 0, new(ActionRunJob))
	defer deferable()
	if x == nil || t.Failed() {
		return
	}

	_, err := x.Insert(&ActionRunJob{Name: "job-a"})
	require.NoError(t, err)

	require.NoError(t, AddPriorityToActionRunJob(t.Context(), x))

	// pre-existing rows must default to normal priority so the old order is preserved
	var priority int
	has, err := x.SQL("SELECT priority FROM action_run_job WHERE id = ?", 1).Get(&priority)
	require.NoError(t, err)
	require.True(t, has)
	require.Equal(t, 0, priority)
}
