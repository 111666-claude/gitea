// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These fixtures exercise the five acceptance scenarios of the workflow preflight API:
// a two-level call chain, a broken workflow_call output, a missing required secret, a call
// cycle and a cross-repository reference the caller cannot read.
const (
	pfTwoLevelCaller = `name: PF Two Level Caller
on: workflow_dispatch
jobs:
  call_mid:
    uses: ./.gitea/workflows/pf-mid.yml
`
	pfMid = `name: PF Mid
on:
  workflow_call:
    inputs:
      mode:
        type: string
jobs:
  forward:
    uses: ./.gitea/workflows/pf-leaf.yml
    with:
      mode: ${{ inputs.mode }}
`
	pfLeaf = `name: PF Leaf
on:
  workflow_call:
    inputs:
      mode:
        type: string
jobs:
  leaf_job:
    runs-on: ubuntu-latest
    steps:
      - run: echo "${{ inputs.mode }}"
`
	pfBadOutputsCaller = `name: PF Bad Outputs Caller
on: workflow_dispatch
jobs:
  call_bad:
    uses: ./.gitea/workflows/pf-bad-output-lib.yml
`
	pfBadOutputLib = `name: PF Bad Output Lib
on:
  workflow_call:
    outputs:
      broken:
        value: ${{ jobs.ghost_job.outputs.missing_output }}
jobs:
  real_job:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`
	pfMissingSecretCaller = `name: PF Missing Secret Caller
on: workflow_dispatch
jobs:
  call_secret:
    uses: ./.gitea/workflows/pf-secret-lib.yml
`
	pfSecretLib = `name: PF Secret Lib
on:
  workflow_call:
    secrets:
      PF_REQUIRED_SECRET:
        required: true
jobs:
  secret_job:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`
	pfCycleRoot = `name: PF Cycle Root
on: workflow_dispatch
jobs:
  call_a:
    uses: ./.gitea/workflows/pf-cycle-a.yml
`
	pfCycleA = `name: PF Cycle A
on: workflow_call
jobs:
  to_b:
    uses: ./.gitea/workflows/pf-cycle-b.yml
`
	pfCycleB = `name: PF Cycle B
on: workflow_call
jobs:
  to_a:
    uses: ./.gitea/workflows/pf-cycle-a.yml
`
	pfNoPermCaller = `name: PF No Permission Caller
on: workflow_dispatch
jobs:
  call_private:
    uses: user4/preflight-private-lib-uid434/.gitea/workflows/pf-private-lib.yml@main
`
	pfPrivateLib = `name: PF Private Lib
on: workflow_call
jobs:
  private_job:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`
)

func pfPreflightURL(owner, repo, workflowID, sha string) string {
	return fmt.Sprintf("/api/v1/repos/%s/%s/actions/workflows/%s/preflight?sha=%s",
		owner, repo, url.PathEscape(workflowID), sha)
}

func pfFindDiag(report *api.ActionWorkflowPreflight, code string) *api.ActionWorkflowPreflightDiagnostic {
	for _, d := range report.Diagnostics {
		if d.Code == code {
			return d
		}
	}
	return nil
}

