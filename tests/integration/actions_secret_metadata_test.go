// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	secret_module "gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestActionsSecretMetadataUpdate(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
	require.NoError(t, db.DeleteAllRecords("audit_event"))

	ownerSession := loginUser(t, "user2")
	adminSession := loginUser(t, "user1")
	outsiderSession := loginUser(t, "user10") // not an org3 member and not a repo1 collaborator

	for _, scope := range []struct {
		name            string
		link            string
		session         *TestSession
		deniedSession   *TestSession
		auditAction     audit_model.Action
		auditScopeType  audit_model.ScopeType
		auditScopeID    int64
		ownerID, repoID int64
	}{
		{
			name:           "Repo",
			link:           "/user2/repo1/settings/actions/secrets",
			session:        ownerSession,
			deniedSession:  outsiderSession,
			auditAction:    audit_model.RepositorySecretUpdate,
			auditScopeType: audit_model.ScopeRepository,
			auditScopeID:   1,
			repoID:         1,
		},
		{
			name:           "Org",
			link:           "/org/org3/settings/actions/secrets",
			session:        adminSession,
			deniedSession:  outsiderSession,
			auditAction:    audit_model.OrganizationSecretUpdate,
			auditScopeType: audit_model.ScopeOrganization,
			auditScopeID:   3,
			ownerID:        3,
		},
	} {
		t.Run(scope.name, func(t *testing.T) {
			create := func(name string) *secret_model.Secret {
				scope.session.MakeRequest(t, NewRequestWithValues(t, "POST", scope.link, map[string]string{
					"name": name,
					"data": "top-secret-value",
				}), http.StatusOK)
				return unittest.AssertExistsAndLoadBean(t, &secret_model.Secret{Name: name, OwnerID: scope.ownerID, RepoID: scope.repoID})
			}

			metadataURL := func(s *secret_model.Secret) string {
				return fmt.Sprintf("%s/%d/metadata", scope.link, s.ID)
			}

			t.Run("RenameAndDescribeKeepsValue", func(t *testing.T) {
				secret := create("OLD_NAME")
				encryptedBefore := secret.Data

				resp := scope.session.MakeRequest(t, NewRequestWithValues(t, "POST", metadataURL(secret), map[string]string{
					"name":        "new_name",
					"description": "rotated credential",
				}), http.StatusOK)
				assert.Equal(t, scope.link, test.RedirectURL(resp))

				updated := unittest.AssertExistsAndLoadBean(t, &secret_model.Secret{ID: secret.ID})
				assert.Equal(t, "NEW_NAME", updated.Name)
				assert.Equal(t, "rotated credential", updated.Description)
				assert.Equal(t, encryptedBefore, updated.Data, "metadata update must not rewrite the ciphertext")
				unittest.AssertNotExistsBean(t, &secret_model.Secret{ID: secret.ID, Name: "OLD_NAME"})

				event := unittest.AssertExistsAndLoadBean(t, &audit_model.Event{Action: scope.auditAction, ScopeType: scope.auditScopeType, ScopeID: scope.auditScopeID})
				assert.Equal(t, "NEW_NAME", audit_model.DecodeMetadata(event.Metadata)["secret"])
				assert.NotContains(t, event.Metadata, "top-secret-value", "audit log must not contain the secret value")
				assert.NotContains(t, event.Message, "top-secret-value")

				// the edit modal has name/description fields but no value field, so the ciphertext cannot be re-submitted
				page := NewHTMLParser(t, scope.session.MakeRequest(t, NewRequest(t, "GET", scope.link), http.StatusOK).Body)
				AssertHTMLElement(t, page, "#edit-secret-modal", 1)
				AssertHTMLElement(t, page, "#edit-secret-modal input[name='name']", 1)
				AssertHTMLElement(t, page, "#edit-secret-modal textarea[name='description']", 1)
				AssertHTMLElement(t, page, "#edit-secret-modal textarea[name='data']", 0)
				editButton := page.Find("button[data-modal='#edit-secret-modal']").First()
				assert.Contains(t, editButton.AttrOr("data-modal-form.url", ""), "/metadata")
			})

			t.Run("RejectsNameConflict", func(t *testing.T) {
				first := create("KEEP_ME")
				second := create("COLLIDING")

				scope.session.MakeRequest(t, NewRequestWithValues(t, "POST", metadataURL(second), map[string]string{
					"name": "keep_me",
				}), http.StatusConflict)

				unchanged := unittest.AssertExistsAndLoadBean(t, &secret_model.Secret{ID: second.ID})
				assert.Equal(t, "COLLIDING", unchanged.Name)
				assert.Equal(t, "top-secret-value", decryptSecretValue(t, unchanged.Data))
				unittest.AssertExistsAndLoadBean(t, &secret_model.Secret{ID: first.ID, Name: "KEEP_ME"})
			})

			t.Run("RejectsInvalidAndOverlongName", func(t *testing.T) {
				secret := create("VALID")
				scope.session.MakeRequest(t, NewRequestWithValues(t, "POST", metadataURL(secret), map[string]string{
					"name": "1BAD",
				}), http.StatusBadRequest)
				scope.session.MakeRequest(t, NewRequestWithValues(t, "POST", metadataURL(secret), map[string]string{
					"name": strings.Repeat("A", 256),
				}), http.StatusBadRequest)
				assert.Equal(t, "VALID", unittest.AssertExistsAndLoadBean(t, &secret_model.Secret{ID: secret.ID}).Name)
			})

			t.Run("DescriptionOnlyUpdateKeepsNameAndValue", func(t *testing.T) {
				secret := create("DESC_ONLY")
				encryptedBefore := secret.Data
				scope.session.MakeRequest(t, NewRequestWithValues(t, "POST", metadataURL(secret), map[string]string{
					"name":        "desc_only",
					"description": "just a new note",
				}), http.StatusOK)
				stored := unittest.AssertExistsAndLoadBean(t, &secret_model.Secret{ID: secret.ID})
				assert.Equal(t, "DESC_ONLY", stored.Name)
				assert.Equal(t, encryptedBefore, stored.Data)
				assert.Equal(t, "just a new note", stored.Description)
			})

			t.Run("DeniedFromOtherScope", func(t *testing.T) {
				secret := create("SCOPED")
				scope.deniedSession.MakeRequest(t, NewRequestWithValues(t, "POST", metadataURL(secret), map[string]string{
					"name": "HIJACKED",
				}), http.StatusNotFound)
				assert.Equal(t, "SCOPED", unittest.AssertExistsAndLoadBean(t, &secret_model.Secret{ID: secret.ID}).Name)
			})

			t.Run("UnknownIDIsNotFound", func(t *testing.T) {
				scope.session.MakeRequest(t, NewRequestWithValues(t, "POST", scope.link+"/99999999/metadata", map[string]string{
					"name": "GHOST",
				}), http.StatusNotFound)
			})
		})
	}
}

