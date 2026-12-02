// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/modules/structs"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
)

// TestAPIIssueLabelMode covers the label_mode parameter of the repository issue
// list and the global issue search. Three issues are prepared: one with label A
// only, one with label B only, one with both labels.
func TestAPIIssueLabelMode(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	const repoName = "label_mode_test"
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeAll)

	createRepo := func(private bool) *structs.Repository {
		req := NewRequestWithJSON(t, "POST", "/api/v1/user/repos", &structs.CreateRepoOption{
			Name:        repoName,
			Private:     private,
			AutoInit:    true,
			Description: "label_mode test repo",
		}).AddTokenAuth(token)
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &structs.Repository{})
	}

	createLabel := func(repoPath, name string) *structs.Label {
		req := NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/labels", repoPath), &structs.CreateLabelOption{
			Name:  name,
			Color: "#abcdef",
		}).AddTokenAuth(token)
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &structs.Label{})
	}

	createIssue := func(repoPath, title string) *structs.Issue {
		req := NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/issues", repoPath), &structs.CreateIssueOption{
			Title: title,
		}).AddTokenAuth(token)
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &structs.Issue{})
	}

	setLabels := func(repoPath string, issueIndex int64, names ...string) {
		req := NewRequestWithJSON(t, "PUT", fmt.Sprintf("/api/v1/repos/%s/issues/%d/labels", repoPath, issueIndex), &structs.IssueLabelsOption{
			Labels: toAnySlice(names),
		}).AddTokenAuth(token)
		MakeRequest(t, req, http.StatusOK)
	}

	issueTitles := func(resp *httptest.ResponseRecorder) []string {
		apiIssues := DecodeJSON(t, resp, new([]*structs.Issue))
		titles := make([]string, 0, len(*apiIssues))
		for _, issue := range *apiIssues {
			titles = append(titles, issue.Title)
		}
		return titles
	}

	createRepo(true)
	repoPath := "user2/" + repoName
	labelA := createLabel(repoPath, "mode-label-a")
	labelB := createLabel(repoPath, "mode-label-b")

	issueAOnly := createIssue(repoPath, "a-only")
	issueBOnly := createIssue(repoPath, "b-only")
	issueBoth := createIssue(repoPath, "both")
	setLabels(repoPath, issueAOnly.Index, labelA.Name)
	setLabels(repoPath, issueBOnly.Index, labelB.Name)
	setLabels(repoPath, issueBoth.Index, labelA.Name, labelB.Name)

	assertLabels := func(t *testing.T, endpoint string, query url.Values, expectedStatus int, expectedTitles []string, expectedTotal string) {
		t.Helper()
		link, _ := url.Parse(endpoint)
		link.RawQuery = query.Encode()
		req := NewRequest(t, "GET", link.String()).AddTokenAuth(token)
		resp := MakeRequest(t, req, expectedStatus)
		if expectedStatus != http.StatusOK {
			return
		}
		assert.ElementsMatch(t, expectedTitles, issueTitles(resp))
		assert.Equal(t, expectedTotal, resp.Header().Get("X-Total-Count"))
	}

	repoEndpoint := fmt.Sprintf("/api/v1/repos/%s/issues", repoPath)
	globalEndpoint := "/api/v1/repos/issues/search"
	baseQuery := func() url.Values {
		return url.Values{
			"state":  {"all"},
			"labels": {"mode-label-a,mode-label-b"},
		}
	}

	t.Run("repository list defaults to all", func(t *testing.T) {
		assertLabels(t, repoEndpoint, baseQuery(), http.StatusOK, []string{"both"}, "1")
	})
	t.Run("repository list explicit all", func(t *testing.T) {
		query := baseQuery()
		query.Set("label_mode", "all")
		assertLabels(t, repoEndpoint, query, http.StatusOK, []string{"both"}, "1")
	})
	t.Run("repository list explicit any", func(t *testing.T) {
		query := baseQuery()
		query.Set("label_mode", "any")
		assertLabels(t, repoEndpoint, query, http.StatusOK, []string{"a-only", "b-only", "both"}, "3")
	})
	t.Run("repository list invalid mode", func(t *testing.T) {
		query := baseQuery()
		query.Set("label_mode", "invalid")
		assertLabels(t, repoEndpoint, query, http.StatusBadRequest, nil, "")
	})

	t.Run("global search defaults to any", func(t *testing.T) {
		assertLabels(t, globalEndpoint, baseQuery(), http.StatusOK, []string{"a-only", "b-only", "both"}, "3")
	})
	t.Run("global search explicit any", func(t *testing.T) {
		query := baseQuery()
		query.Set("label_mode", "any")
		assertLabels(t, globalEndpoint, query, http.StatusOK, []string{"a-only", "b-only", "both"}, "3")
	})
	t.Run("global search explicit all", func(t *testing.T) {
		query := baseQuery()
		query.Set("label_mode", "all")
		assertLabels(t, globalEndpoint, query, http.StatusOK, []string{"both"}, "1")
	})
	t.Run("global search invalid mode", func(t *testing.T) {
		query := baseQuery()
		query.Set("label_mode", "invalid")
		assertLabels(t, globalEndpoint, query, http.StatusBadRequest, nil, "")
	})

	// the private repository is invisible without a token on both endpoints
	link, _ := url.Parse(repoEndpoint)
	link.RawQuery = baseQuery().Encode()
	MakeRequest(t, NewRequest(t, "GET", link.String()), http.StatusNotFound)

	link, _ = url.Parse(globalEndpoint)
	link.RawQuery = baseQuery().Encode()
	anonResp := MakeRequest(t, NewRequest(t, "GET", link.String()), http.StatusOK)
	assert.Empty(t, issueTitles(anonResp))

	// a public repository stays visible to anonymous requests after switching it
	req := NewRequestWithJSON(t, "PATCH", "/api/v1/repos/"+repoPath, &structs.EditRepoOption{
		Private: new(bool),
	}).AddTokenAuth(token)
	MakeRequest(t, req, http.StatusOK)

	link, _ = url.Parse(repoEndpoint)
	link.RawQuery = baseQuery().Encode()
	resp := MakeRequest(t, NewRequest(t, "GET", link.String()), http.StatusOK)
	assert.ElementsMatch(t, []string{"both"}, issueTitles(resp))
}

func toAnySlice(values []string) []any {
	ret := make([]any, len(values))
	for i, value := range values {
		ret[i] = value
	}
	return ret
}
