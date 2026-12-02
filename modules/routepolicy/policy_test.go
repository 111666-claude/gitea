// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package routepolicy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePolicy(t *testing.T) {
	text := strings.Join([]string{
		"# public metadata stays readable even with strict sign-in view",
		"GET,HEAD /{username}/{reponame} allow",
		"GET /api/v1/repos/{owner}/{repo} allow",
		"|",
		"GET /{username}/{reponame}/issues require-signin",
		"POST /{username}/{reponame}/issues deny",
		"GET /{username}/{reponame}/commits/ require-signin",
		"/{username}/{reponame}/graph deny",
		"* /{username}/{reponame}/archive/* require-signin",
	}, "\n")
	policy, err := Parse(text)
	require.NoError(t, err)
	require.Len(t, policy.Rules(), 7)

	_, hasGet := policy.Rules()[0].Methods[http.MethodGet]
	_, hasHead := policy.Rules()[0].Methods[http.MethodHead]
	assert.True(t, hasGet && hasHead)
	assert.Empty(t, policy.Rules()[6].Methods)                     // "*" means all methods
	assert.Equal(t, ActionRequireSignIn, policy.Rules()[3].Action) // "deny" alias
	assert.True(t, policy.Rules()[4].subtree)                      // trailing slash category
	assert.True(t, policy.Rules()[6].subtree)                      // trailing /* category
}

func TestParsePolicyEmpty(t *testing.T) {
	policy, err := Parse("   \n  |  \n")
	require.NoError(t, err)
	assert.True(t, policy.Empty())
	assert.Equal(t, DecisionDefault, policy.Decide(http.MethodGet, "/anything"))

	var nilPolicy *Policy
	assert.True(t, nilPolicy.Empty())
	assert.Equal(t, DecisionDefault, nilPolicy.Decide(http.MethodGet, "/anything"))
}

func TestParsePolicyInvalid(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"too few fields", "GET", "expected"},
		{"unknown action", "GET /{x} block", "invalid action"},
		{"bad method", "GET,FOO /{x} allow", "unsupported HTTP method"},
		{"wildcard mixed with methods", "GET,* /{x} allow", "unsupported HTTP method"},
		{"route without leading slash", "{x} allow", "missing route pattern"},
		{"action token is a method", "allow /{x} GET", "invalid action"},
		{"malformed param", "GET /{x allow", "malformed parameter"},
		{"query in route", "GET /{x}?a=1 allow", "query string"},
		{"empty segment", "GET /{x}//y allow", "empty segment"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse(c.text)
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}
}

func TestPolicyDecideByMethodAndRegisteredPattern(t *testing.T) {
	policy, err := Parse(strings.Join([]string{
		"GET,HEAD /{username}/{reponame} allow",
		"GET /{username}/{reponame}/issues require-signin",
		"POST /{username}/{reponame}/issues require-signin",
		"GET /api/v1/repos/{owner}/{repo} allow",
		"GET /{username}/{reponame}/commits/ require-signin",
	}, "\n"))
	require.NoError(t, err)

	cases := []struct {
		method  string
		pattern string // chi RoutePattern(), i.e. the registered template
		want    Decision
	}{
		// repo home category: rule uses the same param names as the registration
		{http.MethodGet, "/{username}/{reponame}", DecisionAllow},
		{http.MethodHead, "/{username}/{reponame}", DecisionAllow},
		// HEAD on a GET-only protected category is covered by the GET rule
		{http.MethodHead, "/{username}/{reponame}/{type:issues}", DecisionRequireSignIn},
		// the human-written "/issues" rule matches the registered {type:issues} template
		{http.MethodGet, "/{username}/{reponame}/{type:issues}", DecisionRequireSignIn},
		// ...but not the sibling {type:pulls} registration
		{http.MethodGet, "/{username}/{reponame}/{type:pulls}", DecisionDefault},
		// method dimension on the same category
		{http.MethodPost, "/{username}/{reponame}/{type:issues}", DecisionRequireSignIn},
		{http.MethodDelete, "/{username}/{reponame}/{type:issues}", DecisionDefault},
		// API route pattern includes the mount prefix
		{http.MethodGet, "/api/v1/repos/{owner}/{repo}", DecisionAllow},
		{http.MethodPatch, "/api/v1/repos/{owner}/{repo}", DecisionDefault},
		// subtree rule covers every registered route under /commits/
		{http.MethodGet, "/{username}/{reponame}/commits/branch/*", DecisionRequireSignIn},
		{http.MethodGet, "/{username}/{reponame}/commits/commit/{sha:([a-f0-9]{7,64}$)}", DecisionRequireSignIn},
		// unrelated routes keep legacy behavior
		{http.MethodGet, "/{username}/{reponame}/raw/branch/master/README.md", DecisionDefault},
		{http.MethodGet, "/user/login", DecisionDefault},
		{http.MethodGet, "/api/v1/version", DecisionDefault},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.pattern, func(t *testing.T) {
			assert.Equal(t, c.want, policy.Decide(c.method, c.pattern))
		})
	}
}

