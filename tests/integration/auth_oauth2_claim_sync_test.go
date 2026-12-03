// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/organization"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/services/auth/source/oauth2"
	org_service "gitea.dev/services/org"
	"gitea.dev/tests"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// claimSyncIdP is a mock OpenID Connect provider with a real RSA key and JWKS, used to
// acceptance-test claim synchronization during token refresh.
type claimSyncIdP struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex

	tokenRequests int
	jwksRequests  int

	clientID string
	sub      string

	mode string // "", "revoke", "bad-signature", "missing-groups", "missing-id-token", "refresh-failure"

	keyA       *rsa.PrivateKey
	keyB       *rsa.PrivateKey
	signKey    *rsa.PrivateKey
	publishKey *rsa.PublicKey
}

func newClaimSyncIdP(t *testing.T) *claimSyncIdP {
	t.Helper()
	keyA, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	keyB, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	m := &claimSyncIdP{
		t:        t,
		clientID: "claim-sync-client",
		sub:      "claim-sync-sub",
		mode:     "revoke",
		keyA:     keyA,
		keyB:     keyB,
		signKey:  keyA,
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *claimSyncIdP) discoveryURL() string {
	return m.srv.URL + "/.well-known/openid-configuration"
}

func (m *claimSyncIdP) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 m.srv.URL,
			"authorization_endpoint": m.srv.URL + "/authorize",
			"token_endpoint":         m.srv.URL + "/token",
			"jwks_uri":               m.srv.URL + "/keys",
		})
	case "/keys":
		m.mu.Lock()
		m.jwksRequests++
		pub := m.publishKey
		if pub == nil {
			pub = &m.keyA.PublicKey
		}
		m.mu.Unlock()
		n := base64.RawURLEncoding.EncodeToString(pub.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{"kty": "RSA", "kid": "claim-kid", "use": "sig", "alg": "RS256", "n": n, "e": e}},
		})
	case "/token":
		m.mu.Lock()
		m.tokenRequests++
		mode := m.mode
		m.mu.Unlock()

		if mode == "refresh-failure" {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "temporarily_unavailable"})
			return
		}

		claims := jwt.MapClaims{
			"iss": m.srv.URL,
			"aud": m.clientID,
			"exp": time.Now().Add(time.Hour).Unix(),
			"iat": time.Now().Unix(),
			"sub": m.sub,
		}
		if mode != "missing-groups" {
			// "revoke" intentionally returns no admin/developer groups after the IdP-side revocation.
			if mode != "revoke" {
				claims["groups"] = []string{"admins", "developers"}
			} else {
				claims["groups"] = []string{}
			}
		}

		resp := map[string]any{
			"access_token":  "it-access-token",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"refresh_token": "it-refresh-token",
		}
		if mode != "missing-id-token" {
			m.mu.Lock()
			key := m.signKey
			if mode == "bad-signature" {
				key = m.keyB
			}
			m.mu.Unlock()
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
			token.Header["kid"] = "claim-kid"
			idToken, err := token.SignedString(key)
			require.NoError(m.t, err)
			resp["id_token"] = idToken
		}
		_ = json.NewEncoder(w).Encode(resp)
	default:
		http.NotFound(w, r)
	}
}

type claimSyncLogBuffer struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (b *claimSyncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *claimSyncLogBuffer) Close() error { return nil }

