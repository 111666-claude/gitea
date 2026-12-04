// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package project

import (
	"context"
	"testing"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	project_model "gitea.dev/models/project"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
)

// newSortTestProject creates a repository project with one automatic column for ordering tests.
func newSortTestProject(t *testing.T, field project_model.ColumnAutoSortField, direction project_model.ColumnSortDirection) (*project_model.Project, *project_model.Column) {
	t.Helper()
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	project := &project_model.Project{
		Title:        "column sort modes",
		RepoID:       repo1.ID,
		Type:         project_model.TypeRepository,
		TemplateType: project_model.TemplateTypeNone,
	}
	assert.NoError(t, project_model.NewProject(t.Context(), project))
	t.Cleanup(func() { assert.NoError(t, project_model.DeleteProjectByID(t.Context(), project.ID)) })

	column := &project_model.Column{
		Title:             "Auto",
		ProjectID:         project.ID,
		SortMode:          project_model.ColumnSortModeAutomatic,
		AutoSortField:     field,
		AutoSortDirection: direction,
	}
	assert.NoError(t, project_model.NewColumn(t.Context(), column))
	return project, column
}

func equalizeIssueTimestamp(t *testing.T, issueIDs []int64, column string, timestamp timeutil.TimeStamp) {
	t.Helper()
	for _, issueID := range issueIDs {
		// both fields carry the value so Cols can pick whichever column the test names
		issue := &issues_model.Issue{CreatedUnix: timestamp, ClosedUnix: timestamp}
		_, err := db.GetEngine(t.Context()).ID(issueID).NoAutoTime().Cols(column).Update(issue)
		assert.NoError(t, err)
	}
}

func issueIDs(list issues_model.IssueList) []int64 {
	ids := make([]int64, 0, len(list))
	for _, issue := range list {
		ids = append(ids, issue.ID)
	}
	return ids
}

func TestAutomaticColumnStableOrderForEqualTimestamps(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	project, column := newSortTestProject(t, project_model.ColumnAutoSortFieldCreated, project_model.ColumnSortDirectionDesc)
	equalIDs := []int64{1, 2, 3}
	equalizeIssueTimestamp(t, equalIDs, "created_unix", timeutil.TimeStamp(1700000000))
	for i, id := range equalIDs {
		assert.NoError(t, db.Insert(t.Context(), &project_model.ProjectIssue{
			IssueID: id, ProjectID: project.ID, ProjectColumnID: column.ID, Sorting: int64(i),
		}))
	}

	// equal timestamps fall back to the stable ID tiebreaker: descending for newest-first
	list, err := LoadIssuesFromColumn(t.Context(), project, column,
		&issues_model.IssuesOptions{RepoIDs: []int64{project.RepoID}, Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})},
		&db.ListOptions{Page: 1, PageSize: 2})
	assert.NoError(t, err)
	assert.Equal(t, []int64{3, 2}, issueIDs(list))

	list, err = LoadIssuesFromColumn(t.Context(), project, column,
		&issues_model.IssuesOptions{RepoIDs: []int64{project.RepoID}, Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})},
		&db.ListOptions{Page: 2, PageSize: 2})
	assert.NoError(t, err)
	assert.Equal(t, []int64{1}, issueIDs(list))

	// the whole-board load uses the same order, so page boundaries match the rendered board
	board, err := LoadIssuesFromProject(t.Context(), project, &issues_model.IssuesOptions{
		RepoIDs:   []int64{project.RepoID},
		Doer:      unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}),
		Paginator: &db.ListOptions{Page: 1, PageSize: 2},
	})
	assert.NoError(t, err)
	assert.Equal(t, []int64{3, 2}, issueIDs(board[column.ID]))

	// oldest-first keeps the same tiebreaker direction, still stable on ID
	column.AutoSortDirection = project_model.ColumnSortDirectionAsc
	assert.NoError(t, project_model.UpdateColumn(t.Context(), column))
	list, err = LoadIssuesFromColumn(t.Context(), project, column,
		&issues_model.IssuesOptions{RepoIDs: []int64{project.RepoID}, Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})}, nil)
	assert.NoError(t, err)
	assert.Equal(t, []int64{1, 2, 3}, issueIDs(list))
}