func TestPolicyFirstMatchWins(t *testing.T) {
	policy, err := Parse(strings.Join([]string{
		"GET /{username}/{reponame}/issues/ require-signin",
		"GET /{username}/{reponame}/issues/{index} allow",
	}, "\n"))
	require.NoError(t, err)
	// The subtree rule is first and covers the issue detail category.
	assert.Equal(t, DecisionRequireSignIn, policy.Decide(http.MethodGet, "/{username}/{reponame}/issues/{index}"))

	policy, err = Parse(strings.Join([]string{
		"GET /{username}/{reponame}/issues/{index} allow",
		"GET /{username}/{reponame}/issues/ require-signin",
	}, "\n"))
	require.NoError(t, err)
	// The exact rule first wins for the detail route.
	assert.Equal(t, DecisionAllow, policy.Decide(http.MethodGet, "/{username}/{reponame}/issues/{index}"))
	// The list route only matches the subtree rule.
	assert.Equal(t, DecisionRequireSignIn, policy.Decide(http.MethodGet, "/{username}/{reponame}/{type:issues}"))
}

// TestPolicyTemplatePrecision ensures rules match registered route templates
// by category, never concrete-looking static paths of other routes.
func TestPolicyTemplatePrecision(t *testing.T) {
	policy, err := Parse("GET /{username}/{reponame} allow")
	require.NoError(t, err)
	assert.Equal(t, DecisionAllow, policy.Decide(http.MethodGet, "/{username}/{reponame}"))
	// Static registered routes with the same number of segments are different categories.
	assert.Equal(t, DecisionDefault, policy.Decide(http.MethodGet, "/user/login"))
	assert.Equal(t, DecisionDefault, policy.Decide(http.MethodGet, "/user/logout"))
	// A constrained parameter must agree on its literal constraint.
	issuesOnly, err := Parse("GET /{username}/{reponame}/{type:issues} require-signin")
	require.NoError(t, err)
	assert.Equal(t, DecisionRequireSignIn, issuesOnly.Decide(http.MethodGet, "/{username}/{reponame}/{type:issues}"))
	assert.Equal(t, DecisionDefault, issuesOnly.Decide(http.MethodGet, "/{username}/{reponame}/{type:pulls}"))
}

// TestPolicyUsesRegisteredPatternNotURL demonstrates the encoding guarantee:
// the engine only receives the routed template, so percent-encoding in the
// request URL cannot change the decision. The encoded request would still be
// routed to the same registered pattern by chi.
func TestPolicyEncodingIndependent(t *testing.T) {
	policy, err := Parse("GET /{username}/{reponame}/issues require-signin")
	require.NoError(t, err)

	registeredPattern := "/{username}/{reponame}/{type:issues}"
	assert.Equal(t, DecisionRequireSignIn, policy.Decide(http.MethodGet, registeredPattern))
	// The raw encoded URL never reaches the engine; even if a caller mistakenly
	// passed an encoded path it would simply not match a template category
	// (fail-closed at the guard because routing itself selects the template).
	assert.Equal(t, DecisionDefault, policy.Decide(http.MethodGet, "/user%32/repo1/%69ssues"))
}
