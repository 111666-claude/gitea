// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"testing"
	"time"

	activities_model "gitea.dev/models/activities"
	auth_model "gitea.dev/models/auth"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	webhook_model "gitea.dev/models/webhook"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	webhook_module "gitea.dev/modules/webhook"
	release_service "gitea.dev/services/release"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	schedTestOwner = "user2"
	schedTestRepo  = "repo1"
)

func schedReleaseURL(id int64) string {
	return fmt.Sprintf("/api/v1/repos/%s/%s/releases/%d", schedTestOwner, schedTestRepo, id)
}

// createScheduledReleaseViaAPI creates a draft release carrying a one-time schedule.
// Tags use the "vsched" prefix because repo1 fixtures protect the "v-*" pattern.
func createScheduledReleaseViaAPI(t *testing.T, token, tag string, scheduledAt time.Time) *api.Release {
	t.Helper()
	req := NewRequestWithJSON(t, http.MethodPost,
		fmt.Sprintf("/api/v1/repos/%s/%s/releases", schedTestOwner, schedTestRepo),
		&api.CreateReleaseOption{
			TagName:     tag,
			Target:      "master",
			Title:       tag,
			Note:        "scheduled release notes",
			ScheduledAt: &scheduledAt,
		}).AddTokenAuth(token)
	resp := MakeRequest(t, req, http.StatusCreated)
	return DecodeJSON(t, resp, &api.Release{})
}

func createReleaseWebhookForCounting(t *testing.T, token string) *api.Hook {
	t.Helper()
	req := NewRequestWithJSON(t, http.MethodPost,
		fmt.Sprintf("/api/v1/repos/%s/%s/hooks", schedTestOwner, schedTestRepo),
		&api.CreateHookOption{
			Type: "gitea",
			Config: api.CreateHookOptionConfig{
				"content_type": "json",
				"url":          "http://127.0.0.1:9/scheduled-release-hook",
			},
			Events: []string{string(webhook_module.HookEventRelease)},
			Active: true,
		}).AddTokenAuth(token)
	resp := MakeRequest(t, req, http.StatusCreated)
	return DecodeJSON(t, resp, &api.Hook{})
}

func uploadReleaseAsset(t *testing.T, token string, releaseID int64, filename, content string) *api.Attachment {
	t.Helper()
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("attachment", filename)
	require.NoError(t, err)
	_, err = io.WriteString(part, content)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	req := NewRequestWithBody(t, http.MethodPost,
		fmt.Sprintf("/api/v1/repos/%s/%s/releases/%d/assets", schedTestOwner, schedTestRepo, releaseID),
		bytes.NewReader(body.Bytes())).
		AddTokenAuth(token).
		SetHeader("Content-Type", writer.FormDataContentType())
	resp := MakeRequest(t, req, http.StatusCreated)
	return DecodeJSON(t, resp, &api.Attachment{})
}

func countPublishActions(t *testing.T, tag string, userID int64) int {
	t.Helper()
	return unittest.GetCount(t, &activities_model.Action{
		RepoID:  1,
		UserID:  userID,
		OpType:  activities_model.ActionPublishRelease,
		RefName: "refs/tags/" + tag,
	})
}

func countReleaseHookTasks(t *testing.T, hookID int64) int {
	t.Helper()
	return unittest.GetCount(t, &webhook_model.HookTask{
		HookID:    hookID,
		EventType: webhook_module.HookEventRelease,
	})
}

