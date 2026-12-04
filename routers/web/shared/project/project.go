// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package project

import (
	"net/http"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	project_model "gitea.dev/models/project"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/jsonlimit"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/web"
	"gitea.dev/routers/web/shared/issue"
	"gitea.dev/services/context"
	"gitea.dev/services/forms"
	project_service "gitea.dev/services/projects"
)

// findProject loads the "id" path param, scoped to whichever owner the route assigned:
// anyone else's ID reads as not found. Write permission is enforced by the route.
func findProject(ctx *context.Context) *project_model.Project {
	var project *project_model.Project
	var err error
	if ctx.Repo != nil && ctx.Repo.Repository != nil {
		project, err = project_model.GetProjectForRepoByID(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("id"))
	} else {
		project, err = project_model.GetProjectByIDAndOwner(ctx, ctx.PathParamInt64("id"), ctx.ContextUser.ID)
	}
	if err != nil {
		ctx.ServerErrorAuto(err)
		return nil
	}
	return project
}

func findColumn(ctx *context.Context) (*project_model.Project, *project_model.Column) {
	project := findProject(ctx)
	if ctx.Written() {
		return nil, nil
	}
	column, err := project_model.GetColumnByIDAndProjectID(ctx, ctx.PathParamInt64("columnID"), project.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return nil, nil
	}
	return project, column
}

func MoveColumns(ctx *context.Context) {
	project := findProject(ctx)
	if ctx.Written() {
		return
	}

	type movedColumnsForm struct {
		Columns []struct {
			ColumnID int64 `json:"columnID"`
			Sorting  int64 `json:"sorting"`
		} `json:"columns"`
	}

	form := &movedColumnsForm{}
	if err := jsonlimit.DecodeFromRequest(ctx.Resp, ctx.Req, 10*1024*1024, &form); err != nil {
		ctx.JSONError("invalid request body")
		return
	}

	sortedColumnIDs := make(map[int64]int64)
	for _, column := range form.Columns {
		sortedColumnIDs[column.Sorting] = column.ColumnID
	}

	if err := project_model.MoveColumnsOnProject(ctx, project, sortedColumnIDs); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}

	ctx.JSONOK()
}

func AddColumnToProjectPost(ctx *context.Context) {
	form := web.GetForm[*forms.EditProjectColumnForm](ctx)
	project := findProject(ctx)
	if ctx.Written() {
		return
	}

	column := &project_model.Column{
		ProjectID: project.ID,
		Title:     form.Title,
		Color:     form.Color,
		CreatorID: ctx.Doer.ID,
	}
	if form.SortMode != nil {
		column.SortMode = project_model.ColumnSortMode(*form.SortMode)
	}
	if form.AutoSortField != nil {
		column.AutoSortField = project_model.ColumnAutoSortField(*form.AutoSortField)
	}
	if form.AutoSortDirection != nil {
		column.AutoSortDirection = project_model.ColumnSortDirection(*form.AutoSortDirection)
	}
	if err := project_model.NewColumn(ctx, column); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}

	ctx.JSONOK()
}

func EditProjectColumn(ctx *context.Context) {
	form := web.GetForm[*forms.EditProjectColumnForm](ctx)
	_, column := findColumn(ctx)
	if ctx.Written() {
		return
	}

	if form.Title != "" {
		column.Title = form.Title
	}
	column.Color = form.Color
	if form.Sorting != 0 {
		column.Sorting = form.Sorting
	}
	if form.SortMode != nil {
		column.SortMode = project_model.ColumnSortMode(*form.SortMode)
	}
	if form.AutoSortField != nil {
		column.AutoSortField = project_model.ColumnAutoSortField(*form.AutoSortField)
	}
	if form.AutoSortDirection != nil {
		column.AutoSortDirection = project_model.ColumnSortDirection(*form.AutoSortDirection)
	}

	if err := project_model.UpdateColumn(ctx, column); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}

	ctx.JSONOK()
}

func DeleteProjectColumn(ctx *context.Context) {
	_, column := findColumn(ctx)
	if ctx.Written() {
		return
	}

	if err := project_model.DeleteColumnByID(ctx, column.ID); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}

	ctx.JSONOK()
}

func SetDefaultProjectColumn(ctx *context.Context) {
	project, column := findColumn(ctx)
	if ctx.Written() {
		return
	}

	if err := project_model.SetDefaultColumn(ctx, project.ID, column.ID); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}

	ctx.JSONOK()
}

