// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"net/http"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/reqctx"
	"gitea.dev/modules/routepolicy"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/web/middleware"

	"github.com/go-chi/chi/v5"
)

// AnonymousRoutePolicyDecision evaluates the configured route policy for the
// request against the registered chi route pattern (not the raw URL).
func AnonymousRoutePolicyDecision(req *http.Request) routepolicy.Decision {
	policy := setting.Service.RequireSignInViewRoutePolicy
	if policy == nil {
		return routepolicy.DecisionDefault
	}
	reqCtx := reqctx.FromContext(req.Context())
	routePattern := chi.RouteContext(reqCtx).RoutePattern()
	return policy.Decide(req.Method, routePattern)
}

// IsAnonymousRequest reports whether the request carries no signed-in user.
func IsAnonymousRequest(req *http.Request) bool {
	reqCtx := reqctx.FromContext(req.Context())
	_, signed := reqCtx.GetData()[middleware.ContextDataKeySignedUser].(*user_model.User)
	return !signed
}

// RoutePolicyGuard enforces explicit "require-signin" policy rules for
// anonymous web requests. Explicit "allow" rules are honored by the auth
// gates, which can override the strict REQUIRE_SIGNIN_VIEW gate; routes
// without a matching rule keep the legacy behavior.
func RoutePolicyGuard() func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if IsAnonymousRequest(req) && AnonymousRoutePolicyDecision(req) == routepolicy.DecisionRequireSignIn {
				http.Redirect(w, req, middleware.RedirectLinkUserLogin(req), http.StatusSeeOther)
				return
			}
			next.ServeHTTP(w, req)
		})
	}
}
