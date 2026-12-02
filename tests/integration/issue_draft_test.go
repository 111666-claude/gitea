// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	activities_model "gitea.dev/models/activities"
	auth_model "gitea.dev/models/auth"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	issue_service "gitea.dev/services/issue"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIssueDraft covers the draft issue lifecycle: hidden from everyone but the
// poster until published, counters and notifications only happen on publish,
// and publishing is idempotent.
func TestIssueDraft(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	// user5/repo4 is public, user4 and user29 are collaborators with write access
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4})
	poster := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	assert.Zero(t, repo.NumIssues)

	posterToken := getUserToken(t, poster.Name, auth_model.AccessTokenScopeWriteIssue)
	collabToken := getUserToken(t, "user29", auth_model.AccessTokenScopeWriteIssue)
	ownerToken := getUserToken(t, "user5", auth_model.AccessTokenScopeWriteIssue)

	issueAPIURL := fmt.Sprintf("/api/v1/repos/%s/issues", repo.FullName())

	// user29 watches the repo to receive a notification on publish
	user29 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 29})
	require.NoError(t, repo_model.WatchRepoWithOptions(t.Context(), user29, repo, repo_model.WatchOptions{
		Mode:              repo_model.WatchModeNormal,
		WatchPullRequests: true,
		WatchIssues:       true,
		WatchReleases:     true,
	}))

	// create a draft
	req := NewRequestWithJSON(t, "POST", issueAPIURL, &api.CreateIssueOption{
		Title: "draft with repro steps",
		Body:  "not ready yet",
		Draft: true,
	}).AddTokenAuth(posterToken)
	resp := MakeRequest(t, req, http.StatusCreated)
	draft := DecodeJSON(t, resp, api.Issue{})
	assert.True(t, draft.Draft)
	draftURL := fmt.Sprintf("%s/%d", issueAPIURL, draft.Index)
	draftWebURL := fmt.Sprintf("/%s/issues/%d", repo.FullName(), draft.Index)

	// counters, activities and notifications are deferred until publish
	repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4})
	assert.Zero(t, repo.NumIssues)
	assert.Zero(t, unittest.GetCount(t, &activities_model.Action{RepoID: repo.ID, OpType: activities_model.ActionCreateIssue}))
	assert.Zero(t, unittest.GetCount(t, &activities_model.Notification{RepoID: repo.ID, IssueID: draft.ID}))

	// the poster can read the draft via API and web
	req = NewRequest(t, "GET", draftURL).AddTokenAuth(posterToken)
	resp = MakeRequest(t, req, http.StatusOK)
	assert.True(t, DecodeJSON(t, resp, api.Issue{}).Draft)
	posterSession := loginUser(t, poster.Name)
	posterSession.MakeRequest(t, NewRequest(t, "GET", draftWebURL), http.StatusOK)

	// the list contains the draft only for the poster
	req = NewRequest(t, "GET", issueAPIURL).AddTokenAuth(posterToken)
	resp = MakeRequest(t, req, http.StatusOK)
	assert.Equal(t, "1", resp.Header().Get("X-Total-Count"))
	req = NewRequest(t, "GET", issueAPIURL).AddTokenAuth(ownerToken)
	resp = MakeRequest(t, req, http.StatusOK)
	assert.Equal(t, "0", resp.Header().Get("X-Total-Count"))
	resp = posterSession.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/issues", repo.FullName())), http.StatusOK)
	assert.Contains(t, resp.Body.String(), "draft with repro steps")
	resp = MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/issues", repo.FullName())), http.StatusOK)
	assert.NotContains(t, resp.Body.String(), "draft with repro steps")

	// everyone else gets a 404, as if the draft did not exist: a fellow
	// collaborator, the repo owner and anonymous readers
	for _, token := range []string{collabToken, ownerToken} {
		req = NewRequest(t, "GET", draftURL).AddTokenAuth(token)
		MakeRequest(t, req, http.StatusNotFound)
	}
	MakeRequest(t, NewRequest(t, "GET", draftURL), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, "GET", draftWebURL), http.StatusNotFound)
	loginUser(t, "user29").MakeRequest(t, NewRequest(t, "GET", draftWebURL), http.StatusNotFound)

	// nobody but the poster can publish
	loginUser(t, "user29").MakeRequest(t, NewRequest(t, "POST", draftWebURL+"/publish"), http.StatusNotFound)

	// publish via the API
	req = NewRequestWithJSON(t, "PATCH", draftURL, &api.EditIssueOption{
		Draft: new(bool),
	}).AddTokenAuth(posterToken)
	resp = MakeRequest(t, req, http.StatusCreated)
	assert.False(t, DecodeJSON(t, resp, api.Issue{}).Draft)

	// counters, activity and notification happened exactly once
	repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4})
	assert.Equal(t, 1, repo.NumIssues)
	assert.Equal(t, 1, unittest.GetCount(t, &activities_model.Action{RepoID: repo.ID, OpType: activities_model.ActionCreateIssue, UserID: poster.ID}))
	// notifications are dispatched through a background queue
	require.Eventually(t, func() bool {
		return unittest.GetCount(t, &activities_model.Notification{RepoID: repo.ID, IssueID: draft.ID}) == 1
	}, 5*time.Second, 50*time.Millisecond)

	// the published issue is visible to everyone
	MakeRequest(t, NewRequest(t, "GET", draftWebURL), http.StatusOK)
	req = NewRequest(t, "GET", draftURL)
	MakeRequest(t, req, http.StatusOK)

	// repeated publishes are no-ops and must not notify or count again
	req = NewRequestWithJSON(t, "PATCH", draftURL, &api.EditIssueOption{
		Draft: new(bool),
	}).AddTokenAuth(posterToken)
	MakeRequest(t, req, http.StatusCreated)

	// a concurrent publish holding a stale draft object must also be a no-op
	staleDraft := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: draft.ID})
	staleDraft.IsDraft = true
	require.NoError(t, issue_service.PublishIssue(t.Context(), poster, staleDraft))

	repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4})
	assert.Equal(t, 1, repo.NumIssues)
	assert.Equal(t, 1, unittest.GetCount(t, &activities_model.Action{RepoID: repo.ID, OpType: activities_model.ActionCreateIssue, UserID: poster.ID}))
	assert.Never(t, func() bool {
		return unittest.GetCount(t, &activities_model.Notification{RepoID: repo.ID, IssueID: draft.ID}) > 1
	}, 500*time.Millisecond, 50*time.Millisecond)

	// a published issue cannot become a draft again
	req = NewRequestWithJSON(t, "PATCH", draftURL, &api.EditIssueOption{
		Draft: func() *bool { b := true; return &b }(),
	}).AddTokenAuth(posterToken)
	MakeRequest(t, req, http.StatusUnprocessableEntity)

	// publishing also works from the web UI
	req = NewRequestWithJSON(t, "POST", issueAPIURL, &api.CreateIssueOption{
		Title: "draft to publish via web",
		Draft: true,
	}).AddTokenAuth(posterToken)
	resp = MakeRequest(t, req, http.StatusCreated)
	webDraft := DecodeJSON(t, resp, api.Issue{})
	posterSession.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/%s/issues/%d/publish", repo.FullName(), webDraft.Index)), http.StatusOK)
	MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/issues/%d", repo.FullName(), webDraft.Index)), http.StatusOK)

	// the poster can delete their own draft
	req = NewRequestWithJSON(t, "POST", issueAPIURL, &api.CreateIssueOption{
		Title: "draft to delete",
		Draft: true,
	}).AddTokenAuth(posterToken)
	resp = MakeRequest(t, req, http.StatusCreated)
	toDelete := DecodeJSON(t, resp, api.Issue{})
	posterSession.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/%s/issues/%d/delete", repo.FullName(), toDelete.Index)), http.StatusSeeOther)
	unittest.AssertNotExistsBean(t, &issues_model.Issue{ID: toDelete.ID})
	repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4})
	assert.Equal(t, 2, repo.NumIssues) // the two published issues, deleted drafts were never counted
}
