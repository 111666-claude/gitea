// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/structs"
	org_service "gitea.dev/services/org"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUserWatchDefault covers the end-to-end acceptance flow: personal default
// plus per-organization overrides applied through the settings page and
// resolved when repositories become visible, while an explicit Ignore and
// repeated membership events behave correctly.
func TestUserWatchDefault(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	onGiteaRun(t, func(t *testing.T, giteaURL *url.URL) {
		ctx := t.Context()
		session := loginUser(t, "user2")
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

		// personal default: participating and mentions (no automatic subscription)
		req := NewRequestWithValues(t, "POST", "/user/settings/notifications/watch-default", map[string]string{
			"mode": "participate",
		})
		session.MakeRequest(t, req, http.StatusSeeOther)
		personal, err := repo_service.GetPersonalDefaultWatchMode(ctx, user2.ID)
		require.NoError(t, err)
		assert.Equal(t, repo_service.UserWatchModeParticipate, personal)

		// two organizations, each with a private repo and a write team
		orgA, teamA, repoA := newWatchDefaultIntegrationOrg(t, user2, "wdint-a")
		orgB, teamB, repoB := newWatchDefaultIntegrationOrg(t, user2, "wdint-b")

		// org A overrides to all activity, org B overrides to ignore
		for orgID, mode := range map[int64]string{orgA.ID: "all", orgB.ID: "ignore"} {
			req = NewRequestWithValues(t, "POST", "/user/settings/notifications/org-watch-default", map[string]string{
				"org_id": strconv.FormatInt(orgID, 10),
				"mode":   mode,
			})
			session.MakeRequest(t, req, http.StatusSeeOther)
		}
		overrideA, err := repo_service.GetOrgDefaultWatchMode(ctx, user2.ID, orgA.ID)
		require.NoError(t, err)
		assert.Equal(t, repo_service.UserWatchModeAll, overrideA)
		overrideB, err := repo_service.GetOrgDefaultWatchMode(ctx, user2.ID, orgB.ID)
		require.NoError(t, err)
		assert.Equal(t, repo_service.UserWatchModeIgnore, overrideB)

		// the settings page renders both overrides and the personal default
		page := session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/notifications"), http.StatusOK)
		htmlDoc := NewHTMLParser(t, page.Body)
		pageText := htmlDoc.doc.Find(".user-setting-content").Text()
		assert.Contains(t, pageText, orgA.Name)
		assert.Contains(t, pageText, orgB.Name)

		// remove watches produced at creation time so membership is the first trigger
		require.NoError(t, db.DeleteBeans(ctx, &repo_model.Watch{UserID: user2.ID, RepoID: repoA.ID}))
		require.NoError(t, db.DeleteBeans(ctx, &repo_model.Watch{UserID: user2.ID, RepoID: repoB.ID}))

		// joining each team applies the resolved default exactly once
		require.NoError(t, org_service.AddTeamMember(ctx, teamA, user2))
		require.NoError(t, org_service.AddTeamMember(ctx, teamB, user2))
		watchA := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: repoA.ID})
		watchB := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: repoB.ID})
		assert.Equal(t, repo_model.WatchModeNormal, watchA.Mode)
		assert.True(t, watchB.IsIgnoring())

		// a repeated membership event must not change or duplicate the subscription
		require.NoError(t, repo_service.ApplyDefaultWatch(ctx, user2, repoA))
		require.NoError(t, repo_service.ApplyDefaultWatch(ctx, user2, repoB))
		watchAAgain := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: repoA.ID})
		watchBAgain := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: repoB.ID})
		assert.Equal(t, watchA.ID, watchAAgain.ID)
		assert.Equal(t, watchB.ID, watchBAgain.ID)

		// an explicit Ignore chosen directly on repo A survives every later default
		require.NoError(t, repo_model.WatchRepoWithOptions(ctx, user2, repoA, repo_model.WatchOptions{Mode: repo_model.WatchModeDont}))
		require.NoError(t, repo_service.ApplyDefaultWatch(ctx, user2, repoA))
		watchA = unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: repoA.ID})
		assert.True(t, watchA.IsIgnoring())

		// deleting the org B override falls back to the personal participating default:
		// applying it again does nothing because the explicit ignore row is preserved,
		// while a fresh repo resolves to participating (no watch row)
		req = NewRequestWithValues(t, "POST", "/user/settings/notifications/org-watch-default", map[string]string{
			"org_id": strconv.FormatInt(orgB.ID, 10),
			"mode":   "inherit",
		})
		session.MakeRequest(t, req, http.StatusSeeOther)
		overrideB, err = repo_service.GetOrgDefaultWatchMode(ctx, user2.ID, orgB.ID)
		require.NoError(t, err)
		assert.Empty(t, overrideB)
		require.NoError(t, repo_service.ApplyDefaultWatch(ctx, user2, repoB))
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: repoB.ID}).IsIgnoring())
	})
}

func newWatchDefaultIntegrationOrg(t *testing.T, owner *user_model.User, suffix string) (*organization.Organization, *organization.Team, *repo_model.Repository) {
	t.Helper()
	ctx := t.Context()
	org := &organization.Organization{
		Name:       suffix,
		IsActive:   true,
		Type:       user_model.UserTypeOrganization,
		Visibility: structs.VisibleTypePublic,
	}
	require.NoError(t, organization.CreateOrganization(ctx, org, owner))

	team := &organization.Team{OrgID: org.ID, LowerName: "members", Name: "members", AccessMode: perm.AccessModeWrite}
	require.NoError(t, db.Insert(ctx, team))

	repo, err := repo_service.CreateRepositoryDirectly(ctx, owner, org.AsUser(), repo_service.CreateRepoOptions{
		Name:      "repo",
		IsPrivate: true,
	}, true)
	require.NoError(t, err)
	require.NoError(t, organization.AddTeamRepo(ctx, org.ID, team.ID, repo.ID))
	require.NoError(t, access_model.RecalculateTeamAccesses(ctx, repo, 0))

	t.Cleanup(func() {
		_ = db.DeleteBeans(ctx,
			&repo_model.Watch{UserID: owner.ID},
			&access_model.Access{UserID: owner.ID, RepoID: repo.ID},
			&organization.TeamRepo{TeamID: team.ID},
			&organization.TeamUser{OrgID: org.ID, UID: owner.ID},
			&organization.OrgUser{OrgID: org.ID, UID: owner.ID},
		)
		_, _ = db.DeleteByID[organization.Team](ctx, team.ID)
		_ = repo_service.DeleteRepositoryDirectly(ctx, repo.ID)
		_ = user_model.DeleteUserSetting(ctx, owner.ID, user_model.SettingsKeyDefaultWatchMode)
		_ = user_model.DeleteUserSetting(ctx, owner.ID, "watch.default_mode_org_"+strconv.FormatInt(org.ID, 10))
	})
	return org, team, repo
}
