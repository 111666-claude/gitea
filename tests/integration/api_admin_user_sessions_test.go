// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/tests"
)

func TestAPIAdminDeleteUserSessions(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	// user2's API token is created before the revocation and must stay valid
	user2Token := getUserToken(t, "user2", auth_model.AccessTokenScopeAll)
	adminToken := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)

	user2Session := loginUser(t, "user2")
	user4Session := loginUser(t, "user4")

	// both web sessions work before the revocation
	user2Session.MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusOK)
	user4Session.MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusOK)

	// a non-admin cannot revoke sessions
	MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/admin/users/user4/sessions").AddTokenAuth(user2Token), http.StatusForbidden)
	// an unknown user is a clear 404
	MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/admin/users/no-such-user/sessions").AddTokenAuth(adminToken), http.StatusNotFound)

	MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/admin/users/user2/sessions").AddTokenAuth(adminToken), http.StatusNoContent)
	// revoking again is idempotent
	MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/admin/users/user2/sessions").AddTokenAuth(adminToken), http.StatusNoContent)

	// user2's web session is invalid on the next request, user4's is not
	user2Session.MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusSeeOther)
	user4Session.MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusOK)
	// user2's API token is unaffected
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(user2Token), http.StatusOK)
}
