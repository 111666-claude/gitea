// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"gitea.dev/models/activities"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	project_model "gitea.dev/models/project"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	issue_indexer "gitea.dev/modules/indexer/issues"
	"gitea.dev/modules/util"
	notify_service "gitea.dev/services/notify"

	"xorm.io/builder"
)

// LabelTransfer describes how one issue label is handled by a transfer.
type LabelTransfer struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Color    string `json:"color"`
	TargetID int64  `json:"target_id"` // 0 when the target repo has no matching label
	Conflict bool   `json:"conflict"`
}

// TransferPreviewItem is the per-issue result of a transfer dry run.
type TransferPreviewItem struct {
	IssueID        int64            `json:"issue_id"`
	Index          int64            `json:"index"`
	Title          string           `json:"title"`
	ContentVersion int              `json:"content_version"`
	UpdatedUnix    int64            `json:"updated_unix"`
	TargetIndex    int64            `json:"target_index"`
	Labels         []*LabelTransfer `json:"labels"`
	// ErrorCode is empty when the issue can be transferred.
	ErrorCode    string                        `json:"error_code,omitempty"`
	Transferable bool                          `json:"transferable"`
	issue        *issues_model.Issue           `json:"-"`
	labelMap     map[int64]*issues_model.Label `json:"-"`
}

const (
	transferErrWrongRepo   = "wrong_source_repo"
	transferErrPullRequest = "pull_request"
	transferErrSourcePerm  = "source_permission"
	transferErrTargetPerm  = "target_permission"
	transferErrVersion     = "version_conflict"
)

// TransferPreview is the result of a batch transfer dry run.
type TransferPreview struct {
	Issues          []*TransferPreviewItem `json:"issues"`
	AllTransferable bool                   `json:"all_transferable"`
}

// TransferIssuesOptions are the validated options for a transfer.
type TransferIssuesOptions struct {
	Doer                *user_model.User
	TargetRepo          *repo_model.Repository
	Issues              []*issues_model.Issue
	ContentVersions     []int   // expected ContentVersion per issue, empty to skip the check
	ExpectedUpdatedUnix []int64 // expected UpdatedUnix per issue from the preview, empty to skip the check
}

