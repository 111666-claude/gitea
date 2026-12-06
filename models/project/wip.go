// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package project

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/util"
)

// ErrColumnWIPLimitExceeded classifies a rejected placement as a conflict (HTTP 409):
// another placement may hold the last slot, or the column's limit is already reached.
var ErrColumnWIPLimitExceeded = util.ErrorWrap(util.ErrAlreadyExist, "project column WIP limit exceeded")

// NewColumnWIPLimitError builds the user-facing conflict error for a rejected placement.
func NewColumnWIPLimitError(column *Column, currentActive, incomingActive int64) error {
	return util.ErrorWrap(ErrColumnWIPLimitExceeded,
		"column %q has a WIP limit of %d: %d open cards are in it and this move would add %d more",
		column.Title, column.WIPLimit, currentActive, incomingActive)
}

// columnActiveCountRow is a GROUP BY result for active cards per stored board id.
type columnActiveCountRow struct {
	BoardID int64 `xorm:"project_board_id"`
	Count   int64 `xorm:"count"`
}

// CountColumnActiveIssues counts the cards that consume a WIP slot in the column:
// open issues in repositories that are not archived. Closed cards and cards from
// archived repositories stay visible on the board but release their slot.
func CountColumnActiveIssues(ctx context.Context, column *Column) (int64, error) {
	cnt, err := db.GetEngine(ctx).Table("project_issue").
		Join("INNER", "issue", "issue.id = project_issue.issue_id").
		Join("INNER", "repository", "repository.id = issue.repo_id").
		Where("project_issue.project_id=?", column.ProjectID).
		In("project_issue.project_board_id", columnIssueIDs(column)).
		And("issue.is_closed=?", false).
		And("repository.is_archived=?", false).
		Cols("project_issue.issue_id").
		Count()
	return cnt, err
}

// GetActiveColumnIssueCounts returns WIP-counted card counts keyed by the stored
// project_board_id. Legacy rows with board id 0 belong to the default column, so
// callers add counts[0] to the default column's own count.
func GetActiveColumnIssueCounts(ctx context.Context, projectID int64) (map[int64]int64, error) {
	rows := make([]columnActiveCountRow, 0)
	err := db.GetEngine(ctx).Table("project_issue").
		Select("project_issue.project_board_id AS project_board_id, COUNT(*) AS count").
		Join("INNER", "issue", "issue.id = project_issue.issue_id").
		Join("INNER", "repository", "repository.id = issue.repo_id").
		Where("project_issue.project_id=?", projectID).
		And("issue.is_closed=?", false).
		And("repository.is_archived=?", false).
		GroupBy("project_issue.project_board_id").
		Find(&rows)
	if err != nil {
		return nil, err
	}
	counts := make(map[int64]int64, len(rows))
	for _, row := range rows {
		counts[row.BoardID] = row.Count
	}
	return counts, nil
}

// countIncomingActiveOutsideColumn counts the active incoming issues that are not
// already claimed by the column. Rows written earlier in the same transaction are
// visible here, so a batch moving several issues accumulates correctly.
func countIncomingActiveOutsideColumn(ctx context.Context, column *Column, issueIDs []int64) (int64, error) {
	activeIDs := make([]int64, 0, len(issueIDs))
	if err := db.GetEngine(ctx).Table("issue").
		Join("INNER", "repository", "repository.id = issue.repo_id").
		In("issue.id", issueIDs).
		And("issue.is_closed=?", false).
		And("repository.is_archived=?", false).
		Cols("issue.id").
		Find(&activeIDs); err != nil {
		return 0, err
	}
	if len(activeIDs) == 0 {
		return 0, nil
	}

	claimedIDs := make([]int64, 0, len(activeIDs))
	if err := db.GetEngine(ctx).Table("project_issue").
		Where("project_id=?", column.ProjectID).
		In("issue_id", activeIDs).
		In("project_board_id", columnIssueIDs(column)).
		Cols("issue_id").
		Find(&claimedIDs); err != nil {
		return 0, err
	}
	claimed := make(map[int64]struct{}, len(claimedIDs))
	for _, id := range claimedIDs {
		claimed[id] = struct{}{}
	}
	return int64(len(activeIDs) - len(claimed)), nil
}

// CheckColumnWIPLimit rejects a placement that would push the column's active card
// count above its WIP limit. It must run inside the transaction that performs the
// placement: LockProject takes the project row lock for the whole transaction, so
// concurrent placements in the same project are serialized and only one can take
// the last slot. Columns without a limit and operations that only reorder cards
// already in the column are unaffected.
func CheckColumnWIPLimit(ctx context.Context, column *Column, incomingIssueIDs []int64) error {
	if column == nil || column.WIPLimit <= 0 || len(incomingIssueIDs) == 0 {
		return nil
	}

	if err := LockProject(ctx, column.ProjectID); err != nil {
		return err
	}
	// the limit may have been changed after the caller loaded the column
	fresh, err := GetColumnByIDAndProjectID(ctx, column.ID, column.ProjectID)
	if err != nil {
		return err
	}
	if fresh.WIPLimit <= 0 {
		return nil
	}

	currentActive, err := CountColumnActiveIssues(ctx, fresh)
	if err != nil {
		return err
	}
	incomingActive, err := countIncomingActiveOutsideColumn(ctx, fresh, incomingIssueIDs)
	if err != nil {
		return err
	}
	// incomingActive == 0 means every moved card is already in the column (a reorder);
	// a lowered limit must not block reordering the cards that are already there.
	if incomingActive > 0 && currentActive+incomingActive > int64(fresh.WIPLimit) {
		return NewColumnWIPLimitError(fresh, currentActive, incomingActive)
	}
	return nil
}