// TestScheduledReleaseWorkerPublish verifies the due path end to end: a scheduled
// draft and its asset are anonymous-invisible before the time, two task executions
// (plus any background worker) produce exactly one public event and one webhook,
// and the release and asset become public afterwards.
func TestScheduledReleaseWorkerPublish(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	session := loginUser(t, schedTestOwner)
	token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeAll)
	hook := createReleaseWebhookForCounting(t, token)

	tag := "vsched-worker-publish"
	// Already due relative to the real clock; the service entry evaluates the clock itself.
	scheduledAt := time.Now().Add(-time.Minute)
	release := createScheduledReleaseViaAPI(t, token, tag, scheduledAt)
	require.True(t, release.IsDraft)
	require.NotNil(t, release.ScheduledAt)
	require.Equal(t, scheduledAt.Truncate(time.Second), release.ScheduledAt.Truncate(time.Second))

	asset := uploadReleaseAsset(t, token, release.ID, "sched-asset.txt", "scheduled asset content\n")
	require.Equal(t, "sched-asset.txt", asset.Name)

	// The draft release and its attachment are not reachable anonymously or by a read-only user.
	MakeRequest(t, NewRequest(t, http.MethodGet, schedReleaseURL(release.ID)), http.StatusNotFound)
	readerToken := getUserToken(t, "user4", auth_model.AccessTokenScopeReadRepository)
	MakeRequest(t, NewRequest(t, http.MethodGet, schedReleaseURL(release.ID)).AddTokenAuth(readerToken), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, http.MethodGet, "/"+schedTestOwner+"/"+schedTestRepo+"/releases/tag/"+tag), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, http.MethodGet, "/"+schedTestOwner+"/"+schedTestRepo+"/releases/download/"+tag+"/sched-asset.txt"), http.StatusNotFound)

	// Two task executions, as a duplicate worker would invoke the cron entry.
	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))

	// The background cron task may also have claimed the row; the claim makes the outcome identical.
	require.Eventually(t, func() bool {
		rel := unittest.AssertExistsAndLoadBean(t, &repo_model.Release{ID: release.ID})
		return !rel.IsDraft && rel.ScheduledUnix == 0 &&
			countPublishActions(t, tag, 2) == 1 &&
			countReleaseHookTasks(t, hook.ID) == 1
	}, 5*time.Second, 20*time.Millisecond, "scheduled release should be published exactly once")

	rel := unittest.AssertExistsAndLoadBean(t, &repo_model.Release{ID: release.ID})
	assert.False(t, rel.IsDraft)
	assert.Equal(t, int64(0), int64(rel.ScheduledUnix))
	assert.NotZero(t, rel.PublishedUnix)
	assert.Equal(t, 1, countPublishActions(t, tag, 2), "exactly one public release event")
	assert.Equal(t, 1, countReleaseHookTasks(t, hook.ID), "exactly one release webhook task")

	// Further duplicate executions must not add events or webhooks.
	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	assert.Equal(t, 1, countPublishActions(t, tag, 2))
	assert.Equal(t, 1, countReleaseHookTasks(t, hook.ID))
	assert.Equal(t, 1, unittest.GetCount(t, &repo_model.Release{RepoID: 1, TagName: tag}))

	// After publication the release page/API and the asset download are public.
	resp := MakeRequest(t, NewRequest(t, http.MethodGet, schedReleaseURL(release.ID)), http.StatusOK)
	published := DecodeJSON(t, resp, &api.Release{})
	assert.False(t, published.IsDraft)
	assert.Nil(t, published.ScheduledAt)

	MakeRequest(t, NewRequest(t, http.MethodGet, "/"+schedTestOwner+"/"+schedTestRepo+"/releases/tag/"+tag), http.StatusOK)
	MakeRequest(t, NewRequest(t, http.MethodGet, schedReleaseURL(release.ID)).AddTokenAuth(readerToken), http.StatusOK)

	dlResp := MakeRequest(t, NewRequest(t, http.MethodGet,
		"/"+schedTestOwner+"/"+schedTestRepo+"/releases/download/"+tag+"/sched-asset.txt"), http.StatusOK)
	assert.Contains(t, dlResp.Body.String(), "scheduled asset content")
}

// TestScheduledReleaseManualEarlyPublish covers an admin/maintainer publishing a
// future scheduled draft early; later task runs must not emit a second event.
func TestScheduledReleaseManualEarlyPublish(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	session := loginUser(t, schedTestOwner)
	token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeAll)
	hook := createReleaseWebhookForCounting(t, token)

	tag := "vsched-early-publish"
	release := createScheduledReleaseViaAPI(t, token, tag, time.Now().Add(2*time.Hour))
	require.True(t, release.IsDraft)
	MakeRequest(t, NewRequest(t, http.MethodGet, schedReleaseURL(release.ID)), http.StatusNotFound)

	// Manual early publish through the same edit path as the UI "Publish Release" button.
	req := NewRequestWithJSON(t, http.MethodPatch, schedReleaseURL(release.ID),
		map[string]any{"draft": false}).AddTokenAuth(token)
	resp := session.MakeRequest(t, req, http.StatusOK)
	published := DecodeJSON(t, resp, &api.Release{})
	assert.False(t, published.IsDraft)
	assert.Nil(t, published.ScheduledAt)

	// The manual transition already emitted the single publish fanout synchronously.
	assert.Equal(t, 1, countPublishActions(t, tag, 2))
	assert.Equal(t, 1, countReleaseHookTasks(t, hook.ID))

	// Two task executions after the early publish find no due scheduled row.
	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	assert.Equal(t, 1, countPublishActions(t, tag, 2))
	assert.Equal(t, 1, countReleaseHookTasks(t, hook.ID))

	rel := unittest.AssertExistsAndLoadBean(t, &repo_model.Release{ID: release.ID})
	assert.False(t, rel.IsDraft)
	assert.Equal(t, int64(0), int64(rel.ScheduledUnix))
	MakeRequest(t, NewRequest(t, http.MethodGet, schedReleaseURL(release.ID)), http.StatusOK)
}

