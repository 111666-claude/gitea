// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"fmt"
	"strconv"
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resetUser2Watches removes every watch row the subtests create for user2 so
// each subtest starts from the fixture state (user2 has no watch rows there),
// and restores that state again when the subtest finishes.
func resetUser2Watches(t *testing.T) {
	t.Helper()
	require.NoError(t, db.DeleteBeans(t.Context(), &repo_model.Watch{UserID: 2}))
	t.Cleanup(func() {
		_ = db.DeleteBeans(t.Context(), &repo_model.Watch{UserID: 2})
	})
}

// setWatchDefaults writes the personal default and organization overrides for
// user2, returning a cleanup that restores the unset state.
func setWatchDefaults(t *testing.T, personal string, overrides map[int64]string) {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, user_model.SetUserSetting(ctx, 2, user_model.SettingsKeyDefaultWatchMode, personal))
	for orgID, mode := range overrides {
		require.NoError(t, SetOrgDefaultWatchMode(ctx, 2, orgID, mode))
	}
	t.Cleanup(func() {
		_ = user_model.DeleteUserSetting(ctx, 2, user_model.SettingsKeyDefaultWatchMode)
		for orgID := range overrides {
			_ = user_model.DeleteUserSetting(ctx, 2, "watch.default_mode_org_"+strconv.FormatInt(orgID, 10))
		}
	})
}

// newWatchDefaultOrg builds an isolated organization with one private repo and
// a write team, all with unique names so subtests never collide. The repo is
// created through CreateRepositoryDirectly, which also exercises the
// repository-creation trigger of ApplyDefaultWatch.
func newWatchDefaultOrg(t *testing.T, suffix string) (org *organization.Organization, team *organization.Team, repo *repo_model.Repository) {
	t.Helper()
	ctx := t.Context()
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

	orgName := "wdorg-" + suffix
	org = &organization.Organization{
		Name:       orgName,
		IsActive:   true,
		Type:       user_model.UserTypeOrganization,
		Visibility: structs.VisibleTypePublic,
	}
	require.NoError(t, organization.CreateOrganization(ctx, org, owner))

	team = &organization.Team{OrgID: org.ID, LowerName: "members", Name: "members", AccessMode: perm.AccessModeWrite}
	require.NoError(t, db.Insert(ctx, team))

	repo, err := CreateRepositoryDirectly(ctx, owner, org.AsUser(), CreateRepoOptions{Name: "org-repo", IsPrivate: true}, true)
	require.NoError(t, err)
	// the creation trigger already applied whatever default was active; drop it
	// so each subtest controls when ApplyDefaultWatch runs for the first time
	require.NoError(t, db.DeleteBeans(ctx, &repo_model.Watch{UserID: owner.ID, RepoID: repo.ID}))
	require.NoError(t, organization.AddTeamRepo(ctx, org.ID, team.ID, repo.ID))
	require.NoError(t, access_model.RecalculateTeamAccesses(ctx, repo, 0))

	t.Cleanup(func() {
		_ = db.DeleteBeans(ctx,
			&repo_model.Watch{UserID: 2},
			&access_model.Access{UserID: 2, RepoID: repo.ID},
			&organization.TeamRepo{TeamID: team.ID},
			&organization.TeamUser{OrgID: org.ID, UID: 2},
			&organization.OrgUser{OrgID: org.ID, UID: 2},
		)
		_, _ = db.DeleteByID[organization.Team](ctx, team.ID)
		_ = DeleteRepositoryDirectly(ctx, repo.ID)
	})
	return org, team, repo
}

func addWatchDefaultTeamMember(t *testing.T, team *organization.Team, userID int64) {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, organization.AddOrgUser(ctx, team.OrgID, userID))
	require.NoError(t, db.Insert(ctx, &organization.TeamUser{UID: userID, OrgID: team.OrgID, TeamID: team.ID}))
	t.Cleanup(func() {
		_ = db.DeleteBeans(ctx,
			&organization.TeamUser{UID: userID, TeamID: team.ID},
			&organization.OrgUser{OrgID: team.OrgID, UID: userID},
		)
	})
}