func (b *claimSyncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func installClaimSyncLogCapture(t *testing.T) *claimSyncLogBuffer {
	t.Helper()
	buf := &claimSyncLogBuffer{}
	writer := log.NewEventWriterBase("integration-claim-sync-capture", "test", log.WriterMode{Level: log.WARN, BufferLen: 128})
	writer.OutputWriteCloser = buf
	logger := log.GetManager().GetLogger(log.DEFAULT)
	logger.AddWriters(writer)
	t.Cleanup(func() { _ = logger.RemoveWriter("integration-claim-sync-capture") })
	return buf
}

func stopClaimSyncLogCapture(t *testing.T, buf *claimSyncLogBuffer) string {
	t.Helper()
	require.NoError(t, log.GetManager().GetLogger(log.DEFAULT).RemoveWriter("integration-claim-sync-capture"))
	return buf.String()
}

// TestAuthOAuth2ClaimSyncRefresh accepts the claim-sync behavior with a mock IdP covering
// group revocation, invalid signature, missing claims and refresh failure.
func TestAuthOAuth2ClaimSyncRefresh(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	tests := []struct {
		name            string
		mode            string
		initialAdmin    bool
		initialTeam     bool
		enabled         bool
		wantSyncErr     bool
		wantAdmin       bool
		wantTeam        bool
		wantLogFragment string
	}{
		{name: "group revocation", mode: "revoke", initialAdmin: true, initialTeam: true, enabled: true, wantAdmin: false, wantTeam: false},
		{name: "invalid signature", mode: "bad-signature", initialAdmin: true, initialTeam: true, enabled: true, wantAdmin: true, wantTeam: true, wantLogFragment: "ignoring refreshed claims"},
		{name: "missing group claim", mode: "missing-groups", initialAdmin: true, initialTeam: true, enabled: true, wantAdmin: true, wantTeam: true, wantLogFragment: `contain no "groups" claim`},
		{name: "missing id token", mode: "missing-id-token", initialAdmin: true, initialTeam: true, enabled: true, wantAdmin: true, wantTeam: true, wantLogFragment: "returned no ID token"},
		{name: "refresh failure", mode: "refresh-failure", initialAdmin: true, initialTeam: true, enabled: true, wantSyncErr: true, wantAdmin: true, wantTeam: true},
		{name: "option disabled", mode: "revoke", initialAdmin: true, initialTeam: true, enabled: false, wantAdmin: true, wantTeam: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			idp := newClaimSyncIdP(t)
			idp.mode = tc.mode
			capture := installClaimSyncLogCapture(t)

			suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
			sourceName := "claim-sync-it-" + suffix
			userName := "claim-sync-it-user-" + suffix
			orgName := "claim-sync-it-org-" + suffix

			addOAuth2Source(t, sourceName, oauth2.Source{
				Provider:                      "openidConnect",
				ClientID:                      idp.clientID,
				ClientSecret:                  "test-client-secret",
				OpenIDConnectAutoDiscoveryURL: idp.discoveryURL(),
				GroupClaimName:                "groups",
				AdminGroup:                    "admins",
				GroupTeamMap:                  `{"developers":{"` + orgName + `":["sync-team"]}}`,
				GroupTeamMapRemoval:           true,
				ClaimSyncEnabled:              tc.enabled,
			})
			authSource, err := auth_model.GetActiveOAuth2SourceByAuthName(t.Context(), sourceName)
			require.NoError(t, err)
			oauth2Source, ok := authSource.Cfg.(*oauth2.Source)
			require.True(t, ok)

			user := &user_model.User{
				Name:                    userName,
				Email:                   userName + "@example.com",
				LoginType:               auth_model.OAuth2,
				LoginSource:             authSource.ID,
				LoginName:               idp.sub,
				IsAdmin:                 tc.initialAdmin,
				AllowCreateOrganization: true,
			}
			require.NoError(t, user_model.CreateUser(t.Context(), user, &user_model.Meta{}, &user_model.CreateUserOverwriteOptions{
				AllowCreateOrganization: optional.Some(true),
			}))

			org := &organization.Organization{Name: orgName}
			require.NoError(t, organization.CreateOrganization(t.Context(), org, user))
			team := &organization.Team{OrgID: org.ID, Name: "sync-team"}
			require.NoError(t, org_service.NewTeam(t.Context(), team))
			if tc.initialTeam {
				require.NoError(t, org_service.AddTeamMember(t.Context(), team, user))
			}

			require.NoError(t, user_model.LinkExternalToUser(t.Context(), user, &user_model.ExternalLoginUser{
				ExternalID:    idp.sub,
				UserID:        user.ID,
				LoginSourceID: authSource.ID,
				Provider:      "openidConnect",
				RefreshToken:  "stored-refresh-token",
				ExpiresAt:     time.Now().Add(-time.Hour),
			}))

			err = oauth2Source.Sync(t.Context(), true)
			if tc.wantSyncErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			logs := stopClaimSyncLogCapture(t, capture)
			if tc.wantLogFragment != "" {
				assert.Contains(t, logs, tc.wantLogFragment, "error/warning record expected in logs:\n%s", logs)
			}

			updated, err := user_model.GetUserByID(t.Context(), user.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.wantAdmin, updated.IsAdmin, "final admin permission")

			isMember, err := organization.IsTeamMember(t.Context(), org.ID, team.ID, user.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.wantTeam, isMember, "final organization team membership")
		})
	}
}

// TestAdminAuthOAuth2ClaimSyncOption verifies the new default-off option is rendered on the
// auth source pages and persisted by the admin create/edit forms.
func TestAdminAuthOAuth2ClaimSyncOption(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	session := loginUser(t, "user1")
	idp := newClaimSyncIdP(t)
	sourceName := "claim-sync-ui-option"

	// The new-source page renders the option.
	newPage := session.MakeRequest(t, NewRequest(t, "GET", "/-/admin/auths/new"), http.StatusOK)
	newDoc := NewHTMLParser(t, newPage.Body)
	assert.Equal(t, 1, newDoc.Find(`input[name="oauth2_claim_sync_enabled"]`).Length())

	// Creating an OIDC source with the checkbox enabled persists it.
	payload := map[string]string{
		"type":                               "6",
		"name":                               sourceName,
		"is_active":                          "on",
		"is_sync_enabled":                    "on",
		"oauth2_provider":                    "openidConnect",
		"oauth2_key":                         idp.clientID,
		"oauth2_secret":                      "test-client-secret",
		"open_id_connect_auto_discovery_url": idp.discoveryURL(),
		"oauth2_group_claim_name":            "groups",
		"oauth2_admin_group":                 "admins",
		"oauth2_claim_sync_enabled":          "on",
	}
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/auths/new", payload), http.StatusSeeOther)

	authSource, err := auth_model.GetActiveOAuth2SourceByAuthName(t.Context(), sourceName)
	require.NoError(t, err)
	cfg, ok := authSource.Cfg.(*oauth2.Source)
	require.True(t, ok)
	assert.True(t, cfg.ClaimSyncEnabled, "checkbox value must be persisted as enabled")

	// The edit page shows the checkbox checked.
	editPage := session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/-/admin/auths/%d", authSource.ID)), http.StatusOK)
	editDoc := NewHTMLParser(t, editPage.Body)
	checkbox := editDoc.Find(`input[name="oauth2_claim_sync_enabled"]`)
	assert.Equal(t, 1, checkbox.Length())
	checkedAttr, checkedExists := checkbox.Attr("checked")
	assert.True(t, checkedExists, "edit page must render the option as checked")
	assert.Contains(t, []string{"", "checked"}, checkedAttr)

	// Unchecking and saving turns the option back off (the default for new/old sources).
	delete(payload, "oauth2_claim_sync_enabled")
	session.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/-/admin/auths/%d", authSource.ID), payload), http.StatusSeeOther)

	authSource, err = auth_model.GetSourceByID(t.Context(), authSource.ID)
	require.NoError(t, err)
	cfg, ok = authSource.Cfg.(*oauth2.Source)
	require.True(t, ok)
	assert.False(t, cfg.ClaimSyncEnabled, "unchecked checkbox must persist as disabled")
}