// TestScheduledReleaseCancel verifies cancelling via the web action and via the API
// null value leaves the draft private and never published by the worker.
func TestScheduledReleaseCancel(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	session := loginUser(t, schedTestOwner)
	token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeAll)

	// Cancel through the web route used by the list-page "Cancel schedule" button.
	tagWeb := "vsched-cancel-web"
	releaseWeb := createScheduledReleaseViaAPI(t, token, tagWeb, time.Now().Add(3*time.Hour))

	cancelReq := NewRequestWithValues(t, http.MethodPost,
		"/"+schedTestOwner+"/"+schedTestRepo+"/releases/schedule/cancel",
		map[string]string{"id": strconv.FormatInt(releaseWeb.ID, 10)})
	cancelResp := session.MakeRequest(t, cancelReq, http.StatusOK)
	assert.NotEmpty(t, test.ParseJSONRedirect(cancelResp.Body.Bytes()))

	relWeb := unittest.AssertExistsAndLoadBean(t, &repo_model.Release{ID: releaseWeb.ID})
	assert.True(t, relWeb.IsDraft)
	assert.Equal(t, int64(0), int64(relWeb.ScheduledUnix))

	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	assert.Equal(t, 0, countPublishActions(t, tagWeb, 2))
	MakeRequest(t, NewRequest(t, http.MethodGet, "/"+schedTestOwner+"/"+schedTestRepo+"/releases/tag/"+tagWeb), http.StatusNotFound)

	// Cancel through the API using explicit null on scheduled_at.
	tagAPI := "vsched-cancel-api"
	releaseAPI := createScheduledReleaseViaAPI(t, token, tagAPI, time.Now().Add(4*time.Hour))
	patchReq := NewRequestWithJSON(t, http.MethodPatch, schedReleaseURL(releaseAPI.ID),
		map[string]any{"scheduled_at": nil}).AddTokenAuth(token)
	patchResp := MakeRequest(t, patchReq, http.StatusOK)
	cancelled := DecodeJSON(t, patchResp, &api.Release{})
	assert.True(t, cancelled.IsDraft)
	assert.Nil(t, cancelled.ScheduledAt)

	relAPI := unittest.AssertExistsAndLoadBean(t, &repo_model.Release{ID: releaseAPI.ID})
	assert.True(t, relAPI.IsDraft)
	assert.Equal(t, int64(0), int64(relAPI.ScheduledUnix))

	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	assert.Equal(t, 0, countPublishActions(t, tagAPI, 2))
}

