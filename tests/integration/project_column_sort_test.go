// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	project_model "gitea.dev/models/project"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/timeutil"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func columnCardOrder(t *testing.T, doc *HTMLDoc, columnID int64) []int64 {
	t.Helper()
	ids := make([]int64, 0)
	doc.Find(fmt.Sprintf("#board_%d .issue-card", columnID)).Each(func(_ int, s *goquery.Selection) {
		var id int64
		_, err := fmt.Sscanf(s.AttrOr("data-issue", ""), "%d", &id)
		require.NoError(t, err)
		ids = append(ids, id)
	})
	return ids
}

func TestProjectColumnAutomaticSorting(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	// project 1 on user2/repo1, column 3 is "Done"; move issues 1 and 3 next to issue 5
	column := unittest.AssertExistsAndLoadBean(t, &project_model.Column{ID: 3})
	originalColumns := map[int64]struct {
		BoardID int64
		Sorting int64
	}{}
	for _, id := range []int64{1, 3} {
		projectIssue := unittest.AssertExistsAndLoadBean(t, &project_model.ProjectIssue{IssueID: id, ProjectID: 1})
		originalColumns[id] = struct {
			BoardID int64
			Sorting int64
		}{projectIssue.ProjectColumnID, projectIssue.Sorting}
	}
	t.Cleanup(func() {
		ctx := context.Background()
		column.SortMode = project_model.ColumnSortModeManual
		column.AutoSortField = project_model.ColumnAutoSortFieldCreated
		column.AutoSortDirection = project_model.ColumnSortDirectionDesc
		assert.NoError(t, project_model.UpdateColumn(ctx, column))
		for id, original := range originalColumns {
			_, err := db.Exec(ctx,
				"UPDATE `project_issue` SET project_board_id=?, sorting=? WHERE issue_id=? AND project_id=1",
				original.BoardID, original.Sorting, id)
			assert.NoError(t, err)
		}
	})
	issueIDs := []int64{1, 3, 5}
	for i, id := range issueIDs {
		_, err := db.Exec(t.Context(),
			"UPDATE `project_issue` SET project_board_id=?, sorting=? WHERE issue_id=? AND project_id=1",
			column.ID, i, id)
		require.NoError(t, err)
	}
	equalTimestamp := timeutil.TimeStamp(1700000000)
	for _, id := range issueIDs {
		_, err := db.GetEngine(t.Context()).ID(id).NoAutoTime().Cols("created_unix").
			Update(&issues_model.Issue{CreatedUnix: equalTimestamp})
		require.NoError(t, err)
	}

	sess := loginUser(t, "user2")

	// switch the column to automatic ordering by creation time, newest first
	req := NewRequestWithValues(t, "PUT", "/user2/repo1/projects/1/3", map[string]string{
		"title":               "Done",
		"sort_mode":           "1",
		"auto_sort_field":     "0",
		"auto_sort_direction": "0",
	})
	sess.MakeRequest(t, req, http.StatusOK)

	reloaded := unittest.AssertExistsAndLoadBean(t, &project_model.Column{ID: 3})
	assert.True(t, reloaded.IsAutomatic())
	assert.Equal(t, project_model.ColumnAutoSortFieldCreated, reloaded.AutoSortField)

	// equal timestamps resolve through the stable descending ID tiebreaker
	resp := sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/projects/1"), http.StatusOK)
	doc := NewHTMLParser(t, resp.Body)
	assert.Equal(t, []int64{5, 3, 1}, columnCardOrder(t, doc, 3))

	// the paged endpoint repeats the same order and reports whether more pages exist
	req = NewRequest(t, "GET", "/user2/repo1/projects/1/3/issues?page=1")
	resp = sess.MakeRequest(t, req, http.StatusOK)
	page1 := struct {
		HTML    string `json:"html"`
		HasMore bool   `json:"has_more"`
	}{}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&page1))
	assert.Contains(t, page1.HTML, "data-issue=\"5\"")
	assert.False(t, page1.HasMore) // only three cards and the default page size is 20

	// switch back to manual; the paged endpoint then no longer exists for this column
	manualReq := NewRequestWithValues(t, "PUT", "/user2/repo1/projects/1/3", map[string]string{
		"title":     "Done",
		"sort_mode": "0",
	})
	sess.MakeRequest(t, manualReq, http.StatusOK)
	sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/projects/1/3/issues?page=1"), http.StatusNotFound)

	// oldest-first flips the order while keeping the ID tiebreaker
	req = NewRequestWithValues(t, "PUT", "/user2/repo1/projects/1/3", map[string]string{
		"title":               "Done",
		"sort_mode":           "1",
		"auto_sort_field":     "0",
		"auto_sort_direction": "1",
	})
	sess.MakeRequest(t, req, http.StatusOK)
	resp = sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/projects/1"), http.StatusOK)
	doc = NewHTMLParser(t, resp.Body)
	assert.Equal(t, []int64{1, 3, 5}, columnCardOrder(t, doc, 3))

	// back to manual: stored sorting values were never rewritten by the mode switches
	req = NewRequestWithValues(t, "PUT", "/user2/repo1/projects/1/3", map[string]string{
		"title":     "Done",
		"sort_mode": "0",
	})
	sess.MakeRequest(t, req, http.StatusOK)
	rows, err := project_model.GetColumnIssueSortings(t.Context(), column, 0)
	require.NoError(t, err)
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.IssueID)
	}
	assert.ElementsMatch(t, issueIDs, ids)
}
