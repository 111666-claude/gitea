// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"strconv"
	"testing"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type transferLabelJSON struct {
	ID       int64 `json:"id"`
	TargetID int64 `json:"target_id"`
	Conflict bool  `json:"conflict"`
}

type transferPreviewJSON struct {
	Issues []struct {
		IssueID        int64               `json:"issue_id"`
		Index          int64               `json:"index"`
		TargetIndex    int64               `json:"target_index"`
		ContentVersion int                 `json:"content_version"`
		UpdatedUnix    int64               `json:"updated_unix"`
		Transferable   bool                `json:"transferable"`
		ErrorCode      string              `json:"error_code"`
		Labels         []transferLabelJSON `json:"labels"`
	} `json:"issues"`
	AllTransferable bool `json:"all_transferable"`
}

type transferConfirmJSON struct {
	Transferred []struct {
		IssueID     int64  `json:"issue_id"`
		TargetIndex int64  `json:"target_index"`
		TargetURL   string `json:"target_url"`
	} `json:"transferred"`
}

func TestIssueTransferBatch(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	sourceRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	targetRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})

	// target repo already has a same-named label; source label 2 has no target match
	targetLabel := &issues_model.Label{RepoID: targetRepo.ID, Name: "label1", Color: "#123456"}
	require.NoError(t, issues_model.NewLabel(t.Context(), targetLabel))

	issue1 := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})
	issue2 := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 5})
	third := &issues_model.Issue{RepoID: sourceRepo.ID, PosterID: doer.ID, Title: "third transfer issue"}
	require.NoError(t, issues_model.NewIssue(t.Context(), sourceRepo, third, nil, nil))

	session := loginUser(t, "user2")
	form := map[string]string{
		"target_repo_id": strconv.FormatInt(targetRepo.ID, 10),
		"issue_ids":      strconv.FormatInt(issue1.ID, 10) + "," + strconv.FormatInt(issue2.ID, 10) + "," + strconv.FormatInt(third.ID, 10),
	}

	// preview reports target numbers and the label conflict, but changes nothing
	resp := session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/issues/transfer/preview", form), http.StatusOK)
	preview := DecodeJSON(t, resp, transferPreviewJSON{})
	assert.True(t, preview.AllTransferable)
	require.Len(t, preview.Issues, 3)
	for i, item := range preview.Issues {
		assert.Equal(t, int64(3+i), item.TargetIndex)
		assert.True(t, item.Transferable)
	}
	var labelConflict *transferLabelJSON
	for _, label := range preview.Issues[0].Labels {
		if label.ID == 1 {
			assert.Equal(t, targetLabel.ID, label.TargetID)
		}
	}
	for _, label := range preview.Issues[1].Labels {
		if label.ID == 2 {
			labelConflict = &label
		}
	}
	require.NotNil(t, labelConflict)
	assert.True(t, labelConflict.Conflict)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue1.ID, RepoID: sourceRepo.ID})

	// concurrent edit invalidates the preview version for one issue, so confirm is rejected wholesale
	confirmForm := map[string]string{
		"target_repo_id":   form["target_repo_id"],
		"issue_ids":        form["issue_ids"],
		"content_versions": strconv.Itoa(preview.Issues[0].ContentVersion+10) + ",0,0",
		"updated_unix":     joinUpdatedUnix(preview),
	}
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/issues/transfer/confirm", confirmForm), http.StatusBadRequest)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue1.ID, RepoID: sourceRepo.ID, Index: 1})
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue2.ID, RepoID: sourceRepo.ID})
	unittest.AssertNotExistsBean(t, &issues_model.IssueRedirect{RepoID: sourceRepo.ID})

	// confirm with the exact versions and update times returned by the preview moves all three issues
	confirmForm["content_versions"] = joinContentVersions(preview)
	confirmForm["updated_unix"] = joinUpdatedUnix(preview)
	resp = session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/issues/transfer/confirm", confirmForm), http.StatusOK)
	confirm := DecodeJSON(t, resp, transferConfirmJSON{})
	require.Len(t, confirm.Transferred, 3)

	for i, sourceIssue := range []*issues_model.Issue{issue1, issue2, third} {
		moved := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: sourceIssue.ID})
		assert.Equal(t, targetRepo.ID, moved.RepoID)
		assert.Equal(t, confirm.Transferred[i].TargetIndex, moved.Index)
		redirect := unittest.AssertExistsAndLoadBean(t, &issues_model.IssueRedirect{RepoID: sourceRepo.ID, Index: sourceIssue.Index})
		assert.Equal(t, targetRepo.ID, redirect.RedirectRepoID)
	}

	// the old URL redirects to the new location
	oldURL := "/user2/repo1/issues/" + strconv.FormatInt(issue1.Index, 10)
	resp = session.MakeRequest(t, NewRequest(t, "GET", oldURL), http.StatusSeeOther)
	assert.Equal(t, confirm.Transferred[0].TargetURL, test.RedirectURL(resp))
}

func joinContentVersions(preview transferPreviewJSON) string {
	result := ""
	for i, item := range preview.Issues {
		if i > 0 {
			result += ","
		}
		result += strconv.Itoa(item.ContentVersion)
	}
	return result
}

func joinUpdatedUnix(preview transferPreviewJSON) string {
	result := ""
	for i, item := range preview.Issues {
		if i > 0 {
			result += ","
		}
		result += strconv.FormatInt(item.UpdatedUnix, 10)
	}
	return result
}

func TestIssueTransferSingle(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	sourceRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	targetRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})

	session := loginUser(t, "user2")
	form := map[string]string{"target_repo_id": strconv.FormatInt(targetRepo.ID, 10)}
	resp := session.MakeRequest(t, NewRequestWithValues(t, "POST",
		"/user2/repo1/issues/"+strconv.FormatInt(issue.Index, 10)+"/transfer", form), http.StatusOK)
	confirm := DecodeJSON(t, resp, struct {
		TargetIndex int64  `json:"target_index"`
		TargetURL   string `json:"target_url"`
	}{})

	moved := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue.ID})
	assert.Equal(t, targetRepo.ID, moved.RepoID)
	assert.Equal(t, confirm.TargetIndex, moved.Index)

	redirect := unittest.AssertExistsAndLoadBean(t, &issues_model.IssueRedirect{RepoID: sourceRepo.ID, Index: issue.Index})
	assert.Equal(t, targetRepo.ID, redirect.RedirectRepoID)
	assert.Equal(t, confirm.TargetIndex, redirect.RedirectIndex)
}