func decryptSecretValue(t *testing.T, encrypted string) string {
	t.Helper()
	value, err := secret_module.DecryptSecret(setting.SecretKey, encrypted)
	require.NoError(t, err)
	return value
}

func TestActionsSecretRenameRuntimeInjection(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		session := loginUser(t, "user2")
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
		apiRepo := createActionsTestRepo(t, token, "secret-rename-runtime", false)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: apiRepo.ID})

		runner := newMockRunner()
		runner.registerAsRepoRunner(t, repo.OwnerName, repo.Name, "mock-secret-rename", []string{"ubuntu-latest"}, false)

		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		createRepoWorkflowFile(t, user2, token, repo, ".gitea/workflows/rename.yml", `name: secret-rename
on:
  push:
  workflow_dispatch:
jobs:
  job1:
    runs-on: ubuntu-latest
    steps:
      - run: echo renamed
`)

		// first run (triggered by the push): the task receives the secret under its original name
		MakeRequest(t, NewRequestWithJSON(t, "PUT",
			fmt.Sprintf("/api/v1/repos/%s/%s/actions/secrets/runtime_token", repo.OwnerName, repo.Name),
			map[string]string{"data": "rotate-me-please"}).AddTokenAuth(token), http.StatusCreated)

		taskBefore := runner.fetchTask(t)
		assert.Equal(t, "rotate-me-please", taskBefore.Secrets["RUNTIME_TOKEN"])
		_, absent := taskBefore.Secrets["RENAMED_TOKEN"]
		assert.False(t, absent)
		runner.execTask(t, taskBefore, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})

		// rename through the metadata-only endpoint; the encrypted value is not touched
		secret := unittest.AssertExistsAndLoadBean(t, &secret_model.Secret{RepoID: repo.ID, Name: "RUNTIME_TOKEN"})
		session.MakeRequest(t, NewRequestWithValues(t, "POST",
			fmt.Sprintf("/%s/%s/settings/actions/secrets/%d/metadata", repo.OwnerName, repo.Name, secret.ID),
			map[string]string{"name": "renamed_token"}), http.StatusOK)

		// a second run, dispatched after the rename, picks up the new name
		MakeRequest(t, NewRequestWithJSON(t, "POST",
			fmt.Sprintf("/api/v1/repos/%s/%s/actions/workflows/rename.yml/dispatches", repo.OwnerName, repo.Name),
			map[string]string{"ref": repo.DefaultBranch}).AddTokenAuth(token), http.StatusNoContent)

		// second run: the same value is injected under the new name only
		taskAfter := runner.fetchTask(t)
		assert.Equal(t, "rotate-me-please", taskAfter.Secrets["RENAMED_TOKEN"])
		_, absent = taskAfter.Secrets["RUNTIME_TOKEN"]
		assert.False(t, absent)
		runner.execTask(t, taskAfter, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})
	})
}