// TestScheduledReleaseWebForm exercises the release edit form's "Schedule" button
// (the absolute unix field submitted by the date-time widget) and the no-JS text fallback.
func TestScheduledReleaseWebForm(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	session := loginUser(t, schedTestOwner)

	// A plain draft created through the web "Save Draft" path.
	draftTag := "vsched-web-form"
	createNewRelease(t, session, "/"+schedTestOwner+"/"+schedTestRepo, draftTag, draftTag, false, true)
	rel := unittest.AssertExistsAndLoadBean(t, &repo_model.Release{RepoID: 1, TagName: draftTag})
	require.True(t, rel.IsDraft)

	// Click "Schedule" on the edit page with an already-due unix time (the JS widget submits scheduled_unix).
	dueUnix := time.Now().Add(-time.Minute).Unix()
	editReq := NewRequestWithValues(t, http.MethodPost,
		"/"+schedTestOwner+"/"+schedTestRepo+"/releases/edit/"+draftTag,
		map[string]string{
			"title":          draftTag,
			"content":        "web scheduled",
			"schedule":       "1",
			"scheduled_unix": strconv.FormatInt(dueUnix, 10),
		})
	resp := session.MakeRequest(t, editReq, http.StatusOK)
	assert.NotEmpty(t, test.ParseJSONRedirect(resp.Body.Bytes()))

	rel = unittest.AssertExistsAndLoadBean(t, &repo_model.Release{ID: rel.ID})
	assert.True(t, rel.IsDraft)
	assert.Equal(t, timeutil.TimeStamp(dueUnix), rel.ScheduledUnix)
	assert.Equal(t, int64(2), rel.ScheduledByID)

	// The edit page renders the schedule widget and the Schedule button.
	editPage := session.MakeRequest(t, NewRequest(t, http.MethodGet,
		"/"+schedTestOwner+"/"+schedTestRepo+"/releases/edit/"+draftTag), http.StatusOK)
	assert.Contains(t, editPage.Body.String(), `id="release-scheduled-at"`)
	assert.Contains(t, editPage.Body.String(), `name="schedule"`)

	// The releases list shows the scheduled state and the cancel action for writers.
	listPage := session.MakeRequest(t, NewRequest(t, http.MethodGet,
		"/"+schedTestOwner+"/"+schedTestRepo+"/releases"), http.StatusOK)
	assert.Contains(t, listPage.Body.String(), "Scheduled for")
	assert.Contains(t, listPage.Body.String(), "/releases/schedule/cancel?id="+strconv.FormatInt(rel.ID, 10))

	// The task publishes the web-scheduled draft exactly once.
	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	require.NoError(t, release_service.PublishDueScheduledReleases(t.Context()))
	require.Eventually(t, func() bool {
		rel := unittest.AssertExistsAndLoadBean(t, &repo_model.Release{ID: rel.ID})
		return !rel.IsDraft && rel.ScheduledUnix == 0 && countPublishActions(t, draftTag, 2) == 1
	}, 5*time.Second, 20*time.Millisecond)
	assert.Equal(t, 1, countPublishActions(t, draftTag, 2))

	// The no-JS datetime-local text fallback is parsed in the UI location.
	textTag := "vsched-web-text"
	createNewRelease(t, session, "/"+schedTestOwner+"/"+schedTestRepo, textTag, textTag, false, true)
	textRel := unittest.AssertExistsAndLoadBean(t, &repo_model.Release{RepoID: 1, TagName: textTag})
	futureText := time.Now().Add(2 * time.Hour).Format("2006-01-02T15:04")
	textReq := NewRequestWithValues(t, http.MethodPost,
		"/"+schedTestOwner+"/"+schedTestRepo+"/releases/edit/"+textTag,
		map[string]string{
			"title":        textTag,
			"content":      "text schedule",
			"schedule":     "1",
			"scheduled_at": futureText,
		})
	session.MakeRequest(t, textReq, http.StatusOK)
	textRel = unittest.AssertExistsAndLoadBean(t, &repo_model.Release{ID: textRel.ID})
	assert.True(t, textRel.IsDraft)
	assert.InDelta(t, time.Now().Add(2*time.Hour).Unix(), int64(textRel.ScheduledUnix), 120)
}

// TestScheduledReleasePermission ensures only users with release write access can
// set a schedule; the API write middleware rejects unprivileged token users with 403.
func TestScheduledReleasePermission(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	// user4 has read-only access to user2/repo1 (see TestCreateReleasePaging).
	readerToken := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
	schedTime := time.Now().Add(2 * time.Hour)
	req := NewRequestWithJSON(t, http.MethodPost,
		fmt.Sprintf("/api/v1/repos/%s/%s/releases", schedTestOwner, schedTestRepo),
		&api.CreateReleaseOption{
			TagName:     "vsched-forbidden",
			Target:      "master",
			Title:       "forbidden",
			ScheduledAt: &schedTime,
		}).AddTokenAuth(readerToken)
	MakeRequest(t, req, http.StatusForbidden)

	_, err := repo_model.GetRelease(t.Context(), 1, "vsched-forbidden")
	assert.True(t, repo_model.IsErrReleaseNotExist(err))

	// Anonymous API call is rejected by the token requirement.
	anonReq := NewRequestWithJSON(t, http.MethodPost,
		fmt.Sprintf("/api/v1/repos/%s/%s/releases", schedTestOwner, schedTestRepo),
		&api.CreateReleaseOption{TagName: "vsched-anon", ScheduledAt: &schedTime})
	MakeRequest(t, anonReq, http.StatusUnauthorized)
}
