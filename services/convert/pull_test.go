// Copyright 2020 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package convert

import (
	"strings"
	"testing"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
)

func TestPullRequest_MergeCheckStatus(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	assert.NoError(t, pr.LoadIssue(t.Context()))

	for _, tc := range []struct {
		status issues_model.PullRequestStatus
		want   structs.MergeCheckStatus
	}{
		{issues_model.PullRequestStatusChecking, structs.MergeCheckStatusChecking},
		{issues_model.PullRequestStatusConflict, structs.MergeCheckStatusConflict},
		{issues_model.PullRequestStatusError, structs.MergeCheckStatusError},
		{issues_model.PullRequestStatusUnrelated, structs.MergeCheckStatusError},
		{issues_model.PullRequestStatusEmpty, structs.MergeCheckStatusEmpty},
		{issues_model.PullRequestStatusAncestor, structs.MergeCheckStatusEmpty},
		{issues_model.PullRequestStatusMergeable, structs.MergeCheckStatusNoConflict},
	} {
		pr.Status, pr.HasMerged = tc.status, false
		single := ToAPIPullRequest(t.Context(), pr, nil)
		list, err := ToAPIPullRequests(t.Context(), pr.BaseRepo, []*issues_model.PullRequest{pr}, nil)
		assert.NoError(t, err)
		assert.Equal(t, tc.want, single.MergeCheckStatus)
		assert.Equal(t, tc.want, ToPayloadPullRequest(t.Context(), pr, nil).MergeCheckStatus)
		assert.Equal(t, tc.want, list[0].MergeCheckStatus)
	}

	// a merged row keeps its pre-merge status, which is conflict for migrated rows
	pr.HasMerged, pr.Status = true, issues_model.PullRequestStatusConflict
	assert.Equal(t, structs.MergeCheckStatusMerged, ToAPIPullRequest(t.Context(), pr, nil).MergeCheckStatus)
	assert.Equal(t, structs.MergeCheckStatusMerged, ToPayloadPullRequest(t.Context(), pr, nil).MergeCheckStatus)

	// the WIP title rules out merging but does not change the merge check result
	pr.Status, pr.HasMerged = issues_model.PullRequestStatusMergeable, false
	pr.Issue.Title = "WIP: " + pr.Issue.Title
	assert.False(t, ToAPIPullRequest(t.Context(), pr, nil).Mergeable)
	assert.Equal(t, structs.MergeCheckStatusNoConflict, ToAPIPullRequest(t.Context(), pr, nil).MergeCheckStatus)
	assert.Equal(t, structs.MergeCheckStatusNoConflict, ToPayloadPullRequest(t.Context(), pr, nil).MergeCheckStatus)
	pr.Issue.Title = strings.TrimPrefix(pr.Issue.Title, "WIP: ")
}

func TestPullRequest_APIFormat(t *testing.T) {
	// with HeadRepo
	assert.NoError(t, unittest.PrepareTestDatabase())
	headRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 1})
	assert.NoError(t, pr.LoadAttributes(t.Context()))
	assert.NoError(t, pr.LoadIssue(t.Context()))
	apiPullRequest := ToAPIPullRequest(t.Context(), pr, nil)
	assert.NotNil(t, apiPullRequest)
	assert.Equal(t, &structs.PRBranchInfo{
		Name:       "branch1",
		Ref:        "refs/pull/2/head",
		Sha:        "4a357436d925b5c974181ff12a994538ddc5a269",
		RepoID:     1,
		Repository: ToRepo(t.Context(), headRepo, access_model.Permission{AccessMode: perm.AccessModeRead}),
	}, apiPullRequest.Head)

	// withOut HeadRepo
	pr = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 1})
	assert.NoError(t, pr.LoadIssue(t.Context()))
	assert.NoError(t, pr.LoadAttributes(t.Context()))
	// simulate fork deletion
	pr.HeadRepo = nil
	pr.HeadRepoID = 100000
	apiPullRequest = ToAPIPullRequest(t.Context(), pr, nil)
	assert.NotNil(t, apiPullRequest)
	assert.Nil(t, apiPullRequest.Head.Repository)
	assert.EqualValues(t, -1, apiPullRequest.Head.RepoID)

	apiPullRequests, err := ToAPIPullRequests(t.Context(), pr.BaseRepo, []*issues_model.PullRequest{pr}, nil)
	assert.NoError(t, err)
	assert.Len(t, apiPullRequests, 1)
	assert.NotNil(t, apiPullRequests[0])
	assert.Nil(t, apiPullRequests[0].Head.Repository)
	assert.EqualValues(t, -1, apiPullRequests[0].Head.RepoID)

	pr = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	assert.NoError(t, pull_model.ScheduleAutoMerge(t.Context(), doer, pr.ID, repo_model.MergeStyleSquash, "the title\n\nthe body", false))
	expected := &structs.PullRequestAutoMerge{
		EnabledBy:     ToUser(t.Context(), doer, nil),
		MergeMethod:   "squash",
		CommitTitle:   "the title",
		CommitMessage: "the body",
	}
	assert.Equal(t, expected, ToAPIPullRequest(t.Context(), pr, nil).AutoMerge)
	apiPullRequests, err = ToAPIPullRequests(t.Context(), pr.BaseRepo, []*issues_model.PullRequest{pr}, nil)
	assert.NoError(t, err)
	assert.Equal(t, expected, apiPullRequests[0].AutoMerge)
}
