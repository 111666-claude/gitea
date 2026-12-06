// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package release

import (
	"strings"
	"testing"
	"time"

	activities_model "gitea.dev/models/activities"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/timeutil"
	feed_service "gitea.dev/services/feed"

	// Register the webhook notifier (it self-registers in init); no webhook rows exist here.
	_ "gitea.dev/services/webhook"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPublishDueScheduledReleases_FrozenClock drives the cron entry with a frozen
// clock: the schedule is not due before the target time, the first execution publishes
// exactly once, and a second execution adds no second public event.
func TestPublishDueScheduledReleases_FrozenClock(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	require.NoError(t, feed_service.Init())

	frozen := time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC)
	unsetClock := timeutil.MockSet(frozen)
	defer unsetClock()

	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})

	gitRepo, err := git.OpenRepository(t.Context(), repo)
	require.NoError(t, err)
	defer gitRepo.Close()

	// Avoid the fixture-protected "v-*" tag pattern on repo 1 (empty allowlist denies everyone).
	tag := "vschedunit-" + strings.ToLower(strings.ReplaceAll(t.Name(), "_", "-"))
	scheduledUnix := timeutil.TimeStamp(frozen.Add(2 * time.Hour).Unix())
	rel := &repo_model.Release{
		RepoID:        repo.ID,
		Repo:          repo,
		PublisherID:   user.ID,
		Publisher:     user,
		TagName:       tag,
		LowerTagName:  strings.ToLower(tag),
		Target:        "master",
		Title:         tag,
		Note:          "scheduled release",
		IsDraft:       true,
		IsTag:         false,
		ScheduledUnix: scheduledUnix,
		ScheduledByID: user.ID,
		CreatedUnix:   timeutil.TimeStampNow(),
	}
	require.NoError(t, CreateRelease(t.Context(), gitRepo, rel, nil, "", ""))
	require.False(t, git.IsTagExist(t.Context(), repo, tag), "draft creation must not create the tag")

	publishActions := func() int {
		return unittest.GetCount(t, &activities_model.Action{
			RepoID:  repo.ID,
			UserID:  user.ID,
			OpType:  activities_model.ActionPublishRelease,
			RefName: git.RefNameFromTag(tag).String(),
		})
	}

	// Before the target time the task must leave the draft untouched.
	require.NoError(t, PublishDueScheduledReleases(t.Context()))
	rel, err = repo_model.GetReleaseByID(t.Context(), rel.ID)
	require.NoError(t, err)
	assert.True(t, rel.IsDraft)
	assert.Equal(t, scheduledUnix, rel.ScheduledUnix)
	assert.Equal(t, 0, publishActions())

	// Advance the frozen clock past the scheduled time and run the task twice,
	// simulating duplicate worker executions.
	timeutil.MockSet(frozen.Add(3 * time.Hour))

	require.NoError(t, PublishDueScheduledReleases(t.Context()))
	rel, err = repo_model.GetReleaseByID(t.Context(), rel.ID)
	require.NoError(t, err)
	assert.False(t, rel.IsDraft, "first due execution publishes the release")
	assert.Equal(t, timeutil.TimeStamp(0), rel.ScheduledUnix)
	assert.NotZero(t, rel.PublishedUnix)
	assert.True(t, git.IsTagExist(t.Context(), repo, tag), "the tag is created at publish time")
	assert.Equal(t, 1, publishActions(), "exactly one public release event after the first execution")

	require.NoError(t, PublishDueScheduledReleases(t.Context()))
	assert.Equal(t, 1, publishActions(), "a second task execution must not emit another event")
	assert.Equal(t, 1, unittest.GetCount(t, &repo_model.Release{RepoID: repo.ID, TagName: tag}))
}