func TestSwitchingSortModeKeepsManualSortingValues(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	project, column := newSortTestProject(t, project_model.ColumnAutoSortFieldCreated, project_model.ColumnSortDirectionDesc)
	equalIDs := []int64{1, 2, 3}
	for i, id := range equalIDs {
		assert.NoError(t, db.Insert(t.Context(), &project_model.ProjectIssue{
			IssueID: id, ProjectID: project.ID, ProjectColumnID: column.ID, Sorting: int64(100 + i),
		}))
	}

	// switching to manual must not rewrite any project_issue.sorting value
	column.SortMode = project_model.ColumnSortModeManual
	assert.NoError(t, project_model.UpdateColumn(t.Context(), column))
	rows, err := project_model.GetColumnIssueSortings(t.Context(), column, 0)
	assert.NoError(t, err)
	assert.Equal(t, []int64{1, 2, 3}, func() []int64 {
		ids := make([]int64, 0, len(rows))
		for _, row := range rows {
			assert.EqualValues(t, 100+len(ids), row.Sorting)
			ids = append(ids, row.IssueID)
		}
		return ids
	}())

	// switching back to automatic changes the rendered order, not the stored sorting
	equalizeIssueTimestamp(t, equalIDs, "created_unix", timeutil.TimeStamp(1700000000))
	column.SortMode = project_model.ColumnSortModeAutomatic
	assert.NoError(t, project_model.UpdateColumn(t.Context(), column))
	list, err := LoadIssuesFromColumn(t.Context(), project, column,
		&issues_model.IssuesOptions{RepoIDs: []int64{project.RepoID}, Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})}, nil)
	assert.NoError(t, err)
	assert.Equal(t, []int64{3, 2, 1}, issueIDs(list))

	rows, err = project_model.GetColumnIssueSortings(t.Context(), column, 0)
	assert.NoError(t, err)
	for i, row := range rows {
		assert.EqualValues(t, 100+i, row.Sorting)
	}
}

func TestAutomaticColumnUsesClosedTimestamp(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	project, column := newSortTestProject(t, project_model.ColumnAutoSortFieldClosed, project_model.ColumnSortDirectionDesc)
	equalIDs := []int64{1, 2, 3}
	equalizeIssueTimestamp(t, equalIDs, "closed_unix", timeutil.TimeStamp(1700000000))
	for _, id := range equalIDs {
		assert.NoError(t, db.Insert(t.Context(), &project_model.ProjectIssue{
			IssueID: id, ProjectID: project.ID, ProjectColumnID: column.ID,
		}))
	}

	list, err := LoadIssuesFromColumn(t.Context(), project, column,
		&issues_model.IssuesOptions{RepoIDs: []int64{project.RepoID}, Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})}, nil)
	assert.NoError(t, err)
	assert.Equal(t, []int64{3, 2, 1}, issueIDs(list))

	total, err := CountIssuesInColumn(t.Context(), project, column,
		&issues_model.IssuesOptions{RepoIDs: []int64{project.RepoID}, Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})})
	assert.NoError(t, err)
	assert.EqualValues(t, 3, total)
}

func TestAutomaticDefaultColumnClaimsLegacyZeroBoardRows(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	project, _ := newSortTestProject(t, project_model.ColumnAutoSortFieldCreated, project_model.ColumnSortDirectionDesc)
	defaultColumn, err := project.MustDefaultColumn(t.Context())
	assert.NoError(t, err)
	defaultColumn.SortMode = project_model.ColumnSortModeAutomatic
	assert.NoError(t, project_model.UpdateColumn(t.Context(), defaultColumn))

	// a legacy row carrying board id 0 is rendered by the default column
	legacy := &project_model.ProjectIssue{IssueID: 1, ProjectID: project.ID, ProjectColumnID: 0}
	assert.NoError(t, db.Insert(t.Context(), legacy))
	t.Cleanup(func() {
		_, err := db.DeleteByID[project_model.ProjectIssue](context.Background(), legacy.ID)
		assert.NoError(t, err)
	})

	list, err := LoadIssuesFromColumn(t.Context(), project, defaultColumn,
		&issues_model.IssuesOptions{RepoIDs: []int64{project.RepoID}, Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})}, nil)
	assert.NoError(t, err)
	assert.Equal(t, []int64{1}, issueIDs(list))
}
