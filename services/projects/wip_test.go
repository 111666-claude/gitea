// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package project

import (
	"sync"
	"testing"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	project_model "gitea.dev/models/project"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newWIPTestProject(t *testing.T, limit int) (*project_model.Project, *project_model.Column, *project_model.Column, *user_model.User) {
	t.Helper()
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})

	proj := &project_model.Project{Title: "wip limit test", RepoID: repo1.ID, Type: project_model.TypeRepository}
	require.NoError(t, project_model.NewProject(t.Context(), proj))
	t.Cleanup(func() {
		_ = project_model.DeleteProjectByID(t.Context(), proj.ID)
	})

	doing := &project_model.Column{Title: "In Progress", ProjectID: proj.ID, WIPLimit: limit, CreatorID: user2.ID}
	require.NoError(t, project_model.NewColumn(t.Context(), doing))
	backlog := &project_model.Column{Title: "Backlog", ProjectID: proj.ID, CreatorID: user2.ID}
	require.NoError(t, project_model.NewColumn(t.Context(), backlog))
	return proj, doing, backlog, user2
}

func insertProjectCard(t *testing.T, projectID, columnID, issueID int64) {
	t.Helper()
	require.NoError(t, db.Insert(t.Context(), &project_model.ProjectIssue{
		IssueID:         issueID,
		ProjectID:       projectID,
		ProjectColumnID: columnID,
	}))
}

func TestProjectColumnWIPLimitRules(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	_, doing, backlog, user2 := newWIPTestProject(t, 2)

	// fixture issues 1, 2, 3 are open cards of the active repo1
	issue1 := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})
	issue2 := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 2})
	issue3 := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 3})
	issue11 := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 11})
	insertProjectCard(t, doing.ProjectID, doing.ID, issue1.ID)
	insertProjectCard(t, doing.ProjectID, backlog.ID, issue2.ID)
	insertProjectCard(t, doing.ProjectID, backlog.ID, issue3.ID)
	insertProjectCard(t, doing.ProjectID, backlog.ID, issue11.ID)

	// filling the second slot succeeds
	require.NoError(t, MoveIssueAfter(t.Context(), user2, doing, issue2, 0))
	unittest.AssertExistsAndLoadBean(t, &project_model.ProjectIssue{IssueID: issue2.ID, ProjectID: doing.ProjectID, ProjectColumnID: doing.ID})

	// the third card is rejected as a conflict and stays in its column
	err := MoveIssueAfter(t.Context(), user2, doing, issue3, 0)
	require.Error(t, err)
	assert.ErrorIs(t, err, project_model.ErrColumnWIPLimitExceeded)
	_, code := util.ErrorUnwrapForUser(err)
	assert.Equal(t, 409, code)
	unittest.AssertExistsAndLoadBean(t, &project_model.ProjectIssue{IssueID: issue3.ID, ProjectID: doing.ProjectID, ProjectColumnID: backlog.ID})

	// reordering a card already in the full column is still allowed
	require.NoError(t, MoveIssueAfter(t.Context(), user2, doing, issue2, issue1.ID))

	// closing a card releases its slot, so issue3 can move in
	_, err = db.Exec(t.Context(), "UPDATE issue SET is_closed = ? WHERE id = ?", true, issue1.ID)
	require.NoError(t, err)
	require.NoError(t, MoveIssueAfter(t.Context(), user2, doing, issue3, 0))
	unittest.AssertExistsAndLoadBean(t, &project_model.ProjectIssue{IssueID: issue3.ID, ProjectID: doing.ProjectID, ProjectColumnID: doing.ID})

	// archiving the repository excludes all its cards from the count; issue11 from the same
	// archived repo can therefore be placed even though three raw cards already sit in the column
	_, err = db.Exec(t.Context(), "UPDATE repository SET is_archived = ? WHERE id = ?", true, issue1.RepoID)
	require.NoError(t, err)
	require.NoError(t, MoveIssueAfter(t.Context(), user2, doing, issue11, 0))
}

func TestProjectColumnWithoutWIPLimitStaysUnlimited(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	_, doing, _, user2 := newWIPTestProject(t, 0)

	for _, issueID := range []int64{1, 2, 3, 5, 11} {
		insertProjectCard(t, doing.ProjectID, doing.ID, issueID)
	}
	// five cards, including the closed issue 5, are all accepted in an unlimited column
	for _, issueID := range []int64{2, 3, 5, 11} {
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issueID})
		assert.NoError(t, MoveIssueAfter(t.Context(), user2, doing, issue, 0))
	}
	count, err := project_model.CountColumnActiveIssues(t.Context(), doing)
	require.NoError(t, err)
	assert.EqualValues(t, 4, count) // issues 1, 2, 3, 11 are open; issue 5 is closed
}

func TestProjectColumnWIPLimitConcurrentMoves(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	_, doing, backlog, user2 := newWIPTestProject(t, 2)

	issue1 := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})
	issue2 := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 2})
	issue3 := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 3})
	insertProjectCard(t, doing.ProjectID, doing.ID, issue1.ID) // the one occupied slot
	insertProjectCard(t, doing.ProjectID, backlog.ID, issue2.ID)
	insertProjectCard(t, doing.ProjectID, backlog.ID, issue3.ID)

	start := make(chan struct{})
	var ready sync.WaitGroup
	ready.Add(2)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, issue := range []*issues_model.Issue{issue2, issue3} {
		wg.Add(1)
		go func(i int, issue *issues_model.Issue) {
			defer wg.Done()
			ready.Done()
			<-start
			errs[i] = MoveIssueAfter(t.Context(), user2, doing, issue, 0)
		}(i, issue)
	}
	ready.Wait()
	close(start)
	wg.Wait()

	var succeeded, rejected int
	for _, err := range errs {
		if err == nil {
			succeeded++
		} else {
			rejected++
			assert.ErrorIs(t, err, project_model.ErrColumnWIPLimitExceeded, "unexpected error: %v", err)
		}
	}
	assert.Equal(t, 1, succeeded, "only one concurrent drag may take the last slot")
	assert.Equal(t, 1, rejected)

	doingRows, err := project_model.GetColumnIssueIDs(t.Context(), doing)
	require.NoError(t, err)
	assert.Len(t, doingRows, 2)
	backlogRows, err := project_model.GetColumnIssueIDs(t.Context(), backlog)
	require.NoError(t, err)
	assert.Len(t, backlogRows, 1, "the losing contender must remain in the source column")
}
