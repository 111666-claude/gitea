// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	"gitea.dev/modules/routepolicy"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/routers"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockRoutePolicy installs a parsed route policy for the duration of the test.
func mockRoutePolicy(t *testing.T, ruleText string) {
	t.Helper()
	policy, err := routepolicy.Parse(ruleText)
	require.NoError(t, err)
	reset := test.MockVariableValue(&setting.Service.RequireSignInViewRoutePolicy, policy)
	t.Cleanup(reset)
}

// rebuildRoutesWithSigninMode installs the mocked sign-in modes and rebuilds
// the route tree so gates that capture REQUIRE_SIGNIN_VIEW at registration time
// pick up the mocked mode. The mocks stay active until the subtest finishes.
func rebuildRoutesWithSigninMode(t *testing.T, strict, expensive bool) {
	t.Helper()
	resetStrict := test.MockVariableValue(&setting.Service.RequireSignInViewStrict, strict)
	resetExpensive := test.MockVariableValue(&setting.Service.BlockAnonymousAccessExpensive, expensive)
	resetRoutes := test.MockVariableValue(&testWebRoutes, routers.NormalRoutes())
	t.Cleanup(func() {
		resetRoutes()
		resetExpensive()
		resetStrict()
	})
}

func TestRequireSignInViewRoutePolicy(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	const loginRedirectIssues = "/user/login?redirect_to=%2Fuser2%2Frepo1%2Fissues"

	t.Run("EmptyPolicyKeepsLegacyBehavior", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()
		mockRoutePolicy(t, "")

		// Without the policy and without REQUIRE_SIGNIN_VIEW, public metadata is open.
		req := NewRequest(t, "GET", "/user2/repo1/issues")
		MakeRequest(t, req, http.StatusOK)

		// With strict mode but no policy rule, the legacy gate still redirects.
		rebuildRoutesWithSigninMode(t, true, false)
		req = NewRequest(t, "GET", "/user2/repo1")
		resp := MakeRequest(t, req, http.StatusSeeOther)
		assert.Equal(t, "/user/login?redirect_to=%2Fuser2%2Frepo1", resp.Header().Get("Location"))
	})

	t.Run("DenyRegisteredRouteCategoryByMethodAndEncoding", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()
		mockRoutePolicy(t, "GET /{username}/{reponame}/issues require-signin")
		rebuildRoutesWithSigninMode(t, false, false)

		// The registered issues category is protected for anonymous GET.
		req := NewRequest(t, "GET", "/user2/repo1/issues")
		resp := MakeRequest(t, req, http.StatusSeeOther)
		assert.Equal(t, loginRedirectIssues, resp.Header().Get("Location"))

		// HEAD shares the GET rule (HEAD is GET without a body).
		req = NewRequest(t, "HEAD", "/user2/repo1/issues")
		resp = MakeRequest(t, req, http.StatusSeeOther)
		assert.Contains(t, resp.Header().Get("Location"), "/user/login?redirect_to=")

		// Percent-encoding parameter segments still routes to the same registered
		// template, so the template-based rule cannot be bypassed by encoding.
		for _, encodedPath := range []string{
			"/user%32/repo1/issues",   // encoded owner "user2"
			"/user2/repo%31/issues",   // encoded repo "repo1"
			"/user%32/repo%31/issues", // both encoded
		} {
			req = NewRequest(t, "GET", encodedPath)
			resp = MakeRequest(t, req, http.StatusSeeOther)
			loc := resp.Header().Get("Location")
			assert.Contains(t, loc, "/user/login?redirect_to=", "encoded path %s must still be protected", encodedPath)
		}

		// An authenticated user is unaffected by the anonymous-only policy.
		session := loginUser(t, "user2")
		req = NewRequest(t, "GET", "/user2/repo1/issues")
		session.MakeRequest(t, req, http.StatusOK)
	})

	t.Run("AllowPublicMetadataUnderStrictAndPrivateRepoIsFinalGate", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()
		// Explicitly open the repo home category even though strict mode is on.
		mockRoutePolicy(t, "GET,HEAD /{username}/{reponame} allow")
		rebuildRoutesWithSigninMode(t, true, false)

		// Public repository metadata stays readable through the policy allow;
		// the repository permission check is still the final gate.
		req := NewRequest(t, "GET", "/user2/repo1")
		MakeRequest(t, req, http.StatusOK)

		req = NewRequest(t, "HEAD", "/user2/repo1")
		MakeRequest(t, req, http.StatusOK)

		// The private repository is hidden (404) for anonymous despite the allow rule.
		req = NewRequest(t, "GET", "/user2/repo2")
		MakeRequest(t, req, http.StatusNotFound)
	})

	t.Run("APIRoutePolicyMethodAndCategoryGranularity", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()
		mockRoutePolicy(t, "GET /api/v1/repos/{username}/{reponame} allow")
		rebuildRoutesWithSigninMode(t, true, false)

		// The allowed GET metadata endpoint is reachable for a public repo.
		req := NewRequest(t, "GET", "/api/v1/repos/user2/repo1")
		resp := MakeRequest(t, req, http.StatusOK)
		assert.Contains(t, resp.Body.String(), `"name":"repo1"`)

		// Private repo permission checks still reject anonymous access.
		req = NewRequest(t, "GET", "/api/v1/repos/user2/repo2")
		MakeRequest(t, req, http.StatusNotFound)

		// A different method on the same registered category is not covered by
		// the GET allow rule, so the legacy strict API gate still applies.
		req = NewRequest(t, "PATCH", "/api/v1/repos/user2/repo1")
		resp = MakeRequest(t, req, http.StatusForbidden)
		assert.Contains(t, resp.Body.String(), "Only signed in user is allowed to call APIs")

		// The rule is category-scoped: a child category with more segments is
		// not opened by the repo-home rule and stays behind the strict gate.
		req = NewRequest(t, "GET", "/api/v1/repos/user2/repo1/issues")
		MakeRequest(t, req, http.StatusForbidden)
	})

	t.Run("DenyAPIRouteWhenLegacyModeIsOpen", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()
		// In the default (non-strict, non-expensive) mode the API is open to
		// anonymous subject to repo permissions; an explicit deny rule closes
		// the configured API category.
		mockRoutePolicy(t, "GET /api/v1/repos/{username}/{reponame}/issues require-signin")
		rebuildRoutesWithSigninMode(t, false, false)

		req := NewRequest(t, "GET", "/api/v1/repos/user2/repo1/issues")
		MakeRequest(t, req, http.StatusForbidden)

		// The sibling metadata category without a matching rule keeps legacy access.
		req = NewRequest(t, "GET", "/api/v1/repos/user2/repo1")
		MakeRequest(t, req, http.StatusOK)
	})

	t.Run("AllowRuleOverridesBuiltinExpensiveList", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()
		// In "expensive" mode the built-in list redirects the code browse path;
		// an explicit policy allow for that registered category is the admin's
		// decision and takes precedence over the legacy hardcoded list.
		mockRoutePolicy(t, "GET /{username}/{reponame}/src/ allow")
		rebuildRoutesWithSigninMode(t, false, true)

		req := NewRequest(t, "GET", "/user2/repo1/src/branch/master")
		MakeRequest(t, req, http.StatusOK)

		// A category not covered by the allow rule still follows the legacy
		// expensive protection (commits list is in the built-in list).
		req = NewRequest(t, "GET", "/user2/repo1/commits/branch/master")
		MakeRequest(t, req, http.StatusSeeOther)
	})
}
