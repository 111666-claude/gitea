// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/url"
	"testing"

	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestActionsWorkflowJobPriority verifies the workflow `priority` keyword is parsed, persisted
// on the run job, and that an out-of-range value fails the job instead of becoming a high one.
func TestActionsWorkflowJobPriority(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		session := loginUser(t, user.Name)
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)

		t.Run("valid priorities persist", func(t *testing.T) {
			content := `on: push
jobs:
  low:
    runs-on: ubuntu-latest
    priority: -10
    steps:
      - run: echo low
  normal:
    runs-on: ubuntu-latest
    steps:
      - run: echo normal
  high:
    runs-on: ubuntu-latest
    priority: 10
    steps:
      - run: echo high
`
			repo := createActionsTestRepo(t, token, "priority-valid", false)
			createWorkflowFile(t, token, user.Name, repo.Name, ".gitea/workflows/priority.yml",
				getWorkflowCreateFileOptions(user, repo.DefaultBranch, "priority", content))

			runs, err := db.Find[actions_model.ActionRun](t.Context(), actions_model.FindRunOptions{RepoID: repo.ID})
			require.NoError(t, err)
			require.Len(t, runs, 1)
			run := runs[0]
			jobs, err := actions_model.GetRunJobsByRunAndAttemptID(t.Context(), run.ID, run.LatestAttemptID)
			require.NoError(t, err)
			require.Len(t, jobs, 3)

			got := make(map[string]int, len(jobs))
			for _, job := range jobs {
				got[job.JobID] = job.Priority
				assert.Equal(t, actions_model.StatusWaiting, job.Status)
			}
			assert.Equal(t, -10, got["low"])
			assert.Equal(t, 0, got["normal"])
			assert.Equal(t, 10, got["high"])
		})

		t.Run("invalid priority fails the job", func(t *testing.T) {
			content := `on: push
jobs:
  bad:
    runs-on: ubuntu-latest
    priority: 99
    steps:
      - run: echo bad
`
			repo := createActionsTestRepo(t, token, "priority-invalid", false)
			createWorkflowFile(t, token, user.Name, repo.Name, ".gitea/workflows/priority.yml",
				getWorkflowCreateFileOptions(user, repo.DefaultBranch, "priority", content))

			runs, err := db.Find[actions_model.ActionRun](t.Context(), actions_model.FindRunOptions{RepoID: repo.ID})
			require.NoError(t, err)
			require.Len(t, runs, 1)
			jobs, err := actions_model.GetRunJobsByRunAndAttemptID(t.Context(), runs[0].ID, runs[0].LatestAttemptID)
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			// rejected explicitly, never silently promoted or treated as high priority
			assert.Equal(t, actions_model.StatusFailure, jobs[0].Status)
			assert.Equal(t, 0, jobs[0].Priority)
		})

		t.Run("matrix combinations inherit priority", func(t *testing.T) {
			content := `on: push
jobs:
  build:
    runs-on: ubuntu-latest
    priority: 10
    strategy:
      matrix:
        os: [linux, mac]
    steps:
      - run: echo ${matrix.os}
`
			repo := createActionsTestRepo(t, token, "priority-matrix", false)
			createWorkflowFile(t, token, user.Name, repo.Name, ".gitea/workflows/priority.yml",
				getWorkflowCreateFileOptions(user, repo.DefaultBranch, "priority", content))

			runs, err := db.Find[actions_model.ActionRun](t.Context(), actions_model.FindRunOptions{RepoID: repo.ID})
			require.NoError(t, err)
			require.Len(t, runs, 1)
			jobs, err := actions_model.GetRunJobsByRunAndAttemptID(t.Context(), runs[0].ID, runs[0].LatestAttemptID)
			require.NoError(t, err)
			require.Len(t, jobs, 2)
			for _, job := range jobs {
				assert.Equal(t, 10, job.Priority, job.Name)
			}
		})
	})
}
