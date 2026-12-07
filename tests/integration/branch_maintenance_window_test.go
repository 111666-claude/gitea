// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/services/branchmaintenance"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBranchMaintenanceWindow verifies the expirable per-branch freeze end to end
// with two users (a designated maintainer = repo owner user2, and a write
// collaborator user4), a frozen clock, and one protection-rule edit performed
// while the window is active. Every write entry point is exercised: git push,
// web file editing and pull request merge.
func TestBranchMaintenanceWindow(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, serverURL *url.URL) {
		// Audit events are opt-in via configuration; enable the database sink for this run.
		defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()

		// Frozen clock: the window stays inside its range until we explicitly advance it.
		frozenAt := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
		clockNow := frozenAt
		defer test.MockVariableValue(&branchmaintenance.NowFunc, func() time.Time { return clockNow })()

		owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		developer := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user4"})
		require.Equal(t, "user2", owner.Name)
		require.False(t, developer.IsAdmin)

		repo, err := repo_service.CreateRepository(t.Context(), owner, owner, repo_service.CreateRepoOptions{
			Name:          "branch-maintenance-verify",
			Description:   "maintenance window verification",
			AutoInit:      false,
			DefaultBranch: "master",
			IsPrivate:     false,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = repo_service.DeleteRepositoryDirectly(context.Background(), repo.ID) })
		fullName := repo.FullName()

		// Local seed repository with the initial master commit plus an older branch.
		seedPath := t.TempDir()
		doGitInitTestRepository(seedPath)(t)
		ownerRemote := maintenanceRemoteURL(serverURL, fullName, owner.Name)
		doGitAddRemote(seedPath, "origin", ownerRemote)(t)
		doGitPushTestRepository(seedPath, "origin", "master")(t)

		doGitCreateBranch(seedPath, "old-branch")(t)
		doGitCheckoutWriteFileCommit(localGitAddCommitOptions{
			LocalRepoPath: seedPath, CheckoutBranch: "old-branch",
			TreeFilePath: "old-branch-file.txt", TreeFileContent: "created before the window\n",
		})(t)
		doGitPushTestRepository(seedPath, "origin", "old-branch")(t)
		doGitCheckoutBranch(seedPath, "master")(t)

		// The second user is a write collaborator but is not a designated maintainer.
		sessionOwner := loginUser(t, owner.Name)
		tokenOwner := getTokenForLoggedInUser(t, sessionOwner, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
		sessionDeveloper := loginUser(t, developer.Name)
		tokenDeveloper := getTokenForLoggedInUser(t, sessionDeveloper, auth_model.AccessTokenScopeWriteRepository)

		collabReq := NewRequestWithJSON(t, http.MethodPut,
			"/api/v1/repos/"+fullName+"/collaborators/"+developer.Name,
			map[string]any{"permission": "write"}).AddTokenAuth(tokenOwner)
		collabResp := MakeRequest(t, collabReq, NoExpectedStatus)
		assert.Contains(t, []int{http.StatusNoContent, http.StatusOK}, collabResp.Code)
		unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: repo.ID, UserID: developer.ID, Mode: 2})

		// Baseline protection on master allows ordinary write users to push and merge.
		protectReq := NewRequestWithJSON(t, http.MethodPost,
			"/api/v1/repos/"+fullName+"/branch_protections",
			&api.CreateBranchProtectionOption{RuleName: "master", EnablePush: true}).AddTokenAuth(tokenOwner)
		MakeRequest(t, protectReq, http.StatusCreated)
		rule, err := git_model.GetProtectedBranchRuleByName(t.Context(), repo.ID, "master")
		require.NoError(t, err)
		require.NotNil(t, rule)
		assert.Equal(t, int64(1), rule.Version, "new rule starts at version 1")

		// Start the maintenance window: only user2 may write until frozenAt+1h.
		window, err := branchmaintenance.StartWindow(t.Context(), repo, owner, branchmaintenance.WindowOptions{
			BranchName:     "master",
			Start:          frozenAt.Add(-time.Minute),
			End:            frozenAt.Add(time.Hour),
			AllowedUserIDs: []int64{owner.ID},
			Note:           "release day freeze",
		})
		require.NoError(t, err)
		assert.Equal(t, int64(1), window.Version)
		assert.True(t, window.IsActiveAt(clockNow))

		runPush := func(dir string, args ...string) (string, error) {
			stdout, stderr, pushErr := gitcmd.NewCommand("push").AddDynamicArguments(args...).
				WithDir(dir).RunStdString(t.Context())
			return stdout + stderr, pushErr
		}

		// ---- Entry 1: git push -------------------------------------------------
		developerClone := t.TempDir()
		doGitClone(developerClone, maintenanceRemoteURL(serverURL, fullName, developer.Name))(t)
		doGitCheckoutWriteFileCommit(localGitAddCommitOptions{
			LocalRepoPath: developerClone, CheckoutBranch: "master",
			TreeFilePath: "push-by-user4.txt", TreeFileContent: "ordinary developer push\n",
		})(t)
		pushOutput, pushErr := runPush(developerClone, "origin", "master")
		require.Error(t, pushErr, "user4 push to frozen master must be rejected")
		assert.Contains(t, strings.ToLower(pushOutput), "maintenance window", "hook output: %s", pushOutput)

		// The designated maintainer can still push directly.
		doGitCheckoutWriteFileCommit(localGitAddCommitOptions{
			LocalRepoPath: seedPath, CheckoutBranch: "master",
			TreeFilePath: "push-by-user2.txt", TreeFileContent: "maintainer push\n",
		})(t)
		doGitPushTestRepository(seedPath, "origin", "master")(t)

		// Branches without a window (including the pre-existing old-branch) stay writable for user4.
		doGitCheckoutWriteFileCommit(localGitAddCommitOptions{
			LocalRepoPath: developerClone, CheckoutBranch: "old-branch",
			TreeFilePath: "old-branch-user4.txt", TreeFileContent: "unaffected branch\n",
		})(t)
		doGitPushTestRepository(developerClone, "origin", "old-branch")(t)

		// ---- Entry 2: web editing ----------------------------------------------
		blockedEdit := testEditorActionPostRequest(t, sessionDeveloper, "/"+fullName+"/_new/master/", map[string]string{
			"tree_path":     "web-edit-by-user4.txt",
			"content":       "should be rejected\n",
			"commit_choice": "direct",
		})
		assert.Equal(t, http.StatusBadRequest, blockedEdit.Code)
		assert.Contains(t, test.ParseJSONError(blockedEdit.Body.Bytes()).ErrorMessage, "maintenance window")

		rawReq := NewRequest(t, "GET", "/api/v1/repos/"+fullName+"/raw/master/web-edit-by-user4.txt").AddTokenAuth(tokenDeveloper)
		assert.Equal(t, http.StatusNotFound, MakeRequest(t, rawReq, NoExpectedStatus).Code, "rejected web edit must not create the file")

		// The designated maintainer can edit through the web editor.
		testEditorActionEdit(t, sessionOwner, owner.Name, repo.Name, "_new", "master", "", map[string]string{
			"tree_path":     "web-edit-by-user2.txt",
			"content":       "maintainer web edit\n",
			"commit_choice": "direct",
		})

		// ---- Entry 3: merge writes ---------------------------------------------
		doGitCreateBranch(seedPath, "feature-merge")(t)
		doGitCheckoutWriteFileCommit(localGitAddCommitOptions{
			LocalRepoPath: seedPath, CheckoutBranch: "feature-merge",
			TreeFilePath: "feature-merge.txt", TreeFileContent: "ready to merge\n",
		})(t)
		doGitPushTestRepository(seedPath, "origin", "feature-merge")(t)

		prResp := MakeRequest(t, NewRequestWithJSON(t, http.MethodPost,
			"/api/v1/repos/"+fullName+"/pulls", &api.CreatePullRequestOption{
				Title: "maintenance window merge check", Head: "feature-merge", Base: "master",
			}).AddTokenAuth(tokenOwner), http.StatusCreated)
		pr := DecodeJSON[api.PullRequest](t, prResp, api.PullRequest{})
		require.NotZero(t, pr.Index)
		mergeURL := fmt.Sprintf("/api/v1/repos/%s/pulls/%d/merge", fullName, pr.Index)

		blockedMerge := MakeRequest(t, NewRequestWithJSON(t, http.MethodPost, mergeURL,
			map[string]string{"do": "merge"}).AddTokenAuth(tokenDeveloper), NoExpectedStatus)
		assert.Equal(t, http.StatusForbidden, blockedMerge.Code)
		assert.Contains(t, blockedMerge.Body.String(), "maintenance window")

		MakeRequest(t, NewRequestWithJSON(t, http.MethodPost, mergeURL,
			map[string]string{"do": "merge"}).AddTokenAuth(tokenOwner), http.StatusOK)
		mergedPR := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, Index: pr.Index})
		assert.True(t, mergedPR.HasMerged, "designated maintainer merge must succeed")

		// ---- In-window protection rule edit with version condition -------------
		// While the window is active, someone edits the underlying protection rule
		// through the real web settings form. The window is an overlay and must not
		// snapshot or restore this row.
		sessionOwner.MakeRequest(t, NewRequestWithValues(t, "POST", "/"+fullName+"/settings/branches/edit", map[string]string{
			"rule_name":                  "master",
			"enable_push":                "all", // web form value for "all users with write access"
			"block_admin_merge_override": "true",
		}), http.StatusOK)
		rule, err = git_model.GetProtectedBranchRuleByName(t.Context(), repo.ID, "master")
		require.NoError(t, err)
		assert.True(t, rule.BlockAdminMergeOverride, "in-window rule edit is applied")
		assert.Equal(t, int64(2), rule.Version, "rule edit advances the optimistic version")

		// A stale version on the protection rule update is rejected by the CAS.
		staleRule := *rule
		staleRule.Version = 1
		err = git_model.UpdateProtectBranch(t.Context(), repo, &staleRule, git_model.WhitelistOptions{})
		require.ErrorIs(t, err, git_model.ErrProtectedBranchVersionConflict)

		// Window start/stop/edit transitions carry their own version condition.
		_, err = branchmaintenance.StopWindow(t.Context(), repo, owner, "master", 99)
		require.ErrorIs(t, err, git_model.ErrMaintenanceWindowVersionConflict)

		updatedWindow, err := branchmaintenance.UpdateWindow(t.Context(), repo, owner, "master", branchmaintenance.UpdateWindowOptions{
			ExpectedVersion: 1,
			End:             frozenAt.Add(2 * time.Hour),
			AllowedUserIDs:  []int64{owner.ID},
			Note:            "extended while frozen",
		})
		require.NoError(t, err)
		assert.Equal(t, int64(2), updatedWindow.Version)

		_, err = branchmaintenance.StopWindow(t.Context(), repo, owner, "master", 1) // version 1 is stale now
		require.ErrorIs(t, err, git_model.ErrMaintenanceWindowVersionConflict)

		// ---- Expiry: automatic recovery, no rollback of the in-window edit ------
		clockNow = frozenAt.Add(3 * time.Hour)
		// The per-minute cron reaper may race this explicit call; the CAS in the
		// reaper makes exactly one transition, so assert on the persisted state.
		_, err = branchmaintenance.ExpireDueWindows(t.Context())
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			w, e := git_model.GetMaintenanceWindowByBranch(t.Context(), repo.ID, "master")
			return e == nil && w != nil && w.Status == git_model.MaintenanceWindowExpired
		}, 5*time.Second, 50*time.Millisecond)

		masterWindow, err := git_model.GetMaintenanceWindowByBranch(t.Context(), repo.ID, "master")
		require.NoError(t, err)
		assert.Equal(t, git_model.MaintenanceWindowExpired, masterWindow.Status)
		assert.Equal(t, int64(3), masterWindow.Version)
		require.NoError(t, branchmaintenance.CheckWriteAllowed(t.Context(), repo.ID, "master", developer),
			"after expiry the ordinary user is allowed through the window gate again")

		// End-to-end recovery through the git entry after the clock passes the end.
		recoveredClone := t.TempDir()
		doGitClone(recoveredClone, maintenanceRemoteURL(serverURL, fullName, developer.Name))(t)
		doGitCheckoutWriteFileCommit(localGitAddCommitOptions{
			LocalRepoPath: recoveredClone, CheckoutBranch: "master",
			TreeFilePath: "after-expiry.txt", TreeFileContent: "post expiry push\n",
		})(t)
		recoveryOutput, recoveryErr := runPush(recoveredClone, "origin", "master")
		require.NoError(t, recoveryErr, "user4 push after expiry must succeed: %s", recoveryOutput)

		ruleAfterExpiry, err := git_model.GetProtectedBranchRuleByName(t.Context(), repo.ID, "master")
		require.NoError(t, err)
		assert.True(t, ruleAfterExpiry.BlockAdminMergeOverride, "the in-window protection edit must survive expiry (no rollback)")
		assert.Equal(t, int64(2), ruleAfterExpiry.Version, "the failed stale CAS must not have written the rule")

		// ---- Audit trail --------------------------------------------------------
		platformEvents, _, err := audit_model.FindEvents(t.Context(), &audit_model.EventSearchOptions{
			ScopeType: audit_model.ScopeRepository, ScopeID: repo.ID,
		})
		require.NoError(t, err)
		actionCounts := make(map[audit_model.Action]int)
		for _, e := range platformEvents {
			actionCounts[e.Action]++
		}
		assert.GreaterOrEqual(t, actionCounts[audit_model.RepositoryBranchMaintenanceStart], 1)
		assert.GreaterOrEqual(t, actionCounts[audit_model.RepositoryBranchMaintenanceUpdate], 1)
		assert.GreaterOrEqual(t, actionCounts[audit_model.RepositoryBranchMaintenanceExpire], 1)
		assert.GreaterOrEqual(t, actionCounts[audit_model.RepositoryBranchProtectionAdd], 1)
		assert.GreaterOrEqual(t, actionCounts[audit_model.RepositoryBranchProtectionUpdate], 1)

		windowEvents, err := git_model.FindMaintenanceWindowEventsByRepo(t.Context(), repo.ID, 200)
		require.NoError(t, err)
		var masterActions []git_model.MaintenanceWindowAction
		var masterActors []int64
		for _, e := range windowEvents {
			if e.WindowID == masterWindow.ID {
				masterActions = append(masterActions, e.Action)
				masterActors = append(masterActors, e.ActorID)
			}
		}
		slices.Reverse(masterActions) // query is newest-first
		slices.Reverse(masterActors)
		assert.Equal(t, []git_model.MaintenanceWindowAction{
			git_model.MaintenanceWindowActionStart,
			git_model.MaintenanceWindowActionUpdate,
			git_model.MaintenanceWindowActionExpire,
		}, masterActions)
		assert.Equal(t, []int64{owner.ID, owner.ID, 0}, masterActors, "expiry is recorded as the system actor")

		// ---- Web management UI: render, start/update/stop with versions ---------
		page := sessionOwner.MakeRequest(t, NewRequest(t, "GET", "/"+fullName+"/settings/branches/maintenance"), http.StatusOK)
		assert.Contains(t, page.Body.String(), "Maintenance Windows")
		assert.Contains(t, page.Body.String(), "master")

		uiEnd := clockNow.Add(2 * time.Hour).Local().Format("2006-01-02T15:04")
		sessionOwner.MakeRequest(t, NewRequestWithValues(t, http.MethodPost,
			"/"+fullName+"/settings/branches/maintenance/start", map[string]string{
				"branch_name":   "ui-window",
				"end_at":        uiEnd,
				"allowed_users": owner.Name,
				"note":          "created from the web UI",
			}), http.StatusSeeOther)
		uiWindow, err := git_model.GetMaintenanceWindowByBranch(t.Context(), repo.ID, "ui-window")
		require.NoError(t, err)
		require.NotNil(t, uiWindow)
		assert.Equal(t, git_model.MaintenanceWindowActive, uiWindow.Status)
		assert.Equal(t, int64(1), uiWindow.Version)

		uiEndUpdated := clockNow.Add(3 * time.Hour).Local().Format("2006-01-02T15:04")
		sessionOwner.MakeRequest(t, NewRequestWithValues(t, http.MethodPost,
			"/"+fullName+"/settings/branches/maintenance/update", map[string]string{
				"branch_name":   "ui-window",
				"version":       "1",
				"end_at":        uiEndUpdated,
				"allowed_users": owner.Name,
				"note":          "updated from the web UI",
			}), http.StatusSeeOther)
		uiWindow, err = git_model.GetMaintenanceWindowByBranch(t.Context(), repo.ID, "ui-window")
		require.NoError(t, err)
		assert.Equal(t, int64(2), uiWindow.Version)
		assert.Equal(t, "updated from the web UI", uiWindow.Note)

		sessionOwner.MakeRequest(t, NewRequestWithValues(t, http.MethodPost,
			"/"+fullName+"/settings/branches/maintenance/stop", map[string]string{
				"branch_name": "ui-window",
				"version":     "2",
			}), http.StatusSeeOther)
		uiWindow, err = git_model.GetMaintenanceWindowByBranch(t.Context(), repo.ID, "ui-window")
		require.NoError(t, err)
		assert.Equal(t, git_model.MaintenanceWindowStopped, uiWindow.Status)

		historyPage := sessionOwner.MakeRequest(t, NewRequest(t, "GET", "/"+fullName+"/settings/branches/maintenance"), http.StatusOK)
		assert.Contains(t, historyPage.Body.String(), "Audit history")
		assert.Contains(t, historyPage.Body.String(), "ui-window")
	})
}

func maintenanceRemoteURL(base *url.URL, fullName, username string) *url.URL {
	remote := *base
	remote.Path = fullName + ".git"
	remote.User = url.UserPassword(username, userPassword)
	return &remote
}