func TestAPIActionsWorkflowPreflight(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user2Session := loginUser(t, user2.Name)
		user2Token := getTokenForLoggedInUser(t, user2Session, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		user4Session := loginUser(t, user4.Name)
		user4Token := getTokenForLoggedInUser(t, user4Session, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)

		// Public root so anonymous/read-only access is distinguishable from the write gate.
		rootAPIRepo := createActionsTestRepo(t, user2Token, "preflight-root-uid434", false)
		rootRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: rootAPIRepo.ID})
		// Private cross-repository target owned by user4, with no collaborative-owner grant to user2.
		libAPIRepo := createActionsTestRepo(t, user4Token, "preflight-private-lib-uid434", true)
		libRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: libAPIRepo.ID})

		files := map[string]string{
			".gitea/workflows/pf-two-level.yml":      pfTwoLevelCaller,
			".gitea/workflows/pf-mid.yml":            pfMid,
			".gitea/workflows/pf-leaf.yml":           pfLeaf,
			".gitea/workflows/pf-bad-outputs.yml":    pfBadOutputsCaller,
			".gitea/workflows/pf-bad-output-lib.yml": pfBadOutputLib,
			".gitea/workflows/pf-missing-secret.yml": pfMissingSecretCaller,
			".gitea/workflows/pf-secret-lib.yml":     pfSecretLib,
			".gitea/workflows/pf-cycle-root.yml":     pfCycleRoot,
			".gitea/workflows/pf-cycle-a.yml":        pfCycleA,
			".gitea/workflows/pf-cycle-b.yml":        pfCycleB,
			".gitea/workflows/pf-no-perm.yml":        pfNoPermCaller,
		}
		for path, content := range files {
			createRepoWorkflowFile(t, user2, user2Token, rootRepo, path, content)
		}
		createRepoWorkflowFile(t, user4, user4Token, libRepo, ".gitea/workflows/pf-private-lib.yml", pfPrivateLib)

		headSHA, err := git.GetBranchCommitID(t.Context(), rootRepo, rootRepo.DefaultBranch)
		require.NoError(t, err)
		require.Len(t, headSHA, 40)

		callPreflight := func(token, workflowID, sha string, expectedStatus int) *api.ActionWorkflowPreflight {
			req := NewRequest(t, "GET", pfPreflightURL(rootRepo.OwnerName, rootRepo.Name, workflowID, sha)).AddTokenAuth(token)
			resp := MakeRequest(t, req, expectedStatus)
			if expectedStatus != http.StatusOK {
				return nil
			}
			return DecodeJSON(t, resp, &api.ActionWorkflowPreflight{})
		}

		t.Run("two-level call chain resolves with no diagnostics", func(t *testing.T) {
			report := callPreflight(user2Token, "pf-two-level.yml", headSHA, http.StatusOK)
			require.NotNil(t, report)
			assert.Equal(t, headSHA, report.SHA)
			assert.Equal(t, ".gitea/workflows/pf-two-level.yml", report.Workflow)
			assert.Equal(t, "ok", report.Status, "diagnostics: %+v", report.Diagnostics)
			assert.Empty(t, report.Diagnostics)
			assert.Len(t, report.Nodes, 3)
			assert.Len(t, report.Edges, 2)
			for _, n := range report.Nodes {
				assert.Equal(t, headSHA, n.CommitSHA, "local chain nodes must pin the requested SHA")
			}
			var rootNode *api.ActionWorkflowPreflightNode
			for _, n := range report.Nodes {
				if n.IsRoot {
					rootNode = n
				}
			}
			require.NotNil(t, rootNode)
			assert.Equal(t, ".gitea/workflows/pf-two-level.yml", rootNode.Path)
		})

		t.Run("same SHA gives a stable response", func(t *testing.T) {
			url := pfPreflightURL(rootRepo.OwnerName, rootRepo.Name, "pf-two-level.yml", headSHA)
			resp1 := MakeRequest(t, NewRequest(t, "GET", url).AddTokenAuth(user2Token), http.StatusOK)
			resp2 := MakeRequest(t, NewRequest(t, "GET", url).AddTokenAuth(user2Token), http.StatusOK)
			assert.JSONEq(t, resp1.Body.String(), resp2.Body.String())
		})

		t.Run("bad output is reported with file line and chain", func(t *testing.T) {
			report := callPreflight(user2Token, "pf-bad-outputs.yml", headSHA, http.StatusOK)
			require.NotNil(t, report)
			assert.Equal(t, "invalid", report.Status)
			diag := pfFindDiag(report, "output_reference_invalid")
			require.NotNil(t, diag, "diagnostics: %+v", report.Diagnostics)
			assert.Equal(t, ".gitea/workflows/pf-bad-output-lib.yml", diag.File)
			assert.Positive(t, diag.Line)
			require.Len(t, diag.Chain, 1)
			assert.Equal(t, "call_bad", diag.Chain[0].JobID)
			assert.Equal(t, ".gitea/workflows/pf-bad-outputs.yml", diag.Chain[0].Path)
			assert.Contains(t, diag.Message, "ghost_job")
		})

		t.Run("missing required secret is reported", func(t *testing.T) {
			report := callPreflight(user2Token, "pf-missing-secret.yml", headSHA, http.StatusOK)
			require.NotNil(t, report)
			diag := pfFindDiag(report, "secret_required_missing")
			require.NotNil(t, diag, "diagnostics: %+v", report.Diagnostics)
			assert.Contains(t, diag.Message, "PF_REQUIRED_SECRET")
			assert.Positive(t, diag.Line)
			require.Len(t, diag.Chain, 1)
			assert.Equal(t, "call_secret", diag.Chain[0].JobID)
		})

		t.Run("cycle is reported with the full chain and terminates", func(t *testing.T) {
			report := callPreflight(user2Token, "pf-cycle-root.yml", headSHA, http.StatusOK)
			require.NotNil(t, report)
			diag := pfFindDiag(report, "cycle")
			require.NotNil(t, diag, "diagnostics: %+v", report.Diagnostics)
			require.Len(t, diag.Chain, 3)
			assert.Equal(t, "call_a", diag.Chain[0].JobID)
			assert.Equal(t, "to_b", diag.Chain[1].JobID)
			assert.Equal(t, "to_a", diag.Chain[2].JobID)
			assert.Len(t, report.Nodes, 3)
		})

		t.Run("unreadable cross-repository reference is a bounded diagnostic", func(t *testing.T) {
			report := callPreflight(user2Token, "pf-no-perm.yml", headSHA, http.StatusOK)
			require.NotNil(t, report)
			diag := pfFindDiag(report, "reference_unreadable")
			require.NotNil(t, diag, "diagnostics: %+v", report.Diagnostics)
			assert.Contains(t, diag.Message, "user4/preflight-private-lib-uid434")
			require.Len(t, diag.Chain, 1)
			assert.Equal(t, "call_private", diag.Chain[0].JobID)
			require.Len(t, report.Edges, 1)
			assert.Empty(t, report.Edges[0].To)
		})

		t.Run("write permission is required", func(t *testing.T) {
			// user4 is granted read-only collaboration on the public root repo.
			readPerm := api.RepoWritePermissionRead
			addCollab := NewRequestWithJSON(t, "PUT",
				fmt.Sprintf("/api/v1/repos/%s/%s/collaborators/%s", rootRepo.OwnerName, rootRepo.Name, user4.Name),
				&api.AddCollaboratorOption{Permission: &readPerm}).AddTokenAuth(user2Token)
			MakeRequest(t, addCollab, http.StatusNoContent)

			// A read-only collaborator (even with a write-scoped token) is rejected.
			req := NewRequest(t, "GET", pfPreflightURL(rootRepo.OwnerName, rootRepo.Name, "pf-two-level.yml", headSHA)).AddTokenAuth(user4Token)
			MakeRequest(t, req, http.StatusForbidden)

			// Anonymous callers are rejected by token authentication.
			anonReq := NewRequest(t, "GET", pfPreflightURL(rootRepo.OwnerName, rootRepo.Name, "pf-two-level.yml", headSHA))
			MakeRequest(t, anonReq, http.StatusUnauthorized)
		})

		t.Run("invalid request parameters are rejected", func(t *testing.T) {
			noSHA := NewRequest(t, "GET",
				fmt.Sprintf("/api/v1/repos/%s/%s/actions/workflows/pf-two-level.yml/preflight", rootRepo.OwnerName, rootRepo.Name)).
				AddTokenAuth(user2Token)
			MakeRequest(t, noSHA, http.StatusBadRequest)

			badSHA := NewRequest(t, "GET", pfPreflightURL(rootRepo.OwnerName, rootRepo.Name, "pf-two-level.yml", "0123456789abcdef0123456789abcdef01234567")).
				AddTokenAuth(user2Token)
			MakeRequest(t, badSHA, http.StatusBadRequest)

			missingWorkflow := NewRequest(t, "GET", pfPreflightURL(rootRepo.OwnerName, rootRepo.Name, "pf-does-not-exist.yml", headSHA)).
				AddTokenAuth(user2Token)
			MakeRequest(t, missingWorkflow, http.StatusNotFound)
		})

		t.Run("branch advancement does not change the pinned SHA result", func(t *testing.T) {
			advanced := pfTwoLevelCaller + "\n# advanced on main after the preflight snapshot\n"
			require.NoError(t, createOrReplaceFileInBranch(user2, rootRepo, ".gitea/workflows/pf-two-level.yml", rootRepo.DefaultBranch, advanced))
			newHead, err := git.GetBranchCommitID(t.Context(), rootRepo, rootRepo.DefaultBranch)
			require.NoError(t, err)
			assert.NotEqual(t, headSHA, newHead)

			oldReport := callPreflight(user2Token, "pf-two-level.yml", headSHA, http.StatusOK)
			require.NotNil(t, oldReport)
			assert.Equal(t, headSHA, oldReport.SHA)
			assert.Equal(t, "ok", oldReport.Status)
			assert.Len(t, oldReport.Nodes, 3)
			for _, n := range oldReport.Nodes {
				assert.Equal(t, headSHA, n.CommitSHA)
			}

			newReport := callPreflight(user2Token, "pf-two-level.yml", newHead, http.StatusOK)
			require.NotNil(t, newReport)
			assert.Equal(t, newHead, newReport.SHA)
			assert.Equal(t, "ok", newReport.Status)
		})

		t.Run("preflight creates no runs or jobs", func(t *testing.T) {
			assert.Zero(t, unittest.GetCount(t, &actions_model.ActionRun{RepoID: rootRepo.ID}))
			assert.Zero(t, unittest.GetCount(t, &actions_model.ActionRun{RepoID: libRepo.ID}))
		})
	})
}
