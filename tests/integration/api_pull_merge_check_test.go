// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"io"
	"net/http"
	"testing"

	auth_model "gitea.dev/models/auth"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	pull_service "gitea.dev/services/pull"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIPullMergeCheckStatus(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	// the test only reads the stored status, so no real check should run on view
	defer test.MockVariableValue(&pull_service.AddPullRequestToCheckQueue, func(int64) {})()

	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	apiCtx := NewAPITestContext(t, repo.OwnerName, repo.Name, auth_model.AccessTokenScopeReadRepository)

	var payloads []api.PullRequestPayload
	provider := newMockWebhookProvider(func(r *http.Request) {
		content, _ := io.ReadAll(r.Body)
		var payload api.PullRequestPayload
		assert.NoError(t, json.Unmarshal(content, &payload))
		payloads = append(payloads, payload)
	}, http.StatusOK)
	defer provider.Close()
	session := loginUser(t, repo.OwnerName)
	testAPICreateWebhookForRepo(t, session, repo.OwnerName, repo.Name, provider.URL(), "pull_request")

	getSingle := func(t *testing.T, index int64) *api.PullRequest {
		resp := apiCtx.Session.MakeRequest(t, NewRequestf(t, "GET", "/api/v1/repos/%s/%s/pulls/%d", repo.OwnerName, repo.Name, index), http.StatusOK)
		return DecodeJSON(t, resp, &api.PullRequest{})
	}
	getListed := func(t *testing.T, index int64) *api.PullRequest {
		resp := apiCtx.Session.MakeRequest(t, NewRequestf(t, "GET", "/api/v1/repos/%s/%s/pulls?state=all", repo.OwnerName, repo.Name), http.StatusOK)
		for _, pr := range DecodeJSON(t, resp, []*api.PullRequest{}) {
			if pr.Index == index {
				return pr
			}
		}
		return nil
	}
	// title edits trigger a pull_request webhook with the same payload converter
	triggerWebhook := func(t *testing.T, index int64, title string) *api.PullRequest {
		session.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/%s/%s/pulls/%d/title", repo.OwnerName, repo.Name, index), map[string]string{"title": title}), http.StatusOK)
		require.NotEmpty(t, payloads)
		return payloads[len(payloads)-1].PullRequest
	}
	setStatus := func(t *testing.T, pr *issues_model.PullRequest, hasMerged bool, status issues_model.PullRequestStatus) {
		pr.HasMerged, pr.Status = hasMerged, status
		require.NoError(t, pr.UpdateCols(t.Context(), "has_merged", "status"))
	}

	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	index := pr.Index
	check := func(t *testing.T, want api.MergeCheckStatus) {
		single := getSingle(t, index)
		listed := getListed(t, index)
		require.NotNil(t, listed)
		webhook := triggerWebhook(t, index, fmt.Sprintf("status %s at %d", want, len(payloads)))
		assert.Equal(t, want, single.MergeCheckStatus, "single")
		assert.Equal(t, want, listed.MergeCheckStatus, "list")
		assert.Equal(t, want, webhook.MergeCheckStatus, "webhook")
	}

	for _, tc := range []struct {
		status issues_model.PullRequestStatus
		want   api.MergeCheckStatus
	}{
		{issues_model.PullRequestStatusChecking, api.MergeCheckStatusChecking},
		{issues_model.PullRequestStatusConflict, api.MergeCheckStatusConflict},
		{issues_model.PullRequestStatusError, api.MergeCheckStatusError},
		{issues_model.PullRequestStatusUnrelated, api.MergeCheckStatusError},
		{issues_model.PullRequestStatusEmpty, api.MergeCheckStatusEmpty},
		{issues_model.PullRequestStatusAncestor, api.MergeCheckStatusEmpty},
		{issues_model.PullRequestStatusMergeable, api.MergeCheckStatusNoConflict},
	} {
		setStatus(t, pr, false, tc.status)
		check(t, tc.want)
	}

	// a merged row keeps the status it had before merging, which is the zero value conflict on migrated rows
	mergedPr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 1})
	index = mergedPr.Index
	setStatus(t, mergedPr, true, issues_model.PullRequestStatusConflict)
	check(t, api.MergeCheckStatusMerged)

	// the WIP title blocks merging but does not change the merge check result
	index = pr.Index
	setStatus(t, pr, false, issues_model.PullRequestStatusMergeable)
	webhook := triggerWebhook(t, index, "WIP: merged check status")
	single, listed := getSingle(t, index), getListed(t, index)
	require.NotNil(t, listed)
	for _, pr := range []*api.PullRequest{single, listed, webhook} {
		assert.True(t, pr.Draft)
		assert.False(t, pr.Mergeable)
		assert.Equal(t, api.MergeCheckStatusNoConflict, pr.MergeCheckStatus)
	}
}
