// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"

	auth_model "gitea.dev/models/auth"
	issues_model "gitea.dev/models/issues"
	project_model "gitea.dev/models/project"
	"gitea.dev/models/unittest"
	api "gitea.dev/modules/structs"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wipToken(t *testing.T, user string) string {
	t.Helper()
	return getUserToken(t, user,
		auth_model.AccessTokenScopeWriteIssue,
		auth_model.AccessTokenScopeWriteRepository,
		auth_model.AccessTokenScopeWriteOrganization,
		auth_model.AccessTokenScopeWriteUser)
}

// TestProjectColumnWIPLimitConcurrentDrag reproduces the team convention: a column with
// a WIP limit of 2 is raced by two users dragging different cards at the same time.
// Exactly one takes the last slot and gets 200; the other gets 409. Moving a card out
// releases the slot, after which the loser can move in; the rendered board keeps the
// per-column order and counts.
func TestProjectColumnWIPLimitConcurrentDrag(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	token2 := wipToken(t, "user2")
	sess2 := loginUser(t, "user2") // repo1 owner
	sess1 := loginUser(t, "user1") // site admin, the second writer

	const owner, repo = "user2", "repo1"
	apiBase := fmt.Sprintf("/api/v1/repos/%s/%s/projects", owner, repo)
	webBase := fmt.Sprintf("/%s/%s/projects", owner, repo)

	proj := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", apiBase,
		&api.CreateProjectOption{Title: "WIP race board"}).AddTokenAuth(token2), http.StatusCreated), &api.Project{})
	projectURL := fmt.Sprintf("%s/%d", apiBase, proj.ID)

	createColumn := func(title string, limit int) *api.ProjectColumn {
		opt := &api.CreateProjectColumnOption{Title: title}
		if limit > 0 {
			opt.WIPLimit = limit
		}
		req := NewRequestWithJSON(t, "POST", projectURL+"/columns", opt).AddTokenAuth(token2)
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.ProjectColumn{})
	}
	backlog := createColumn("WIP Backlog", 0)
	doing := createColumn("In Progress", 2)
	done := createColumn("Done", 0)
	assert.Equal(t, 2, doing.WIPLimit, "the limit must round-trip through the API")
	assert.Equal(t, 0, backlog.WIPLimit, "columns without a limit report 0")

	createIssue := func(title string) *api.Issue {
		req := NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/%s/issues", owner, repo),
			&api.CreateIssueOption{Title: title}).AddTokenAuth(token2)
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.Issue{})
	}
	issueA := createIssue("WIP race card A")
	issueB := createIssue("WIP race card B")
	issueC := createIssue("WIP race card C")
	issueD := createIssue("WIP race card D")
	issueE := createIssue("WIP race card E")

	addToColumn := func(col *api.ProjectColumn, issue *api.Issue) {
		req := NewRequest(t, "POST", fmt.Sprintf("%s/columns/%d/issues/%d", projectURL, col.ID, issue.ID)).AddTokenAuth(token2)
		MakeRequest(t, req, http.StatusCreated)
	}
	addToColumn(doing, issueA)
	addToColumn(backlog, issueB)
	addToColumn(backlog, issueC)
	addToColumn(backlog, issueD)
	addToColumn(backlog, issueE)

	columnIssueIDs := func(col *api.ProjectColumn) []int64 {
		req := NewRequestf(t, "GET", "%s/columns/%d/issues", projectURL, col.ID).AddTokenAuth(token2)
		resp := MakeRequest(t, req, http.StatusOK)
		issues := *DecodeJSON(t, resp, &[]api.Issue{})
		ids := make([]int64, 0, len(issues))
		for _, issue := range issues {
			ids = append(ids, issue.ID)
		}
		return ids
	}
	assert.Equal(t, []int64{issueA.ID}, columnIssueIDs(doing))
	assert.ElementsMatch(t, []int64{issueB.ID, issueC.ID, issueD.ID, issueE.ID}, columnIssueIDs(backlog))

	// two users fire their drags at the same instant against the last free slot
	reqB := NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/%d/%d/move", webBase, proj.ID, doing.ID),
		map[string]any{"issueID": issueB.ID, "prevIssueID": 0})
	reqC := NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/%d/%d/move", webBase, proj.ID, doing.ID),
		map[string]any{"issueID": issueC.ID, "prevIssueID": 0})

	type raceResult struct {
		code int
		body string
	}
	start := make(chan struct{})
	var ready sync.WaitGroup
	ready.Add(2)
	var wg sync.WaitGroup
	results := make([]raceResult, 2)
	race := func(idx int, sess *TestSession, req *RequestWrapper) {
		wg.Go(func() {
			ready.Done()
			<-start
			rec := sess.MakeRequest(t, req, NoExpectedStatus)
			results[idx] = raceResult{code: rec.Code, body: rec.Body.String()}
		})
	}
	race(0, sess2, reqB)
	race(1, sess1, reqC)
	ready.Wait()
	close(start)
	wg.Wait()

	var okCount, conflictCount int
	for _, result := range results {
		switch result.code {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
			assert.Contains(t, result.body, "WIP limit", "conflict response must explain the WIP limit: %s", result.body)
		default:
			t.Fatalf("unexpected concurrent drag status %d: %s", result.code, result.body)
		}
	}
	assert.Equal(t, 1, okCount, "exactly one concurrent drag may occupy the last slot")
	assert.Equal(t, 1, conflictCount, "the other drag must receive a conflict")

	doingIDs := columnIssueIDs(doing)
	require.Len(t, doingIDs, 2, "the limited column must hold exactly two cards")
	var winner, loser *api.Issue
	switch {
	case slices.Contains(doingIDs, issueB.ID):
		winner, loser = issueB, issueC
	case slices.Contains(doingIDs, issueC.ID):
		winner, loser = issueC, issueB
	default:
		t.Fatalf("race winner %d or %d not found in Doing %v", issueB.ID, issueC.ID, doingIDs)
	}
	assert.Contains(t, doingIDs, issueA.ID)
	// the winning drag used prevIssueID=0, so it is ordered before the card it displaced
	assert.Equal(t, []int64{winner.ID, issueA.ID}, doingIDs, "winner takes the requested top position")

	backlogIDs := columnIssueIDs(backlog)
	assert.Contains(t, backlogIDs, loser.ID, "the losing card stays in the source column")
	assert.NotContains(t, backlogIDs, winner.ID)
	assert.Contains(t, backlogIDs, issueD.ID)
	assert.Contains(t, backlogIDs, issueE.ID)

	// move the winner out to Done: its slot is released
	moveIssue := func(issue *api.Issue, col *api.ProjectColumn, expected int) {
		req := NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/issues/%d/move", projectURL, issue.ID),
			&api.MoveProjectIssueOption{ColumnID: col.ID}).AddTokenAuth(token2)
		MakeRequest(t, req, expected)
	}
	moveIssue(winner, done, http.StatusNoContent)
	assert.Equal(t, []int64{issueA.ID}, columnIssueIDs(doing))
	assert.Equal(t, []int64{winner.ID}, columnIssueIDs(done))

	// the loser can now move into the freed slot and is appended after A
	moveIssue(loser, doing, http.StatusNoContent)
	assert.Equal(t, []int64{issueA.ID, loser.ID}, columnIssueIDs(doing))

	// closing A releases its slot even though the card stays on the board
	closeReq := NewRequestWithJSON(t, "PATCH",
		fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d", owner, repo, issueA.Index),
		map[string]string{"state": "closed"}).AddTokenAuth(token2)
	MakeRequest(t, closeReq, http.StatusCreated) // Gitea's EditIssue answers 201

	// D moves in while A is closed: active cards are loser and D, exactly the limit
	moveIssue(issueD, doing, http.StatusNoContent)
	assert.Equal(t, []int64{issueA.ID, loser.ID, issueD.ID}, columnIssueIDs(doing),
		"closed A remains rendered but does not consume a WIP slot")

	// the active slots are full again, so E is rejected with a conflict and stays in Backlog
	conflictReq := NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/issues/%d/move", projectURL, issueE.ID),
		&api.MoveProjectIssueOption{ColumnID: doing.ID}).AddTokenAuth(token2)
	conflictResp := MakeRequest(t, conflictReq, http.StatusConflict)
	assert.Contains(t, conflictResp.Body.String(), "WIP limit")
	assert.Contains(t, columnIssueIDs(backlog), issueE.ID)

	// the rendered board shows the same counts and per-column order as the API and database
	boardResp := sess2.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d", webBase, proj.ID)), http.StatusOK)
	doc := NewHTMLParser(t, boardResp.Body)
	renderedCards := func(colID int64) []int64 {
		ids := make([]int64, 0)
		doc.Find(fmt.Sprintf(`.project-column[data-id="%d"] .cards .issue-card`, colID)).Each(func(_ int, s *goquery.Selection) {
			id, err := strconv.ParseInt(s.AttrOr("data-issue", "0"), 10, 64)
			require.NoError(t, err)
			ids = append(ids, id)
		})
		return ids
	}
	assert.Equal(t, []int64{issueA.ID, loser.ID, issueD.ID}, renderedCards(doing.ID), "Doing column order on the board")
	assert.Equal(t, []int64{issueE.ID}, renderedCards(backlog.ID), "Backlog column order on the board")
	assert.Equal(t, []int64{winner.ID}, renderedCards(done.ID), "Done column order on the board")

	badge := doc.Find(fmt.Sprintf(`.project-column[data-id="%d"] .project-column-issue-count`, doing.ID))
	assert.Contains(t, badge.Text(), "(2/2)", "the header shows active/limit")
	assert.True(t, badge.HasClass("project-column-wip-full"), "the full column gets the over-limit styling")

	// the limit is persisted on the column row
	unittest.AssertExistsAndLoadBean(t, &project_model.Column{ID: doing.ID, WIPLimit: 2})
}

