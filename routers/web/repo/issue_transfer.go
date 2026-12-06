// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	issue_service "gitea.dev/services/issue"
)

// parseTransferRequest resolves the target repository and the selected issues,
// ensuring every issue belongs to the current source repository.
func parseTransferRequest(ctx *context.Context) (*repo_model.Repository, []*issues_model.Issue, []int, []int64, bool) {
	targetRepo, err := repo_model.GetRepositoryByID(ctx, ctx.FormInt64("target_repo_id"))
	if err != nil {
		if repo_model.IsErrRepoNotExist(err) {
			ctx.JSONError(ctx.Tr("repo.settings.transfer.target_not_exist"))
		} else {
			ctx.ServerErrorAuto(err)
		}
		return nil, nil, nil, nil, false
	}
	if targetRepo.ID == ctx.Repo.Repository.ID {
		ctx.JSONError(ctx.Tr("repo.issues.transfer.same_repo"))
		return nil, nil, nil, nil, false
	}

	issueIDs := ctx.FormStringInt64s("issue_ids")
	issues, err := issues_model.GetIssuesByIDs(ctx, issueIDs)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return nil, nil, nil, nil, false
	}
	if len(issues) != len(issueIDs) {
		ctx.NotFound()
		return nil, nil, nil, nil, false
	}
	for _, issue := range issues {
		if issue.RepoID != ctx.Repo.Repository.ID {
			ctx.NotFound()
			return nil, nil, nil, nil, false
		}
	}
	return targetRepo, issues, parseIntList(ctx, "content_versions"), parseInt64List(ctx, "updated_unix"), true
}

// parseIntList parses an optional comma-separated list of integers.
func parseIntList(ctx *context.Context, key string) []int {
	values := parseInt64List(ctx, key)
	if values == nil {
		return nil
	}
	versions := make([]int, len(values))
	for i, value := range values {
		versions[i] = int(value)
	}
	return versions
}

// parseInt64List parses an optional comma-separated list of 64-bit integers.
func parseInt64List(ctx *context.Context, key string) []int64 {
	raw := strings.TrimSpace(ctx.FormString(key))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	values := make([]int64, 0, len(parts))
	for _, part := range parts {
		value, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil {
			continue
		}
		values = append(values, value)
	}
	return values
}

// PreviewIssueTransfer dry-runs a batch issue transfer and returns the target
// indexes, label mapping and conflicts without changing anything.
func PreviewIssueTransfer(ctx *context.Context) {
	targetRepo, issues, _, _, ok := parseTransferRequest(ctx)
	if !ok {
		return
	}

	preview, err := issue_service.PreviewTransferIssues(ctx, ctx.Doer, ctx.Repo.Repository, targetRepo, issueIDsOf(issues))
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.JSON(http.StatusOK, preview)
}

// ConfirmIssueTransfer revalidates every issue and both repository permissions,
// then moves the whole batch atomically. A single failure moves nothing.
func ConfirmIssueTransfer(ctx *context.Context) {
	targetRepo, issues, versions, updatedUnix, ok := parseTransferRequest(ctx)
	if !ok {
		return
	}

	targetIndexes, err := issue_service.TransferIssues(ctx, &issue_service.TransferIssuesOptions{
		Doer:                ctx.Doer,
		TargetRepo:          targetRepo,
		Issues:              issues,
		ContentVersions:     versions,
		ExpectedUpdatedUnix: updatedUnix,
	})
	if err != nil {
		if issues_model.IsErrIssueNotExist(err) {
			ctx.NotFound()
			return
		}
		respondTransferError(ctx, err)
		return
	}

	results := make([]map[string]any, 0, len(issues))
	for i, issue := range issues {
		results = append(results, map[string]any{
			"issue_id":     issue.ID,
			"target_index": targetIndexes[i],
			"target_url":   fmt.Sprintf("%s/issues/%d", targetRepo.Link(), targetIndexes[i]),
		})
	}
	ctx.JSON(http.StatusOK, map[string]any{"transferred": results})
}

// TransferIssue moves a single issue to another repository, keeping the
// established single-issue flow without a preview step.
func TransferIssue(ctx *context.Context) {
	targetRepo, err := repo_model.GetRepositoryByID(ctx, ctx.FormInt64("target_repo_id"))
	if err != nil {
		if repo_model.IsErrRepoNotExist(err) {
			ctx.JSONError(ctx.Tr("repo.settings.transfer.target_not_exist"))
		} else {
			ctx.ServerErrorAuto(err)
		}
		return
	}

	issue, err := issues_model.GetIssueByIndex(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("index"))
	if err != nil {
		if issues_model.IsErrIssueNotExist(err) {
			ctx.HTTPError(http.StatusNotFound)
		} else {
			ctx.ServerErrorAuto(err)
		}
		return
	}

	targetIndexes, err := issue_service.TransferIssues(ctx, &issue_service.TransferIssuesOptions{
		Doer:       ctx.Doer,
		TargetRepo: targetRepo,
		Issues:     []*issues_model.Issue{issue},
	})
	if err != nil {
		respondTransferError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{
		"target_index": targetIndexes[0],
		"target_url":   fmt.Sprintf("%s/issues/%d", targetRepo.Link(), targetIndexes[0]),
	})
}

// respondTransferError maps expected transfer failures to localized messages.
func respondTransferError(ctx *context.Context, err error) {
	switch {
	case errors.Is(err, issues_model.ErrIssueAlreadyChanged):
		ctx.JSONError(ctx.Tr("repo.issues.transfer.version_conflict"))
	case errors.Is(err, util.ErrPermissionDenied):
		ctx.JSONError(ctx.Tr("repo.issues.transfer.permission_conflict"))
	default:
		ctx.JSONError(err.Error())
	}
}

func issueIDsOf(issues []*issues_model.Issue) []int64 {
	ids := make([]int64, len(issues))
	for i, issue := range issues {
		ids[i] = issue.ID
	}
	return ids
}
