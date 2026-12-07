// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// collaboratorProbePaths covers the surfaces called out in the requirement:
// code browsing/raw access, issues and archive downloads, both web sessions and API.
// codeFile must be a file that exists on the master branch of the fixture repository.
func collaboratorProbePaths(owner, repo, codeFile string) (webPaths, apiPaths []string) {
	webPaths = []string{
		fmt.Sprintf("/%s/%s/src/branch/master/%s", owner, repo, codeFile),
		fmt.Sprintf("/%s/%s/raw/branch/master/%s", owner, repo, codeFile),
		fmt.Sprintf("/%s/%s/issues", owner, repo),
		fmt.Sprintf("/%s/%s/archive/master.tar.gz", owner, repo),
	}
	apiPaths = []string{
		fmt.Sprintf("/api/v1/repos/%s/%s/contents/%s", owner, repo, codeFile),
		fmt.Sprintf("/api/v1/repos/%s/%s/issues?state=all", owner, repo),
		fmt.Sprintf("/api/v1/repos/%s/%s/archive/master.tar.gz", owner, repo),
	}
	return webPaths, apiPaths
}

func assertCollaboratorWebProbes(t *testing.T, session *TestSession, owner, repo, codeFile string, want int) {
	t.Helper()
	webPaths, _ := collaboratorProbePaths(owner, repo, codeFile)
	for _, path := range webPaths {
		resp := session.MakeRequest(t, NewRequest(t, http.MethodGet, path), want)
		if want == http.StatusOK && strings.Contains(path, "/archive/") {
			assert.NotEmpty(t, resp.Body.Bytes(), "archive response should have a body: %s", path)
		}
	}
}

func assertCollaboratorAPIProbes(t *testing.T, session *TestSession, token, owner, repo, codeFile string, want int) {
	t.Helper()
	_, apiPaths := collaboratorProbePaths(owner, repo, codeFile)
	for _, path := range apiPaths {
		req := NewRequest(t, http.MethodGet, path).AddTokenAuth(token)
		session.MakeRequest(t, req, want)
	}
}

func addCollaboratorViaAPI(t *testing.T, ownerToken, owner, repo, username string, body *api.AddCollaboratorOption) {
	t.Helper()
	req := NewRequestWithJSON(t, http.MethodPut,
		fmt.Sprintf("/api/v1/repos/%s/%s/collaborators/%s", owner, repo, username), body).
		AddTokenAuth(ownerToken)
	MakeRequest(t, req, http.StatusNoContent)
}