// TransferIssues moves a batch of issues from one repository to another.
// It either moves every issue or none: the whole data movement runs in one
// transaction and the version/permission revalidation happens inside it.
func TransferIssues(ctx context.Context, opts *TransferIssuesOptions) (targetIndexes []int64, err error) {
	if len(opts.Issues) == 0 {
		return nil, util.NewInvalidArgumentErrorf("no issues to transfer")
	}
	sourceRepoID := opts.Issues[0].RepoID
	for _, issue := range opts.Issues {
		if issue.RepoID != sourceRepoID {
			return nil, util.NewInvalidArgumentErrorf("all issues must belong to the same source repository")
		}
	}
	if opts.TargetRepo.ID == sourceRepoID {
		return nil, util.NewInvalidArgumentErrorf("target repository must be different from the source repository")
	}

	targetIndexes = make([]int64, len(opts.Issues))
	var movedComments []*issues_model.Comment
	err = db.WithTx(ctx, func(ctx context.Context) error {
		sourceRepo, err := repo_model.GetRepositoryByID(ctx, sourceRepoID)
		if err != nil {
			return fmt.Errorf("GetRepositoryByID source: %w", err)
		}
		targetRepo, err := repo_model.GetRepositoryByID(ctx, opts.TargetRepo.ID)
		if err != nil {
			return fmt.Errorf("GetRepositoryByID target: %w", err)
		}
		sourcePerm, err := access_model.GetDoerRepoPermission(ctx, sourceRepo, opts.Doer)
		if err != nil {
			return fmt.Errorf("GetDoerRepoPermission source: %w", err)
		}
		targetPerm, err := access_model.GetDoerRepoPermission(ctx, targetRepo, opts.Doer)
		if err != nil {
			return fmt.Errorf("GetDoerRepoPermission target: %w", err)
		}

		issueIDs := make([]int64, len(opts.Issues))
		for i, issue := range opts.Issues {
			issueIDs[i] = issue.ID
		}
		freshIssues, err := issues_model.GetIssuesByIDs(ctx, issueIDs, true)
		if err != nil {
			return fmt.Errorf("GetIssuesByIDs: %w", err)
		}
		if len(freshIssues) != len(opts.Issues) {
			return issues_model.ErrIssueNotExist{}
		}

		for i, issue := range freshIssues {
			if issue.RepoID != sourceRepoID {
				return issues_model.ErrIssueNotExist{ID: issue.ID, RepoID: issue.RepoID}
			}
			if !sourcePerm.CanWriteIssuesOrPulls(issue.IsPull) {
				return util.NewPermissionDeniedErrorf("no write permission for issue #%d in the source repository", issue.Index)
			}
			if !targetPerm.CanWriteIssuesOrPulls(issue.IsPull) {
				return util.NewPermissionDeniedErrorf("no write permission for issue #%d in the target repository", issue.Index)
			}
			if len(opts.ContentVersions) > 0 && issue.ContentVersion != opts.ContentVersions[i] {
				return issues_model.ErrIssueAlreadyChanged
			}
			if len(opts.ExpectedUpdatedUnix) > 0 && int64(issue.UpdatedUnix) != opts.ExpectedUpdatedUnix[i] {
				return issues_model.ErrIssueAlreadyChanged
			}
			if issue.IsPull {
				return util.NewInvalidArgumentErrorf("pull requests cannot be transferred to another repository")
			}
		}

		for i, issue := range freshIssues {
			newIndex, comment, transferErr := moveIssueToRepo(ctx, issue, sourceRepo, targetRepo, opts.Doer)
			if transferErr != nil {
				return transferErr
			}
			targetIndexes[i] = newIndex
			movedComments = append(movedComments, comment)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	for _, comment := range movedComments {
		notify_service.CreateIssueComment(ctx, opts.Doer, opts.TargetRepo, comment.Issue, comment, nil)
		issue_indexer.UpdateIssueIndexer(ctx, comment.Issue.ID)
	}
	return targetIndexes, nil
}

// moveIssueToRepo moves a single issue. Must be called inside the transfer transaction.
func moveIssueToRepo(ctx context.Context, issue *issues_model.Issue, sourceRepo, targetRepo *repo_model.Repository, doer *user_model.User) (int64, *issues_model.Comment, error) {
	oldIndex := issue.Index
	newIndex, err := db.GetNextResourceIndex(ctx, "issue_index", targetRepo.ID)
	if err != nil {
		return 0, nil, fmt.Errorf("GetNextResourceIndex: %w", err)
	}

	labelMap, err := mapTransferLabels(ctx, issue, targetRepo)
	if err != nil {
		return 0, nil, err
	}
	if err := applyTransferLabels(ctx, issue, labelMap); err != nil {
		return 0, nil, err
	}

	oldMilestoneID := issue.MilestoneID
	if oldMilestoneID > 0 {
		if err := issues_model.UpdateMilestoneCounters(ctx, oldMilestoneID); err != nil {
			return 0, nil, fmt.Errorf("UpdateMilestoneCounters source: %w", err)
		}
	}

	e := db.GetEngine(ctx)
	issue.RepoID = targetRepo.ID
	issue.Index = newIndex
	issue.MilestoneID = 0
	if _, err = e.ID(issue.ID).Cols("repo_id", "`index`", "milestone_id").Update(issue); err != nil {
		return 0, nil, fmt.Errorf("update issue repository: %w", err)
	}

	// comments, reactions, content history, watches, stopwatches, tracked
	// times, assignees, read-state and reviews are linked by issue_id and move with it.
	if _, err = e.In("issue_id", issue.ID).Cols("repo_id").Update(&activities.Notification{RepoID: targetRepo.ID}); err != nil {
		return 0, nil, fmt.Errorf("update notifications: %w", err)
	}
	if _, err = e.In("issue_id", issue.ID).Cols("repo_id").Update(&repo_model.Attachment{RepoID: targetRepo.ID}); err != nil {
		return 0, nil, fmt.Errorf("update attachments: %w", err)
	}
	if _, err = e.Delete(&project_model.ProjectIssue{IssueID: issue.ID}); err != nil {
		return 0, nil, fmt.Errorf("delete project links: %w", err)
	}
	if _, err = e.Delete(&issues_model.IssuePin{IssueID: issue.ID}); err != nil {
		return 0, nil, fmt.Errorf("delete pins: %w", err)
	}

	// issue dependencies stay valid by issue_id; cross-repository links keep working through the redirect.
	if err = issues_model.DecrRepoIssueNumbers(ctx, sourceRepo.ID, false, true, issue.IsClosed); err != nil {
		return 0, nil, err
	}
	if err = issues_model.IncrRepoIssueNumbers(ctx, targetRepo.ID, false, issue.IsClosed); err != nil {
		return 0, nil, err
	}

	if err = issues_model.NewIssueRedirect(ctx, &issues_model.IssueRedirect{
		RepoID:         sourceRepo.ID,
		Index:          oldIndex,
		RedirectRepoID: targetRepo.ID,
		RedirectIndex:  newIndex,
	}); err != nil {
		return 0, nil, fmt.Errorf("NewIssueRedirect: %w", err)
	}

	comment, err := issues_model.CreateComment(ctx, &issues_model.CreateCommentOptions{
		Type:    issues_model.CommentTypeComment,
		Doer:    doer,
		Repo:    targetRepo,
		Issue:   issue,
		Content: fmt.Sprintf("This issue was transferred from %s#%d.", sourceRepo.FullName(), oldIndex),
	})
	if err != nil {
		return 0, nil, fmt.Errorf("CreateComment: %w", err)
	}
	comment.Issue = issue
	return newIndex, comment, nil
}

// mapTransferLabels resolves every issue label to a label usable in the target
// repository: org labels shared by both repositories keep their identity, while
// repository labels are matched by name. Unmatched labels are reported as conflicts.
func mapTransferLabels(ctx context.Context, issue *issues_model.Issue, targetRepo *repo_model.Repository) (map[int64]*issues_model.Label, error) {
	if err := issue.LoadLabels(ctx); err != nil {
		return nil, fmt.Errorf("LoadLabels: %w", err)
	}
	labelMap := make(map[int64]*issues_model.Label, len(issue.Labels))
	for _, label := range issue.Labels {
		if label.OrgID > 0 && label.OrgID == targetRepo.OwnerID {
			labelMap[label.ID] = label
			continue
		}
		targetLabel, err := issues_model.GetLabelInRepoByName(ctx, targetRepo.ID, label.Name)
		if err != nil {
			if _, ok := errors.AsType[issues_model.ErrRepoLabelNotExist](err); ok {
				labelMap[label.ID] = nil
				continue
			}
			return nil, fmt.Errorf("GetLabelInRepoByName: %w", err)
		}
		labelMap[label.ID] = targetLabel
	}
	return labelMap, nil
}

// applyTransferLabels rewrites the issue_label rows in place. Label counters of
// both repositories are fixed with direct updates so no label-change comments are created.
func applyTransferLabels(ctx context.Context, issue *issues_model.Issue, labelMap map[int64]*issues_model.Label) error {
	e := db.GetEngine(ctx)
	for sourceID, targetLabel := range labelMap {
		if targetLabel == nil {
			if _, err := e.Delete(&issues_model.IssueLabel{IssueID: issue.ID, LabelID: sourceID}); err != nil {
				return fmt.Errorf("delete unmatched issue label: %w", err)
			}
			continue
		}
		if targetLabel.ID == sourceID {
			continue
		}
		if _, err := e.Where(builder.Eq{"issue_id": issue.ID, "label_id": sourceID}).Cols("label_id").Update(&issues_model.IssueLabel{LabelID: targetLabel.ID}); err != nil {
			return fmt.Errorf("rewrite issue label: %w", err)
		}
	}
	return adjustTransferLabelCounts(ctx, issue, labelMap)
}

// adjustTransferLabelCounts keeps label.NumIssues/NumClosedIssues consistent.
func adjustTransferLabelCounts(ctx context.Context, issue *issues_model.Issue, labelMap map[int64]*issues_model.Label) error {
	e := db.GetEngine(ctx)
	for sourceID, targetLabel := range labelMap {
		if targetLabel != nil && targetLabel.ID == sourceID {
			continue
		}
		if _, err := e.ID(sourceID).Decr("num_issues").NoAutoTime().Update(new(issues_model.Label)); err != nil {
			return fmt.Errorf("decr source label count: %w", err)
		}
		if issue.IsClosed {
			if _, err := e.ID(sourceID).Decr("num_closed_issues").NoAutoTime().Update(new(issues_model.Label)); err != nil {
				return fmt.Errorf("decr source label closed count: %w", err)
			}
		}
		if targetLabel == nil {
			continue
		}
		if _, err := e.ID(targetLabel.ID).Incr("num_issues").NoAutoTime().Update(new(issues_model.Label)); err != nil {
			return fmt.Errorf("incr target label count: %w", err)
		}
		if issue.IsClosed {
			if _, err := e.ID(targetLabel.ID).Incr("num_closed_issues").NoAutoTime().Update(new(issues_model.Label)); err != nil {
				return fmt.Errorf("incr target label closed count: %w", err)
			}
		}
	}
	return nil
}

// PreviewTransferIssues dry-runs a transfer without writing anything and reports
// the target index, label mapping and permission conflicts per issue.
func PreviewTransferIssues(ctx context.Context, doer *user_model.User, sourceRepo, targetRepo *repo_model.Repository, issueIDs []int64) (*TransferPreview, error) {
	if targetRepo.ID == sourceRepo.ID {
		return nil, util.NewInvalidArgumentErrorf("target repository must be different from the source repository")
	}
	issues, err := issues_model.GetIssuesByIDs(ctx, issueIDs)
	if err != nil {
		return nil, fmt.Errorf("GetIssuesByIDs: %w", err)
	}
	if len(issues) != len(issueIDs) {
		return nil, issues_model.ErrIssueNotExist{}
	}
	order := make(map[int64]int, len(issueIDs))
	for i, id := range issueIDs {
		order[id] = i
	}
	slices.SortFunc(issues, func(a, b *issues_model.Issue) int { return order[a.ID] - order[b.ID] })

	sourcePerm, err := access_model.GetDoerRepoPermission(ctx, sourceRepo, doer)
	if err != nil {
		return nil, fmt.Errorf("GetDoerRepoPermission source: %w", err)
	}
	targetPerm, err := access_model.GetDoerRepoPermission(ctx, targetRepo, doer)
	if err != nil {
		return nil, fmt.Errorf("GetDoerRepoPermission target: %w", err)
	}

	nextIndex, err := issues_model.PeekNextIssueIndex(ctx, targetRepo.ID)
	if err != nil {
		return nil, err
	}

	preview := &TransferPreview{Issues: make([]*TransferPreviewItem, 0, len(issues)), AllTransferable: true}
	for i, issue := range issues {
		item := &TransferPreviewItem{
			IssueID:        issue.ID,
			Index:          issue.Index,
			Title:          issue.Title,
			ContentVersion: issue.ContentVersion,
			UpdatedUnix:    int64(issue.UpdatedUnix),
			TargetIndex:    nextIndex + int64(i),
			issue:          issue,
		}
		if issue.RepoID != sourceRepo.ID {
			item.ErrorCode = transferErrWrongRepo
		} else if issue.IsPull {
			item.ErrorCode = transferErrPullRequest
		} else {
			if !sourcePerm.CanWriteIssuesOrPulls(issue.IsPull) {
				item.ErrorCode = transferErrSourcePerm
			} else if !targetPerm.CanWriteIssuesOrPulls(issue.IsPull) {
				item.ErrorCode = transferErrTargetPerm
			}
		}

		labelMap, labelErr := mapTransferLabels(ctx, issue, targetRepo)
		if labelErr != nil {
			return nil, labelErr
		}
		item.labelMap = labelMap
		item.Labels = make([]*LabelTransfer, 0, len(issue.Labels))
		for _, label := range issue.Labels {
			targetLabel := labelMap[label.ID]
			lt := &LabelTransfer{ID: label.ID, Name: label.Name, Color: label.Color}
			if targetLabel != nil {
				lt.TargetID = targetLabel.ID
			} else {
				lt.Conflict = true
			}
			item.Labels = append(item.Labels, lt)
		}

		item.Transferable = item.ErrorCode == ""
		if !item.Transferable {
			preview.AllTransferable = false
		}
		preview.Issues = append(preview.Issues, item)
	}
	return preview, nil
}
