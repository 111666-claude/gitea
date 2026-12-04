// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gitea.dev/modules/json"

	"github.com/golang-jwt/jwt/v5"
	"github.com/markbates/goth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type gpgClaimTestIdP struct {
	server  *httptest.Server
	signKey *rsa.PrivateKey
	badKey  *rsa.PrivateKey
	kid     string
}

func newGPGClaimTestIdP(t *testing.T) *gpgClaimTestIdP {
	t.Helper()
	signKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	badKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	idp := &gpgClaimTestIdP{signKey: signKey, badKey: badKey, kid: "test-kid-1"}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 idp.server.URL,
			"jwks_uri":               idp.server.URL + "/jwks",
			"authorization_endpoint": idp.server.URL + "/authorize",
			"token_endpoint":         idp.server.URL + "/token",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{rsaJWK(idp.kid, &signKey.PublicKey)},
		})
	})

	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func rsaJWK(kid string, pub *rsa.PublicKey) map[string]string {
	return map[string]string{
		"kty": "RSA",
		"kid": kid,
		"alg": "RS256",
		"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
}

func (idp *gpgClaimTestIdP) source() *Source {
	return &Source{
		Provider:                      "openidConnect",
		ClientID:                      "test-client-id",
		OpenIDConnectAutoDiscoveryURL: idp.server.URL + "/.well-known/openid-configuration",
		GPGPublicKeyClaimName:         "gpg_keys",
	}
}

func (idp *gpgClaimTestIdP) mint(t *testing.T, key *rsa.PrivateKey, kid, iss, aud, sub string, extra jwt.MapClaims) string {
	t.Helper()
	now := time.Now()
	claims := jwt.MapClaims{
		"iss": iss,
		"aud": aud,
		"sub": sub,
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
	maps.Copy(claims, extra)
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = kid
	signed, err := token.SignedString(key)
	require.NoError(t, err)
	return signed
}

func TestVerifiedGPGKeyClaim(t *testing.T) {
	ctx := t.Context()

	t.Run("ValidArrayClaim", func(t *testing.T) {
		idp := newGPGClaimTestIdP(t)
		token := idp.mint(t, idp.signKey, idp.kid, idp.server.URL, "test-client-id", "user-1", jwt.MapClaims{
			"gpg_keys": []any{"KEY-ONE", "KEY-TWO"},
		})
		keys, err := idp.source().VerifiedGPGKeyClaim(ctx, &goth.User{IDToken: token, UserID: "user-1"})
		require.NoError(t, err)
		assert.Equal(t, []string{"KEY-ONE", "KEY-TWO"}, keys)
	})

	t.Run("ValidSingleStringWithMultipleBlocks", func(t *testing.T) {
		idp := newGPGClaimTestIdP(t)
		block1 := "-----BEGIN PGP PUBLIC KEY BLOCK-----\nAAA\n-----END PGP PUBLIC KEY BLOCK-----"
		block2 := "-----BEGIN PGP PUBLIC KEY BLOCK-----\nBBB\n-----END PGP PUBLIC KEY BLOCK-----"
		token := idp.mint(t, idp.signKey, idp.kid, idp.server.URL, "test-client-id", "user-1", jwt.MapClaims{
			"gpg_keys": block1 + "\n" + block2,
		})
		keys, err := idp.source().VerifiedGPGKeyClaim(ctx, &goth.User{IDToken: token, UserID: "user-1"})
		require.NoError(t, err)
		assert.Equal(t, []string{block1, block2}, keys)
	})

	t.Run("MissingClaimRevokes", func(t *testing.T) {
		idp := newGPGClaimTestIdP(t)
		token := idp.mint(t, idp.signKey, idp.kid, idp.server.URL, "test-client-id", "user-1", nil)
		keys, err := idp.source().VerifiedGPGKeyClaim(ctx, &goth.User{IDToken: token, UserID: "user-1"})
		require.NoError(t, err)
		assert.Empty(t, keys)
	})

	t.Run("WrongSignatureRejected", func(t *testing.T) {
		idp := newGPGClaimTestIdP(t)
		// Signed by a key whose public half is not the published JWKS key, but with the
		// published kid so key selection succeeds and the signature check must fail.
		token := idp.mint(t, idp.badKey, idp.kid, idp.server.URL, "test-client-id", "user-1", jwt.MapClaims{
			"gpg_keys": []any{"SHOULD-NOT-APPLY"},
		})
		keys, err := idp.source().VerifiedGPGKeyClaim(ctx, &goth.User{IDToken: token, UserID: "user-1"})
		require.Error(t, err)
		assert.Nil(t, keys)
		assert.Contains(t, err.Error(), "verify OIDC ID token signature")
	})

	t.Run("UnknownSigningKidRejected", func(t *testing.T) {
		idp := newGPGClaimTestIdP(t)
		token := idp.mint(t, idp.badKey, "rotated-kid", idp.server.URL, "test-client-id", "user-1", nil)
		keys, err := idp.source().VerifiedGPGKeyClaim(ctx, &goth.User{IDToken: token, UserID: "user-1"})
		require.Error(t, err)
		assert.Nil(t, keys)
		assert.Contains(t, err.Error(), "not published in the IdP JWKS")
	})

	t.Run("IssuerMismatchRejected", func(t *testing.T) {
		idp := newGPGClaimTestIdP(t)
		token := idp.mint(t, idp.signKey, idp.kid, "https://idp.example.com", "test-client-id", "user-1", nil)
		_, err := idp.source().VerifiedGPGKeyClaim(ctx, &goth.User{IDToken: token, UserID: "user-1"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "issuer mismatch")
	})

	t.Run("SubjectMismatchRejected", func(t *testing.T) {
		idp := newGPGClaimTestIdP(t)
		token := idp.mint(t, idp.signKey, idp.kid, idp.server.URL, "test-client-id", "subject-in-token", nil)
		_, err := idp.source().VerifiedGPGKeyClaim(ctx, &goth.User{IDToken: token, UserID: "account-looked-up-by-other-sub"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not match the authenticated external user")
	})

	t.Run("AudienceMismatchRejected", func(t *testing.T) {
		idp := newGPGClaimTestIdP(t)
		token := idp.mint(t, idp.signKey, idp.kid, idp.server.URL, "other-client-id", "user-1", nil)
		_, err := idp.source().VerifiedGPGKeyClaim(ctx, &goth.User{IDToken: token, UserID: "user-1"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "verify OIDC ID token signature")
	})

	t.Run("MalformedClaimTypeRejected", func(t *testing.T) {
		idp := newGPGClaimTestIdP(t)
		token := idp.mint(t, idp.signKey, idp.kid, idp.server.URL, "test-client-id", "user-1", jwt.MapClaims{
			"gpg_keys": 42,
		})
		_, err := idp.source().VerifiedGPGKeyClaim(ctx, &goth.User{IDToken: token, UserID: "user-1"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid GPG key claim value type")
	})

	t.Run("DisabledMappingIsNoop", func(t *testing.T) {
		source := &Source{Provider: "openidConnect"}
		keys, err := source.VerifiedGPGKeyClaim(ctx, &goth.User{})
		require.NoError(t, err)
		assert.Nil(t, keys)
	})

	t.Run("MissingIDTokenRejected", func(t *testing.T) {
		idp := newGPGClaimTestIdP(t)
		_, err := idp.source().VerifiedGPGKeyClaim(ctx, &goth.User{UserID: "user-1"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ID token is missing")
	})

	t.Run("MissingDiscoveryURLRejected", func(t *testing.T) {
		source := &Source{Provider: "github", GPGPublicKeyClaimName: "gpg_keys"}
		_, err := source.VerifiedGPGKeyClaim(ctx, &goth.User{IDToken: "x.y.z"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "discovery URL")
	})
}