func TestRepoCollaboratorExpiry(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}) // user2 owns private repo2
	reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})

	ownerCtx := NewAPITestContext(t, owner.Name, "repo2", auth_model.AccessTokenScopeWriteRepository)
	reviewerSession := loginUser(t, reviewer.Name)
	reviewerToken := getTokenForLoggedInUser(t, reviewerSession, auth_model.AccessTokenScopeAll)
	otherSession := loginUser(t, other.Name)

	t.Run("StrangerHasNoAccess", func(t *testing.T) {
		assertCollaboratorWebProbes(t, reviewerSession, owner.Name, "repo2", "line.svg", http.StatusNotFound)
		assertCollaboratorAPIProbes(t, reviewerSession, reviewerToken, owner.Name, "repo2", "line.svg", http.StatusNotFound)
	})

	t.Run("IndefiniteCollaboratorKeepsAccess", func(t *testing.T) {
		// Old collaborators without an end time stay fully compatible.
		permission := api.RepoWritePermissionWrite
		addCollaboratorViaAPI(t, ownerCtx.Token, owner.Name, "repo2", reviewer.Name,
			&api.AddCollaboratorOption{Permission: &permission})

		assertCollaboratorWebProbes(t, reviewerSession, owner.Name, "repo2", "line.svg", http.StatusOK)
		assertCollaboratorAPIProbes(t, reviewerSession, reviewerToken, owner.Name, "repo2", "line.svg", http.StatusOK)

		collab := unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: 2, UserID: reviewer.ID})
		assert.Zero(t, collab.ExpiredUnix)
	})

	// Freeze the server clock for the expiry transition. All later time judgments use this clock.
	frozen := time.Now().Truncate(time.Second)
	unmockClock := timeutil.MockSet(frozen)
	defer unmockClock()
	expiry := frozen.Add(2 * time.Hour)

	t.Run("FutureExpiryKeepsAccess", func(t *testing.T) {
		expiresAt := expiry.Format(time.RFC3339)
		permission := api.RepoWritePermissionWrite
		addCollaboratorViaAPI(t, ownerCtx.Token, owner.Name, "repo2", reviewer.Name,
			&api.AddCollaboratorOption{Permission: &permission, ExpiresAt: optional.Some(&expiresAt)})

		collab := unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: 2, UserID: reviewer.ID})
		assert.Equal(t, timeutil.TimeStamp(expiry.Unix()), collab.ExpiredUnix)
		assert.False(t, collab.IsExpired())

		assertCollaboratorWebProbes(t, reviewerSession, owner.Name, "repo2", "line.svg", http.StatusOK)
		assertCollaboratorAPIProbes(t, reviewerSession, reviewerToken, owner.Name, "repo2", "line.svg", http.StatusOK)

		req := NewRequestf(t, http.MethodGet, "/api/v1/repos/%s/repo2/collaborators/%s/permission", owner.Name, reviewer.Name).
			AddTokenAuth(ownerCtx.Token)
		resp := MakeRequest(t, req, http.StatusOK)
		perm := DecodeJSON(t, resp, &api.RepoCollaboratorPermission{})
		assert.Equal(t, api.AccessLevelNameWrite, perm.Permission)
		require.NotNil(t, perm.ExpiresAt)
		assert.Equal(t, expiry.Unix(), perm.ExpiresAt.Unix())
	})

	t.Run("ExpiredGrantDeniesLoggedInSession", func(t *testing.T) {
		timeutil.MockSet(frozen.Add(3 * time.Hour))

		collab := unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: 2, UserID: reviewer.ID})
		assert.True(t, collab.IsExpired())

		// The same logged-in session and token that worked before are now denied server-side.
		assertCollaboratorWebProbes(t, reviewerSession, owner.Name, "repo2", "line.svg", http.StatusNotFound)
		assertCollaboratorAPIProbes(t, reviewerSession, reviewerToken, owner.Name, "repo2", "line.svg", http.StatusNotFound)

		// The management API still shows the direct grant with its past end time to the owner.
		req := NewRequestf(t, http.MethodGet, "/api/v1/repos/%s/repo2/collaborators/%s/permission", owner.Name, reviewer.Name).
			AddTokenAuth(ownerCtx.Token)
		resp := MakeRequest(t, req, http.StatusOK)
		perm := DecodeJSON(t, resp, &api.RepoCollaboratorPermission{})
		assert.Equal(t, api.AccessLevelNameNone, perm.Permission)
		require.NotNil(t, perm.ExpiresAt)
		assert.True(t, perm.ExpiresAt.Before(frozen.Add(3*time.Hour)))

		// The settings page renders the expired badge for the stale direct grant.
		pageResp := ownerCtx.Session.MakeRequest(t,
			NewRequest(t, http.MethodGet, "/user2/repo2/settings/collaboration"), http.StatusOK)
		assert.Contains(t, pageResp.Body.String(), "Expired")
	})

	t.Run("RevocationTakesEffectImmediately", func(t *testing.T) {
		// A second user with a plain indefinite grant: deleting the row must deny at once,
		// independent of any clock movement.
		permission := api.RepoWritePermissionRead
		addCollaboratorViaAPI(t, ownerCtx.Token, owner.Name, "repo2", other.Name,
			&api.AddCollaboratorOption{Permission: &permission})
		assertCollaboratorWebProbes(t, otherSession, owner.Name, "repo2", "line.svg", http.StatusOK)

		req := NewRequestf(t, http.MethodDelete, "/api/v1/repos/%s/repo2/collaborators/%s", owner.Name, other.Name).
			AddTokenAuth(ownerCtx.Token)
		MakeRequest(t, req, http.StatusNoContent)
		unittest.AssertNotExistsBean(t, &repo_model.Collaboration{RepoID: 2, UserID: other.ID})

		assertCollaboratorWebProbes(t, otherSession, owner.Name, "repo2", "line.svg", http.StatusNotFound)
	})
}

