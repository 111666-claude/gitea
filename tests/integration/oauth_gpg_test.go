// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	asymkey_model "gitea.dev/models/asymkey"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	"gitea.dev/services/auth/source/oauth2"
	"gitea.dev/tests"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/markbates/goth"
	"github.com/markbates/goth/gothic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oidcGPGMockIdP is a minimal OIDC provider: discovery document, JWKS with one RSA signing
// key and a second key used to mint tokens with an invalid signature.
type oidcGPGMockIdP struct {
	server  *httptest.Server
	signKey *rsa.PrivateKey
	badKey  *rsa.PrivateKey
	kid     string
}

func createOIDCGPGMockIdP(t *testing.T) *oidcGPGMockIdP {
	t.Helper()
	signKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	badKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	idp := &oidcGPGMockIdP{signKey: signKey, badKey: badKey, kid: "oidc-gpg-kid"}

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
			"keys": []map[string]string{
				{
					"kty": "RSA", "kid": idp.kid, "alg": "RS256", "use": "sig",
					"n": base64.RawURLEncoding.EncodeToString(signKey.PublicKey.N.Bytes()),
					"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(signKey.PublicKey.E)).Bytes()),
				},
			},
		})
	})
	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func (idp *oidcGPGMockIdP) mintToken(t *testing.T, key *rsa.PrivateKey, kid, subject string, claims jwt.MapClaims) string {
	t.Helper()
	now := time.Now()
	base := jwt.MapClaims{
		"iss": idp.server.URL,
		"aud": "gpg-test-client",
		"sub": subject,
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
	maps.Copy(base, claims)
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, base)
	token.Header["kid"] = kid
	signed, err := token.SignedString(key)
	require.NoError(t, err)
	return signed
}

func generateOIDCGPGKey(t *testing.T, name, email string) (keyID, armored string) {
	t.Helper()
	entity, err := openpgp.NewEntity(name, "", email, &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	require.NoError(t, err)
	var content strings.Builder
	writer, err := armor.Encode(&content, openpgp.PublicKeyType, nil)
	require.NoError(t, err)
	require.NoError(t, entity.Serialize(writer))
	require.NoError(t, writer.Close())
	return entity.PrimaryKey.KeyIdString(), content.String()
}

func oidcGPGManagedKeyIDs(t *testing.T, userID, sourceID int64) []string {
	t.Helper()
	keys, err := db.Find[asymkey_model.GPGKey](t.Context(), asymkey_model.FindGPGKeyOptions{
		OwnerID:       userID,
		LoginSourceID: sourceID,
	})
	require.NoError(t, err)
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.KeyID)
	}
	return ids
}