func MoveIssues(ctx *context.Context) {
	project, column := findColumn(ctx)
	if ctx.Written() {
		return
	}

	form := &struct {
		IssueID     int64 `json:"issueID"`
		PrevIssueID int64 `json:"prevIssueID"`
	}{}
	if err := jsonlimit.DecodeFromRequest(ctx.Resp, ctx.Req, 10*1024*1024, form); err != nil {
		ctx.JSONError("invalid request body")
		return
	}

	issue, err := issues_model.GetIssueByID(ctx, form.IssueID)
	if err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	if err = issue.LoadRepo(ctx); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	if !project.CanBeAccessedByOwnerRepo(issue.Repo.OwnerID, issue.Repo) {
		ctx.JSONError("Some issue's repoID is not equal to project's repoID")
		return
	}
	if err = project_service.MoveIssueAfter(ctx, ctx.Doer, column, issue, form.PrevIssueID); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}

	ctx.JSONOK()
}

// ColumnIssues returns one rendered page of an automatic column's cards. The order and
// filters are identical to the board render, so appending pages never duplicates or skips cards.
func ColumnIssues(ctx *context.Context) {
	project, column := findColumn(ctx)
	if ctx.Written() {
		return
	}
	if !column.IsAutomatic() {
		ctx.NotFound()
		return
	}

	opts, ok := buildColumnIssuesOptions(ctx, project)
	if !ok {
		return
	}
	page := max(ctx.FormInt("page"), 1)
	pageSize := setting.UI.IssuePagingNum
	issueList, err := project_service.LoadIssuesFromColumn(ctx, project, column, opts, &db.ListOptions{Page: page, PageSize: pageSize})
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if err = issueList.LoadComments(ctx); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}

	issuesAttachmentMap := map[int64][]*repo_model.Attachment{}
	if project.CardType != project_model.CardTypeTextOnly {
		for _, boardIssue := range issueList {
			attachments, err := repo_model.GetAttachmentsByIssueIDImagesLatest(ctx, boardIssue.ID)
			if err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
			issuesAttachmentMap[boardIssue.ID] = attachments
		}
	}

	total, err := project_service.CountIssuesInColumn(ctx, project, column, opts)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	hasMore := int64(page*pageSize) < total

	html, err := ctx.RenderToHTML("projects/column-issues", map[string]any{
		"Project":             project,
		"Issues":              issueList,
		"issuesAttachmentMap": issuesAttachmentMap,
		"LinkedPRs":           map[int64][]*issues_model.Issue{},
		"IsRepoAdmin":         ctx.Repo != nil && ctx.Repo.Permission.IsAdmin(),
		"Repository":          ctx.Repo.Repository,
	})
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"html": html, "has_more": hasMore})
}

// buildColumnIssuesOptions rebuilds the board's label, assignee and milestone filters from
// the query string so "load more" and the initial page render see the same issue set.
func buildColumnIssuesOptions(ctx *context.Context, project *project_model.Project) (*issues_model.IssuesOptions, bool) {
	var repoID int64
	var owner *user_model.User
	if ctx.Repo != nil && ctx.Repo.Repository != nil {
		repoID = ctx.Repo.Repository.ID
		owner = ctx.Repo.Owner
	} else {
		if err := project.LoadOwner(ctx); err != nil {
			ctx.ServerErrorAuto(err)
			return nil, false
		}
		owner = project.Owner
	}

	preparedLabelFilter := issue.PrepareFilterIssueLabels(ctx, repoID, owner)
	if ctx.Written() {
		return nil, false
	}

	assigneeID := ctx.FormString("assignee")
	milestoneID := ctx.FormInt64("milestone")
	var milestoneIDs []int64
	if milestoneID > 0 {
		milestoneIDs = []int64{milestoneID}
	} else if milestoneID == db.NoConditionID {
		milestoneIDs = []int64{db.NoConditionID}
	}

	opts := &issues_model.IssuesOptions{
		LabelIDs:     preparedLabelFilter.SelectedLabelIDs,
		AssigneeID:   assigneeID,
		MilestoneIDs: milestoneIDs,
		Owner:        project.Owner,
	}
	if repoID > 0 {
		opts.RepoIDs = []int64{repoID}
	}
	if ctx.Doer != nil {
		opts.Doer = ctx.Doer
	} else {
		opts.AllPublic = true
	}
	return opts, true
}