func TestRepoCollaboratorExpiryWithTeamGrant(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	// org3 owns private repo3; user2 is an org owner and user4 is a write member of team1
	// which is attached to repo3 (fixtures team_user/team_repo).
	orgOwnerSession := loginUser(t, "user2")
	orgOwnerToken := getTokenForLoggedInUser(t, orgOwnerSession, auth_model.AccessTokenScopeWriteRepository)
	reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	reviewerSession := loginUser(t, reviewer.Name)
	reviewerToken := getTokenForLoggedInUser(t, reviewerSession, auth_model.AccessTokenScopeAll)

	const owner, repo = "org3", "repo3"

	t.Run("TeamGrantWorksBeforeDirectGrant", func(t *testing.T) {
		teams, err := organization.GetUserRepoTeams(t.Context(), 3, reviewer.ID, 3)
		require.NoError(t, err)
		require.Len(t, teams, 1)
		assert.Equal(t, "team1", teams[0].LowerName)

		assertCollaboratorWebProbes(t, reviewerSession, owner, repo, "README.md", http.StatusOK)
		assertCollaboratorAPIProbes(t, reviewerSession, reviewerToken, owner, repo, "README.md", http.StatusOK)
	})

	frozen := time.Now().Truncate(time.Second)
	unmockClock := timeutil.MockSet(frozen)
	defer unmockClock()

	t.Run("DirectExpiringGrantOverlapsTeamGrant", func(t *testing.T) {
		expiryText := frozen.Add(2 * time.Hour).Format(time.RFC3339)
		permission := api.RepoWritePermissionRead
		addCollaboratorViaAPI(t, orgOwnerToken, owner, repo, reviewer.Name,
			&api.AddCollaboratorOption{Permission: &permission, ExpiresAt: optional.Some(&expiryText)})

		// Effective permission is the max of the direct read grant and the team write grant.
		req := NewRequestf(t, http.MethodGet, "/api/v1/repos/%s/%s/collaborators/%s/permission", owner, repo, reviewer.Name).
			AddTokenAuth(orgOwnerToken)
		resp := MakeRequest(t, req, http.StatusOK)
		perm := DecodeJSON(t, resp, &api.RepoCollaboratorPermission{})
		assert.Equal(t, api.AccessLevelNameWrite, perm.Permission)
		require.NotNil(t, perm.ExpiresAt)

		assertCollaboratorWebProbes(t, reviewerSession, owner, repo, "README.md", http.StatusOK)
	})

	t.Run("ExpiredDirectGrantDoesNotAffectTeamGrant", func(t *testing.T) {
		timeutil.MockSet(frozen.Add(3 * time.Hour))

		collab := unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: 3, UserID: reviewer.ID})
		assert.True(t, collab.IsExpired())

		// Team/org-granted independent access remains.
		assertCollaboratorWebProbes(t, reviewerSession, owner, repo, "README.md", http.StatusOK)
		assertCollaboratorAPIProbes(t, reviewerSession, reviewerToken, owner, repo, "README.md", http.StatusOK)

		req := NewRequestf(t, http.MethodGet, "/api/v1/repos/%s/%s/collaborators/%s/permission", owner, repo, reviewer.Name).
			AddTokenAuth(reviewerToken)
		resp := reviewerSession.MakeRequest(t, req, http.StatusOK)
		perm := DecodeJSON(t, resp, &api.RepoCollaboratorPermission{})
		assert.Equal(t, api.AccessLevelNameWrite, perm.Permission)
	})

	t.Run("RevokedDirectGrantDoesNotAffectTeamGrant", func(t *testing.T) {
		req := NewRequestf(t, http.MethodDelete, "/api/v1/repos/%s/%s/collaborators/%s", owner, repo, reviewer.Name).
			AddTokenAuth(orgOwnerToken)
		MakeRequest(t, req, http.StatusNoContent)
		unittest.AssertNotExistsBean(t, &repo_model.Collaboration{RepoID: 3, UserID: reviewer.ID})

		teams, err := organization.GetUserRepoTeams(t.Context(), 3, reviewer.ID, 3)
		require.NoError(t, err)
		assert.Len(t, teams, 1)

		assertCollaboratorWebProbes(t, reviewerSession, owner, repo, "README.md", http.StatusOK)
		assertCollaboratorAPIProbes(t, reviewerSession, reviewerToken, owner, repo, "README.md", http.StatusOK)
	})
}