// TestOIDCGPGKeyClaimSync verifies the OIDC GPG claim mapping end to end: ownership for two
// same-named users, key rotation, rollback on a wrong-signature token or bad claim, and
// revocation that only removes source-managed keys while manual keys survive.
func TestOIDCGPGKeyClaimSync(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()

	idp := createOIDCGPGMockIdP(t)
	const sourceName = "test-oidc-gpg"
	addOAuth2Source(t, sourceName, oauth2.Source{
		Provider:                      "openidConnect",
		ClientID:                      "gpg-test-client",
		GPGPublicKeyClaimName:         "gpg_keys",
		FullNameClaimName:             "name",
		OpenIDConnectAutoDiscoveryURL: idp.server.URL + "/.well-known/openid-configuration",
	})
	authSource, err := auth_model.GetActiveOAuth2SourceByAuthName(ctx, sourceName)
	require.NoError(t, err)
	sourceID := authSource.ID
	cfg := auth_model.MustSourceCfg[*oauth2.Source](authSource)

	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user2"}) // user2@example.com
	user1 := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user1"}) // user1@example.com

	// Two distinct OIDC subjects resolve to two Gitea accounts; both get the same display name.
	require.NoError(t, db.Insert(ctx, &user_model.ExternalLoginUser{
		ExternalID: "same-name-a", UserID: user2.ID, LoginSourceID: sourceID, Provider: "openidConnect",
	}))
	require.NoError(t, db.Insert(ctx, &user_model.ExternalLoginUser{
		ExternalID: "same-name-b", UserID: user1.ID, LoginSourceID: sourceID, Provider: "openidConnect",
	}))

	manualID, manualKey := generateOIDCGPGKey(t, "Manually Uploaded", "user2@example.com")
	keyA1ID, keyA1 := generateOIDCGPGKey(t, "Same Name A", "user2@example.com")
	keyB1ID, keyB1 := generateOIDCGPGKey(t, "Same Name B", "user1@example.com")
	keyA2ID, keyA2 := generateOIDCGPGKey(t, "Same Name A Rotated", "user2@example.com")
	keyA3ID, keyA3 := generateOIDCGPGKey(t, "Unexpected Key", "user2@example.com")

	// A key the user uploaded by hand before any OIDC sync: untagged and must survive everything.
	_, err = asymkey_model.AddGPGKey(ctx, user2.ID, manualKey, "", "")
	require.NoError(t, err)
	unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: manualID, PrimaryKeyID: ""})

	login := func(subject, displayName, token string) {
		t.Helper()
		defer test.MockVariableValue(&gothic.CompleteUserAuth, func(_ http.ResponseWriter, _ *http.Request) (goth.User, error) {
			return goth.User{
				Provider: cfg.Provider,
				UserID:   subject,
				Name:     displayName,
				IDToken:  token,
			}, nil
		})()
		req := NewRequest(t, "GET", "/user/oauth2/"+sourceName+"/callback?code=XYZ&state=XYZ")
		emptyTestSession(t).MakeRequest(t, req, http.StatusSeeOther)
	}

	validToken := func(subject string, keys any) string {
		return idp.mintToken(t, idp.signKey, idp.kid, subject, jwt.MapClaims{"gpg_keys": keys})
	}

	t.Run("TwoSameNameUsersOwnership", func(t *testing.T) {
		login("same-name-a", "同名员工", validToken("same-name-a", []any{keyA1}))
		assert.ElementsMatch(t, []string{keyA1ID}, oidcGPGManagedKeyIDs(t, user2.ID, sourceID))
		keyA1Row := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: keyA1ID, PrimaryKeyID: ""})
		assert.Equal(t, user2.ID, keyA1Row.OwnerID)
		assert.Equal(t, sourceID, keyA1Row.LoginSourceID)

		login("same-name-b", "同名员工", validToken("same-name-b", []any{keyB1}))
		assert.ElementsMatch(t, []string{keyB1ID}, oidcGPGManagedKeyIDs(t, user1.ID, sourceID))
		keyB1Row := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: keyB1ID, PrimaryKeyID: ""})
		assert.Equal(t, user1.ID, keyB1Row.OwnerID)
		assert.Equal(t, sourceID, keyB1Row.LoginSourceID)

		// User A's keys did not leak onto user B and vice versa.
		assert.ElementsMatch(t, []string{keyA1ID}, oidcGPGManagedKeyIDs(t, user2.ID, sourceID))
		unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{OwnerID: user1.ID, KeyID: keyA1ID})
		unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{OwnerID: user2.ID, KeyID: keyB1ID})

		// The manual key remains untagged.
		manualRow := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: manualID, PrimaryKeyID: ""})
		assert.Equal(t, int64(0), manualRow.LoginSourceID)

		// Both accounts carry the same display name from the claim while staying distinct accounts.
		reloaded2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: user2.ID})
		reloaded1 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: user1.ID})
		assert.Equal(t, "同名员工", reloaded2.FullName)
		assert.Equal(t, "同名员工", reloaded1.FullName)
		assert.NotEqual(t, reloaded2.ID, reloaded1.ID)
	})

	t.Run("KeyRotation", func(t *testing.T) {
		login("same-name-a", "同名员工", validToken("same-name-a", []any{keyA2}))
		assert.ElementsMatch(t, []string{keyA2ID}, oidcGPGManagedKeyIDs(t, user2.ID, sourceID))
		unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{KeyID: keyA1ID})
		oldSubkeys, err := db.Find[asymkey_model.GPGKey](ctx, asymkey_model.FindGPGKeyOptions{KeyID: keyA1ID, IncludeSubKeys: true})
		require.NoError(t, err)
		for _, old := range oldSubkeys {
			unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{ID: old.ID})
		}
		_, err = asymkey_model.GetGPGImportByKeyID(ctx, keyA1ID)
		assert.True(t, asymkey_model.IsErrGPGKeyImportNotExist(err))

		newRow := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: keyA2ID, PrimaryKeyID: ""})
		assert.Equal(t, sourceID, newRow.LoginSourceID)
		// Manual key and the other same-named user's key are untouched by A's rotation.
		unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: manualID, PrimaryKeyID: ""})
		assert.ElementsMatch(t, []string{keyB1ID}, oidcGPGManagedKeyIDs(t, user1.ID, sourceID))
	})

	t.Run("WrongSignatureAndBadClaimRollback", func(t *testing.T) {
		// Token signed by a key not published in the JWKS, but presenting the published kid:
		// signature verification fails and no state change may occur.
		badToken := idp.mintToken(t, idp.badKey, idp.kid, "same-name-a", jwt.MapClaims{"gpg_keys": []any{keyA3}})
		login("same-name-a", "同名员工", badToken)
		assert.ElementsMatch(t, []string{keyA2ID}, oidcGPGManagedKeyIDs(t, user2.ID, sourceID))
		unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{KeyID: keyA3ID})
		current := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: keyA2ID, PrimaryKeyID: ""})

		// A correctly signed token whose claim mixes a valid key with unparsable armor must
		// also abort the whole reconciliation (all-or-nothing parse).
		badClaimToken := validToken("same-name-a", []any{keyA2, "-----BEGIN PGP PUBLIC KEY BLOCK-----\nnot-valid\n-----END PGP PUBLIC KEY BLOCK-----"})
		login("same-name-a", "同名员工", badClaimToken)
		assert.ElementsMatch(t, []string{keyA2ID}, oidcGPGManagedKeyIDs(t, user2.ID, sourceID))
		after := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: keyA2ID, PrimaryKeyID: ""})
		assert.Equal(t, current.ID, after.ID, "failed parse must not rewrite existing keys")
		unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{KeyID: keyA3ID})
	})

	t.Run("RevocationClearsOnlySourceKeys", func(t *testing.T) {
		// An empty claim set revokes every key this source manages for user A.
		login("same-name-a", "同名员工", validToken("same-name-a", []any{}))
		assert.Empty(t, oidcGPGManagedKeyIDs(t, user2.ID, sourceID))
		unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{KeyID: keyA2ID})
		_, err := asymkey_model.GetGPGImportByKeyID(ctx, keyA2ID)
		assert.True(t, asymkey_model.IsErrGPGKeyImportNotExist(err))

		// The user's manual key and user B's source-managed key remain.
		manualRow := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: manualID, PrimaryKeyID: ""})
		assert.Equal(t, int64(0), manualRow.LoginSourceID)
		assert.ElementsMatch(t, []string{keyB1ID}, oidcGPGManagedKeyIDs(t, user1.ID, sourceID))
	})

	t.Run("ManagedKeyCannotBeDeletedByUser", func(t *testing.T) {
		keyB1Row := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: keyB1ID, PrimaryKeyID: ""})
		keyID := strconv.FormatInt(keyB1Row.ID, 10)
		session := loginUser(t, "user1")

		resp := session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/keys"), http.StatusOK)
		doc := NewHTMLParser(t, resp.Body)
		button := doc.Find(`button.link-action[data-url$="type=gpg&id=` + keyID + `"]`)
		require.Equal(t, 1, button.Length())
		assert.True(t, button.HasClass("disabled"), "source-managed GPG key remove button must be disabled")
		assert.Contains(t, button.AttrOr("title", ""), "managed by an authentication source")

		// The web delete endpoint refuses the managed key.
		delResp := session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/keys/delete", map[string]string{
			"type": "gpg", "id": keyID,
		}), http.StatusBadRequest)
		assert.Contains(t, delResp.Body.String(), "managed by an authentication source")
		unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{ID: keyB1Row.ID})

		// The API delete endpoint returns 403 and keeps the key.
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteUser)
		MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/user/gpg_keys/"+keyID).AddTokenAuth(token), http.StatusForbidden)
		unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{ID: keyB1Row.ID})
	})

	t.Run("AdminPagesRenderGPGClaimField", func(t *testing.T) {
		session := loginUser(t, "user1") // user1 is an admin

		newResp := session.MakeRequest(t, NewRequest(t, "GET", "/-/admin/auths/new"), http.StatusOK)
		newBody := newResp.Body.String()
		assert.Contains(t, newBody, `name="oauth2_gpg_public_key_claim_name"`)
		assert.Contains(t, newBody, `id="openidConnect_SupportGPGPublicKey" value="true"`)
		assert.Contains(t, newBody, "GPG Public Key Claim Name")

		editResp := session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/-/admin/auths/%d", sourceID)), http.StatusOK)
		editBody := editResp.Body.String()
		assert.Contains(t, editBody, `name="oauth2_gpg_public_key_claim_name"`)
		assert.Contains(t, editBody, `value="gpg_keys"`)
		assert.Contains(t, editBody, `id="openidConnect_SupportGPGPublicKey" value="true"`)
	})
}
