// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2

import (
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newVerifySource(idp *claimMockIdP) *Source {
	return &Source{
		ClientID:                      idp.clientID,
		OpenIDConnectAutoDiscoveryURL: idp.discoveryURL(),
		ConfigBase: auth_model.ConfigBase{AuthSource: &auth_model.Source{
			ID:   414999,
			Type: auth_model.OAuth2,
			Name: "verify-test-source",
		}},
	}
}

func TestVerifyRefreshedIDToken(t *testing.T) {
	t.Run("valid signed token with matching issuer and audience", func(t *testing.T) {
		idp := newClaimMockIdP(t)
		source := newVerifySource(idp)

		idToken, err := idp.signIDToken(idp.claims())
		require.NoError(t, err)

		claims, err := verifyRefreshedIDToken(t.Context(), source, idToken)
		require.NoError(t, err)
		assert.Equal(t, idp.sub, claims["sub"])
		assert.ElementsMatch(t, []any{"admins", "developers"}, claims["groups"])

		_, jwksRequests := idp.requestCounts()
		assert.GreaterOrEqual(t, jwksRequests, 1, "JWKS must be fetched to verify the signature")
	})

	t.Run("signature from an unknown key is rejected", func(t *testing.T) {
		idp := newClaimMockIdP(t)
		idp.signKey = idp.keyB
		source := newVerifySource(idp)

		idToken, err := idp.signIDToken(idp.claims())
		require.NoError(t, err)

		_, err = verifyRefreshedIDToken(t.Context(), source, idToken)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "signature")
	})

	t.Run("issuer mismatch is rejected", func(t *testing.T) {
		idp := newClaimMockIdP(t)
		idp.discoveryIssuer = "https://idp.example.com" // discovery advertises a different issuer than the token
		source := newVerifySource(idp)

		idToken, err := idp.signIDToken(idp.claims())
		require.NoError(t, err)

		_, err = verifyRefreshedIDToken(t.Context(), source, idToken)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "issuer")
	})

	t.Run("audience mismatch is rejected", func(t *testing.T) {
		idp := newClaimMockIdP(t)
		idp.tokenAudience = "some-other-client"
		source := newVerifySource(idp)

		idToken, err := idp.signIDToken(idp.claims())
		require.NoError(t, err)

		_, err = verifyRefreshedIDToken(t.Context(), source, idToken)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "audience")
	})

	t.Run("expired token is rejected", func(t *testing.T) {
		idp := newClaimMockIdP(t)
		idp.tokenExpiry = time.Now().Add(-time.Hour)
		source := newVerifySource(idp)

		idToken, err := idp.signIDToken(idp.claims())
		require.NoError(t, err)

		_, err = verifyRefreshedIDToken(t.Context(), source, idToken)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expired")
	})

	t.Run("missing discovery URL is rejected", func(t *testing.T) {
		source := &Source{ClientID: "client", ConfigBase: auth_model.ConfigBase{AuthSource: &auth_model.Source{Name: "no-discovery"}}}
		_, err := verifyRefreshedIDToken(t.Context(), source, "any.token.value")
		require.Error(t, err)
	})
}