// TestProjectColumnWIPLimitCreationAndBatch covers the other two enforcement entry points:
// creating an issue straight into a limited default column, and a batch project assignment
// that must be atomic under one transaction. It also exercises the web column settings form.
func TestProjectColumnWIPLimitCreationAndBatch(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	token2 := wipToken(t, "user2")
	sess2 := loginUser(t, "user2")
	apiBase := "/api/v1/repos/user2/repo1/projects"
	webBase := "/user2/repo1/projects"

	createProject := func(title string) *api.Project {
		req := NewRequestWithJSON(t, "POST", apiBase, &api.CreateProjectOption{Title: title}).AddTokenAuth(token2)
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.Project{})
	}
	createColumn := func(projectID int64, title string, limit int) *api.ProjectColumn {
		opt := &api.CreateProjectColumnOption{Title: title, WIPLimit: limit}
		req := NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/%d/columns", apiBase, projectID), opt).AddTokenAuth(token2)
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.ProjectColumn{})
	}
	createIssue := func(title string) *api.Issue {
		req := NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/issues", &api.CreateIssueOption{Title: title}).AddTokenAuth(token2)
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.Issue{})
	}

	// Project P1: its default column has a limit of 1 and one card already occupies it.
	p1 := createProject("WIP creation board")
	p1Col := createColumn(p1.ID, "Doing", 1)
	defaultReq := NewRequest(t, "POST", fmt.Sprintf("%s/%d/columns/%d/default", apiBase, p1.ID, p1Col.ID)).AddTokenAuth(token2)
	MakeRequest(t, defaultReq, http.StatusNoContent)
	seed := createIssue("WIP creation seed")
	addSeed := NewRequest(t, "POST", fmt.Sprintf("%s/%d/columns/%d/issues/%d", apiBase, p1.ID, p1Col.ID, seed.ID)).AddTokenAuth(token2)
	MakeRequest(t, addSeed, http.StatusCreated)

	// creating another issue with the project selected lands in the default column and must be refused
	createReq := NewRequestWithValues(t, "POST", "/user2/repo1/issues/new", map[string]string{
		"title":       "WIP creation must be blocked",
		"project_ids": strconv.FormatInt(p1.ID, 10),
		"content":     "",
	})
	createResp := sess2.MakeRequest(t, createReq, http.StatusConflict)
	assert.Contains(t, createResp.Body.String(), "WIP limit")
	unittest.AssertNotExistsBean(t, &issues_model.Issue{RepoID: 1, Title: "WIP creation must be blocked"})
	unittest.AssertExistsAndLoadBean(t, &project_model.ProjectIssue{ProjectID: p1.ID, IssueID: seed.ID})

	// Project P2: a limit-2 default column receives a batch of three issues at once.
	p2 := createProject("WIP batch board")
	p2Col := createColumn(p2.ID, "Batch", 2)
	setDefault := NewRequest(t, "POST", fmt.Sprintf("%s/%d/columns/%d/default", apiBase, p2.ID, p2Col.ID)).AddTokenAuth(token2)
	MakeRequest(t, setDefault, http.StatusNoContent)
	batchIssues := []*api.Issue{createIssue("WIP batch I"), createIssue("WIP batch J"), createIssue("WIP batch K")}
	issueIDs := make([]string, 0, len(batchIssues))
	for _, issue := range batchIssues {
		issueIDs = append(issueIDs, strconv.FormatInt(issue.ID, 10))
	}
	newBatchReq := func() *RequestWrapper {
		return NewRequestWithValues(t, "POST", "/user2/repo1/issues/projects", map[string]string{
			"issue_ids": joinComma(issueIDs),
			"id":        strconv.FormatInt(p2.ID, 10),
		})
	}

	batchResp := sess2.MakeRequest(t, newBatchReq(), http.StatusConflict)
	assert.Contains(t, batchResp.Body.String(), "WIP limit")
	// the whole batch rolled back: none of the three issues is attached to P2
	unittest.AssertNotExistsBean(t, &project_model.ProjectIssue{ProjectID: p2.ID})

	// raising the limit lets the same batch through atomically
	patchReq := NewRequestWithJSON(t, "PATCH", fmt.Sprintf("%s/%d/columns/%d", apiBase, p2.ID, p2Col.ID),
		&api.EditProjectColumnOption{Title: new("Batch"), WIPLimit: new(5)}).AddTokenAuth(token2)
	patched := DecodeJSON(t, MakeRequest(t, patchReq, http.StatusOK), &api.ProjectColumn{})
	assert.Equal(t, 5, patched.WIPLimit)
	sess2.MakeRequest(t, newBatchReq(), http.StatusOK)
	for _, issue := range batchIssues {
		unittest.AssertExistsAndLoadBean(t, &project_model.ProjectIssue{
			ProjectID:       p2.ID,
			IssueID:         issue.ID,
			ProjectColumnID: p2Col.ID,
		})
	}

	// the web column settings form can set and clear the limit
	editFormReq := NewRequestWithValues(t, http.MethodPut, fmt.Sprintf("%s/%d/%d", webBase, p2.ID, p2Col.ID), map[string]string{
		"title":     "Batch",
		"color":     "",
		"wip_limit": "3",
	})
	sess2.MakeRequest(t, editFormReq, http.StatusOK)
	unittest.AssertExistsAndLoadBean(t, &project_model.Column{ID: p2Col.ID, WIPLimit: 3})

	newColReq := NewRequestWithValues(t, "POST", fmt.Sprintf("%s/%d/columns/new", webBase, p2.ID), map[string]string{
		"title":     "Web limited column",
		"color":     "#123456",
		"wip_limit": "1",
	})
	sess2.MakeRequest(t, newColReq, http.StatusOK)
	webCol := unittest.AssertExistsAndLoadBean(t, &project_model.Column{ProjectID: p2.ID, Title: "Web limited column"})
	assert.Equal(t, 1, webCol.WIPLimit)
	assert.Equal(t, "#123456", webCol.Color)

	// out-of-range limits are rejected by the API validation
	for _, bad := range []int{-1, 10001} {
		req := NewRequestWithJSON(t, "PATCH", fmt.Sprintf("%s/%d/columns/%d", apiBase, p2.ID, p2Col.ID),
			map[string]int{"wip_limit": bad}).AddTokenAuth(token2)
		MakeRequest(t, req, http.StatusUnprocessableEntity)
	}
}

func joinComma(values []string) string {
	result := ""
	for i, value := range values {
		if i > 0 {
			result += ","
		}
		result += value
	}
	return result
}