func TestApplyDefaultWatch(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	org3Repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3}) // owned by org3
	org3 := unittest.AssertExistsAndLoadBean(t, &organization.Organization{ID: 3})

	t.Run("unconfigured keeps instance auto-watch behavior", func(t *testing.T) {
		resetUser2Watches(t)
		reset := test.MockVariableValue(&setting.Service.AutoWatchNewRepos, true)
		defer reset()
		require.NoError(t, ApplyDefaultWatch(ctx, user2, org3Repo))
		watch := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: org3Repo.ID})
		assert.Equal(t, repo_model.WatchModeNormal, watch.Mode)
	})

	t.Run("unconfigured with auto-watch off stays participating", func(t *testing.T) {
		resetUser2Watches(t)
		reset := test.MockVariableValue(&setting.Service.AutoWatchNewRepos, false)
		defer reset()
		require.NoError(t, ApplyDefaultWatch(ctx, user2, org3Repo))
		unittest.AssertNotExistsBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: org3Repo.ID})
	})

	t.Run("personal participate default creates no watch row", func(t *testing.T) {
		resetUser2Watches(t)
		setWatchDefaults(t, UserWatchModeParticipate, nil)
		reset := test.MockVariableValue(&setting.Service.AutoWatchNewRepos, true)
		defer reset()
		require.NoError(t, ApplyDefaultWatch(ctx, user2, org3Repo))
		unittest.AssertNotExistsBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: org3Repo.ID})
	})

	t.Run("personal all default watches all events", func(t *testing.T) {
		resetUser2Watches(t)
		setWatchDefaults(t, UserWatchModeAll, nil)
		require.NoError(t, ApplyDefaultWatch(ctx, user2, org3Repo))
		watch := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: org3Repo.ID})
		assert.Equal(t, repo_model.WatchModeNormal, watch.Mode)
		assert.True(t, watch.IsWatchingAll())
	})

	t.Run("personal ignore default mutes the repo", func(t *testing.T) {
		resetUser2Watches(t)
		setWatchDefaults(t, UserWatchModeIgnore, nil)
		require.NoError(t, ApplyDefaultWatch(ctx, user2, org3Repo))
		watch := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: org3Repo.ID})
		assert.True(t, watch.IsIgnoring())
	})

	t.Run("explicit ignore is never overwritten by a later default", func(t *testing.T) {
		resetUser2Watches(t)
		setWatchDefaults(t, UserWatchModeAll, nil)
		require.NoError(t, repo_model.WatchRepoWithOptions(ctx, user2, org3Repo, repo_model.WatchOptions{Mode: repo_model.WatchModeDont}))
		require.NoError(t, ApplyDefaultWatch(ctx, user2, org3Repo))
		watch := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: org3Repo.ID})
		assert.True(t, watch.IsIgnoring())
	})

	t.Run("organization override beats personal default and deletion falls back", func(t *testing.T) {
		resetUser2Watches(t)
		org, team, repo := newWatchDefaultOrg(t, "override")
		addWatchDefaultTeamMember(t, team, user2.ID)
		setWatchDefaults(t, UserWatchModeIgnore, map[int64]string{org.ID: UserWatchModeAll})

		require.NoError(t, ApplyDefaultWatch(ctx, user2, repo))
		watch := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: repo.ID})
		assert.Equal(t, repo_model.WatchModeNormal, watch.Mode)

		// removing the override returns to the personal ignore default
		require.NoError(t, SetOrgDefaultWatchMode(ctx, user2.ID, org.ID, ""))
		require.NoError(t, db.DeleteBeans(ctx, &repo_model.Watch{UserID: user2.ID, RepoID: repo.ID}))
		require.NoError(t, ApplyDefaultWatch(ctx, user2, repo))
		watch = unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: repo.ID})
		assert.True(t, watch.IsIgnoring())
	})

	t.Run("repeated member events apply the default only once", func(t *testing.T) {
		resetUser2Watches(t)
		setWatchDefaults(t, UserWatchModeAll, nil)
		require.NoError(t, ApplyDefaultWatch(ctx, user2, org3Repo))
		first := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: org3Repo.ID})

		require.NoError(t, ApplyDefaultWatch(ctx, user2, org3Repo)) // duplicate event
		second := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: org3Repo.ID})
		assert.Equal(t, first.ID, second.ID)
		assert.Equal(t, first.Mode, second.Mode)
	})

	t.Run("two organizations resolve independently", func(t *testing.T) {
		resetUser2Watches(t)
		org, team, repo := newWatchDefaultOrg(t, "twoorgs")
		addWatchDefaultTeamMember(t, team, user2.ID)
		setWatchDefaults(t, UserWatchModeParticipate, map[int64]string{
			org3.ID: UserWatchModeAll,
			org.ID:  UserWatchModeIgnore,
		})

		require.NoError(t, ApplyDefaultWatch(ctx, user2, org3Repo))
		require.NoError(t, ApplyDefaultWatch(ctx, user2, repo))
		org3Watch := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: org3Repo.ID})
		orgWatch := unittest.AssertExistsAndLoadBean(t, &repo_model.Watch{UserID: user2.ID, RepoID: repo.ID})
		assert.Equal(t, repo_model.WatchModeNormal, org3Watch.Mode)
		assert.True(t, orgWatch.IsIgnoring())
	})
}

func TestResolveDefaultWatchMode(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	personalRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // owned by a user, not an org

	t.Run("unset reports not configured", func(t *testing.T) {
		resetUser2Watches(t)
		_, configured, err := resolveDefaultWatchMode(ctx, user2.ID, personalRepo.OwnerID)
		require.NoError(t, err)
		assert.False(t, configured)
	})

	t.Run("personal mode resolves on a user-owned repo", func(t *testing.T) {
		setWatchDefaults(t, UserWatchModeAll, nil)
		mode, configured, err := resolveDefaultWatchMode(ctx, user2.ID, personalRepo.OwnerID)
		require.NoError(t, err)
		assert.True(t, configured)
		assert.Equal(t, repo_model.WatchModeNormal, mode)
	})
}

// guard against accidental constant drift in the stored strings
func TestUserWatchModeConstants(t *testing.T) {
	assert.Equal(t, "all", UserWatchModeAll)
	assert.Equal(t, "participate", UserWatchModeParticipate)
	assert.Equal(t, "ignore", UserWatchModeIgnore)
	assert.True(t, IsValidUserWatchMode(""))
	assert.True(t, IsValidUserWatchMode(UserWatchModeAll))
	assert.False(t, IsValidUserWatchMode("nope"))
	assert.Equal(t, "watch.default_mode_org_7", fmt.Sprintf("%s%d", user_model.SettingsKeyDefaultWatchModeOrgPrefix, 7))
}
