// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"testing"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createTransferIssue(t *testing.T, repo *repo_model.Repository, poster *user_model.User, title string) *issues_model.Issue {
	t.Helper()
	issue := &issues_model.Issue{RepoID: repo.ID, PosterID: poster.ID, Title: title, Content: "content of " + title}
	require.NoError(t, issues_model.NewIssue(t.Context(), repo, issue, nil, nil))
	return issue
}

// TestTransferIssues_AllOrNothing verifies the whole batch is moved together and
// the old URLs redirect, including label remapping and label counter updates.
func TestTransferIssues_AllOrNothing(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())

	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	sourceRepo := transferRepo(t, 1)
	targetRepo := transferRepo(t, 2)

	// the target repository already has a label with the same name as source label 1
	targetLabel := &issues_model.Label{RepoID: targetRepo.ID, Name: "label1", Color: "#123456"}
	require.NoError(t, issues_model.NewLabel(t.Context(), targetLabel))

	issues := []*issues_model.Issue{
		unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1}),
		unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 5}),
		createTransferIssue(t, sourceRepo, doer, "third issue"),
	}
	versions := []int{issues[0].ContentVersion, issues[1].ContentVersion, issues[2].ContentVersion}
	updatedUnix := []int64{int64(issues[0].UpdatedUnix), int64(issues[1].UpdatedUnix), int64(issues[2].UpdatedUnix)}

	preview, err := PreviewTransferIssues(t.Context(), doer, sourceRepo, targetRepo,
		[]int64{issues[0].ID, issues[1].ID, issues[2].ID})
	require.NoError(t, err)
	require.Len(t, preview.Issues, 3)
	assert.True(t, preview.AllTransferable)
	for i, item := range preview.Issues {
		assert.Equal(t, int64(3+i), item.TargetIndex) // target repo starts at max_index 2
		assert.True(t, item.Transferable)
	}
	// nothing was written by the dry run
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issues[0].ID, RepoID: sourceRepo.ID})
	unittest.AssertNotExistsBean(t, &issues_model.IssueRedirect{RepoID: sourceRepo.ID})

	targetIndexes, err := TransferIssues(t.Context(), &TransferIssuesOptions{
		Doer: doer, TargetRepo: targetRepo, Issues: issues,
		ContentVersions: versions, ExpectedUpdatedUnix: updatedUnix,
	})
	require.NoError(t, err)
	assert.Equal(t, []int64{3, 4, 5}, targetIndexes)

	for i, issue := range issues {
		moved := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue.ID})
		assert.Equal(t, targetRepo.ID, moved.RepoID)
		assert.Equal(t, targetIndexes[i], moved.Index)
		redirect := unittest.AssertExistsAndLoadBean(t, &issues_model.IssueRedirect{RepoID: sourceRepo.ID, Index: issue.Index})
		assert.Equal(t, targetRepo.ID, redirect.RedirectRepoID)
		assert.Equal(t, targetIndexes[i], redirect.RedirectIndex)
	}

	// source label 1 was remapped to the same-named target label, label 2 has no match and was dropped
	unittest.AssertNotExistsBean(t, &issues_model.IssueLabel{IssueID: issues[0].ID, LabelID: 1})
	unittest.AssertExistsAndLoadBean(t, &issues_model.IssueLabel{IssueID: issues[0].ID, LabelID: targetLabel.ID})
	unittest.AssertNotExistsBean(t, &issues_model.IssueLabel{IssueID: issues[1].ID, LabelID: 2})

	// a transfer system comment exists on the moved issue
	comments, err := issues_model.FindComments(t.Context(), &issues_model.FindCommentsOptions{IssueID: issues[0].ID})
	require.NoError(t, err)
	require.NotEmpty(t, comments)
	assert.Contains(t, comments[len(comments)-1].Content, "transferred from")
}

// TestTransferIssues_VersionConflict simulates a concurrent edit: when the
// submitted version is stale, nothing in the batch is moved.
func TestTransferIssues_VersionConflict(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())

	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	sourceRepo := transferRepo(t, 1)
	targetRepo := transferRepo(t, 2)
	issues := []*issues_model.Issue{
		unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1}),
		unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 5}),
	}
	staleVersions := []int{issues[0].ContentVersion + 10, issues[1].ContentVersion}

	_, err := TransferIssues(t.Context(), &TransferIssuesOptions{
		Doer: doer, TargetRepo: targetRepo, Issues: issues, ContentVersions: staleVersions,
	})
	assert.ErrorIs(t, err, issues_model.ErrIssueAlreadyChanged)

	// all issues stay in the source repository, no redirect and no index consumed
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1, RepoID: sourceRepo.ID, Index: 1})
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 5, RepoID: sourceRepo.ID})
	unittest.AssertNotExistsBean(t, &issues_model.IssueRedirect{RepoID: sourceRepo.ID})
}

// TestTransferIssues_ConcurrentTitleEdit verifies an edit that does not bump
// ContentVersion (a title change) is still detected through UpdatedUnix.
func TestTransferIssues_ConcurrentTitleEdit(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())

	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	sourceRepo := transferRepo(t, 1)
	targetRepo := transferRepo(t, 2)
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})

	preview, err := PreviewTransferIssues(t.Context(), doer, sourceRepo, targetRepo, []int64{issue.ID})
	require.NoError(t, err)
	baseline := preview.Issues[0]

	// a concurrent title edit leaves ContentVersion untouched but moves UpdatedUnix
	require.NoError(t, issues_model.UpdateIssueCols(t.Context(), &issues_model.Issue{ID: issue.ID, Title: "edited title"}, "name"))

	_, err = TransferIssues(t.Context(), &TransferIssuesOptions{
		Doer: doer, TargetRepo: targetRepo, Issues: []*issues_model.Issue{issue},
		ContentVersions:     []int{baseline.ContentVersion},
		ExpectedUpdatedUnix: []int64{baseline.UpdatedUnix},
	})
	assert.ErrorIs(t, err, issues_model.ErrIssueAlreadyChanged)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue.ID, RepoID: sourceRepo.ID})
	unittest.AssertNotExistsBean(t, &issues_model.IssueRedirect{RepoID: sourceRepo.ID})
}

// TestTransferIssues_PermissionConflict checks a missing target permission
// rejects the whole batch without partial movement.
func TestTransferIssues_PermissionConflict(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())

	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	sourceRepo := transferRepo(t, 4) // owned by user5
	targetRepo := transferRepo(t, 2) // user2's private repo
	issue := createTransferIssue(t, sourceRepo, doer, "no access issue")

	preview, err := PreviewTransferIssues(t.Context(), doer, sourceRepo, targetRepo, []int64{issue.ID})
	require.NoError(t, err)
	require.Len(t, preview.Issues, 1)
	assert.False(t, preview.Issues[0].Transferable)
	assert.Equal(t, transferErrTargetPerm, preview.Issues[0].ErrorCode)

	_, err = TransferIssues(t.Context(), &TransferIssuesOptions{
		Doer: doer, TargetRepo: targetRepo, Issues: []*issues_model.Issue{issue},
	})
	require.Error(t, err)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue.ID, RepoID: sourceRepo.ID})
}

func transferRepo(t *testing.T, id int64) *repo_model.Repository {
	t.Helper()
	return unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})
}