func TestRepoCollaboratorExpiryOptionAndWebForm(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	ownerSession := loginUser(t, "user2")
	ownerToken := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	const owner, repo = "user2", "repo2"

	user11 := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user11"})

	t.Run("APIFieldSetPreserveClearAndValidate", func(t *testing.T) {
		// Set an explicit expiry.
		future := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
		expiryText := future.Format(time.RFC3339)
		permission := api.RepoWritePermissionRead
		addCollaboratorViaAPI(t, ownerToken, owner, repo, "user5",
			&api.AddCollaboratorOption{Permission: &permission, ExpiresAt: optional.Some(&expiryText)})
		collab := unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: 2, UserID: 5})
		assert.Equal(t, timeutil.TimeStamp(future.Unix()), collab.ExpiredUnix)

		// Omitting expires_at on an update preserves the existing expiry.
		write := api.RepoWritePermissionWrite
		addCollaboratorViaAPI(t, ownerToken, owner, repo, "user5",
			&api.AddCollaboratorOption{Permission: &write})
		collab = unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: 2, UserID: 5})
		assert.Equal(t, perm.AccessModeWrite, collab.Mode)
		assert.Equal(t, timeutil.TimeStamp(future.Unix()), collab.ExpiredUnix)

		// Explicit null clears the expiry (back to indefinite).
		addCollaboratorViaAPI(t, ownerToken, owner, repo, "user5",
			&api.AddCollaboratorOption{Permission: &write, ExpiresAt: optional.Some((*string)(nil))})
		collab = unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: 2, UserID: 5})
		assert.Zero(t, collab.ExpiredUnix)

		// Invalid time is rejected.
		req := NewRequestWithJSON(t, http.MethodPut,
			fmt.Sprintf("/api/v1/repos/%s/%s/collaborators/user5", owner, repo),
			map[string]any{"permission": "read", "expires_at": "not-a-time"}).
			AddTokenAuth(ownerToken)
		MakeRequest(t, req, http.StatusUnprocessableEntity)
	})

	t.Run("WebAddFormWithExpiry", func(t *testing.T) {
		expiryText := "2031-02-03T10:15"
		req := NewRequestWithValues(t, http.MethodPost, "/user2/repo2/settings/collaboration", map[string]string{
			"collaborator": "user11",
			"expires_at":   expiryText,
		})
		ownerSession.MakeRequest(t, req, http.StatusSeeOther)

		expected, err := time.ParseInLocation("2006-01-02T15:04", expiryText, setting.DefaultUILocation)
		require.NoError(t, err)
		collab := unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: 2, UserID: user11.ID})
		assert.Equal(t, timeutil.TimeStamp(expected.Unix()), collab.ExpiredUnix)
		assert.False(t, collab.IsExpired())

		// The settings page renders the new expiry column, the per-row edit form and the prefilled value.
		pageReq := NewRequest(t, http.MethodGet, "/user2/repo2/settings/collaboration")
		pageResp := ownerSession.MakeRequest(t, pageReq, http.StatusOK)
		page := pageResp.Body.String()
		assert.Contains(t, page, `action="/user2/repo2/settings/collaboration/expiry"`)
		assert.Contains(t, page, `name="expires_at"`)
		assert.Contains(t, page, `value="2031-02-03T10:15"`)
		assert.Contains(t, page, "No expiration") // other rows (none here) still render the never-expires label path
	})

	t.Run("WebExpiryEndpointClears", func(t *testing.T) {
		req := NewRequestWithValues(t, http.MethodPost, "/user2/repo2/settings/collaboration/expiry", map[string]string{
			"uid":        strconv.FormatInt(user11.ID, 10),
			"expires_at": "",
		})
		ownerSession.MakeRequest(t, req, http.StatusSeeOther)

		collab := unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: 2, UserID: user11.ID})
		assert.Zero(t, collab.ExpiredUnix)
	})
}
