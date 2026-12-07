// Copyright 2022 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo_test

import (
	"testing"
	"time"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
)

func TestRepository_GetCollaborators(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	t.Run("Repository_GetCollaborators", func(t *testing.T) {
		for _, repoID := range []int64{1, 2, 3, 4} {
			repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repoID})
			collaborators, _, err := repo_model.GetCollaborators(t.Context(), &repo_model.FindCollaborationOptions{RepoID: repo.ID})
			assert.NoError(t, err)
			expectedLen, err := db.GetEngine(t.Context()).Count(&repo_model.Collaboration{RepoID: repoID})
			assert.NoError(t, err)
			assert.Len(t, collaborators, int(expectedLen))
			for _, collaborator := range collaborators {
				assert.Equal(t, collaborator.User.ID, collaborator.Collaboration.UserID)
				assert.Equal(t, repoID, collaborator.Collaboration.RepoID)
			}
		}

		// Test db.ListOptions
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 22})

		collaborators1, _, err := repo_model.GetCollaborators(t.Context(), &repo_model.FindCollaborationOptions{
			ListOptions: db.ListOptions{PageSize: 1, Page: 1},
			RepoID:      repo.ID,
		})
		assert.NoError(t, err)
		assert.Len(t, collaborators1, 1)

		collaborators2, _, err := repo_model.GetCollaborators(t.Context(), &repo_model.FindCollaborationOptions{
			ListOptions: db.ListOptions{PageSize: 1, Page: 2},
			RepoID:      repo.ID,
		})
		assert.NoError(t, err)
		assert.Len(t, collaborators2, 1)

		assert.NotEqual(t, collaborators1[0].ID, collaborators2[0].ID)
	})

	t.Run("Repository_IsCollaborator", func(t *testing.T) {
		test := func(repoID, userID int64, expected bool) {
			repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repoID})
			actual, err := repo_model.IsCollaborator(t.Context(), repo.ID, userID)
			assert.NoError(t, err)
			assert.Equal(t, expected, actual)
		}
		test(3, 2, true)
		test(3, unittest.NonexistentID, false)
		test(4, 2, false)
		test(4, 4, true)
	})

	t.Run("Repository_IsOwnerMemberCollaborator", func(t *testing.T) {
		repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})

		// Organisation owner.
		actual, err := repo_model.HasAccessToRepoCodeUnit(t.Context(), repo1, 2)
		assert.NoError(t, err)
		assert.True(t, actual)

		// Team member.
		actual, err = repo_model.HasAccessToRepoCodeUnit(t.Context(), repo1, 4)
		assert.NoError(t, err)
		assert.True(t, actual)

		// Normal user.
		actual, err = repo_model.HasAccessToRepoCodeUnit(t.Context(), repo1, 1)
		assert.NoError(t, err)
		assert.False(t, actual)

		repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4})

		// Collaborator.
		actual, err = repo_model.HasAccessToRepoCodeUnit(t.Context(), repo2, 4)
		assert.NoError(t, err)
		assert.True(t, actual)

		repo3 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 15})

		// Repository owner.
		actual, err = repo_model.HasAccessToRepoCodeUnit(t.Context(), repo3, 2)
		assert.NoError(t, err)
		assert.True(t, actual)
	})

	t.Run("Repo_GetCollaboration", func(t *testing.T) {
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4})

		// Existing collaboration.
		collab, err := repo_model.GetCollaboration(t.Context(), repo.ID, 4)
		assert.NoError(t, err)
		assert.NotNil(t, collab)
		assert.EqualValues(t, 4, collab.UserID)
		assert.EqualValues(t, 4, collab.RepoID)

		// Non-existing collaboration.
		collab, err = repo_model.GetCollaboration(t.Context(), repo.ID, 1)
		assert.NoError(t, err)
		assert.Nil(t, collab)
	})
}

func TestCollaborationExpiry(t *testing.T) {
	now := timeutil.TimeStamp(1_800_000_000)
	unmockClock := timeutil.MockSet(time.Unix(int64(now), 0))
	defer unmockClock()
	for _, testCase := range []struct {
		name        string
		expiredUnix timeutil.TimeStamp
		want        bool
	}{
		{"never expires", 0, false},
		{"end time in the future", now + 3600, false},
		{"end time equals now", now, true},
		{"end time in the past", now - 1, true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			assert.Equal(t, testCase.want, repo_model.IsCollaborationExpired(testCase.expiredUnix, now))
			assert.Equal(t, testCase.want, (&repo_model.Collaboration{ExpiredUnix: testCase.expiredUnix}).IsExpired())
		})
	}

	assert.NoError(t, unittest.PrepareTestDatabase())

	// repo4 (owner user5) has a direct collaboration of user4 (fixture collaboration id 2).
	repo4 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4})
	collab := unittest.AssertExistsAndLoadBean(t, &repo_model.Collaboration{RepoID: 4, UserID: 4})
	originalExpiry := collab.ExpiredUnix
	t.Cleanup(func() {
		_, _ = db.GetEngine(t.Context()).ID(collab.ID).Cols("expired_unix").
			Update(&repo_model.Collaboration{ExpiredUnix: originalExpiry})
	})

	frozenNow := time.Unix(1_800_000_000, 0)
	unmock := timeutil.MockSet(frozenNow)
	defer unmock()

	setExpiry := func(expiry timeutil.TimeStamp) {
		_, err := db.GetEngine(t.Context()).ID(collab.ID).Cols("expired_unix").
			Update(&repo_model.Collaboration{ExpiredUnix: expiry})
		assert.NoError(t, err)
	}

	// A future end time keeps the direct code-unit grant effective.
	setExpiry(timeutil.TimeStamp(frozenNow.Unix() + 3600))
	hasAccess, err := repo_model.HasAccessToRepoCodeUnit(t.Context(), repo4, 4)
	assert.NoError(t, err)
	assert.True(t, hasAccess)

	// At and after the end time the direct grant no longer grants code access.
	setExpiry(timeutil.TimeStamp(frozenNow.Unix()))
	hasAccess, err = repo_model.HasAccessToRepoCodeUnit(t.Context(), repo4, 4)
	assert.NoError(t, err)
	assert.False(t, hasAccess)

	setExpiry(timeutil.TimeStamp(frozenNow.Unix() - 10))
	hasAccess, err = repo_model.HasAccessToRepoCodeUnit(t.Context(), repo4, 4)
	assert.NoError(t, err)
	assert.False(t, hasAccess)

	// Zero (old indefinite collaborators) stays effective.
	setExpiry(0)
	hasAccess, err = repo_model.HasAccessToRepoCodeUnit(t.Context(), repo4, 4)
	assert.NoError(t, err)
	assert.True(t, hasAccess)
}
