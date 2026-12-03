// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/organization"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	org_service "gitea.dev/services/org"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// claimMockIdP is a minimal OpenID Connect provider with a real RSA signing key and JWKS,
// enough to exercise the refresh-token claim sync end to end.
type claimMockIdP struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex

	tokenRequests int
	jwksRequests  int

	clientID string
	sub      string

	// token behavior (read by the handler under m.mu)
	groups             []string
	groupsClaimPresent bool
	idTokenInRefresh   bool
	refreshStatus      int
	refreshErrorCode   string
	tokenIssuer        string // iss in issued ID tokens; defaults to the server URL
	tokenAudience      string // aud in issued ID tokens; defaults to clientID
	tokenExpiry        time.Time

	// discovery behavior
	discoveryIssuer string // issuer advertised by discovery; defaults to the server URL

	keyA       *rsa.PrivateKey // published in JWKS and used to sign by default
	keyB       *rsa.PrivateKey // a different key, used to simulate an invalid signature
	signKey    *rsa.PrivateKey
	publishKey *rsa.PublicKey // nil means keyA.PublicKey
}

func newClaimMockIdP(t *testing.T) *claimMockIdP {
	t.Helper()

	keyA, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	keyB, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	m := &claimMockIdP{
		t:                  t,
		clientID:           "test-client-id",
		sub:                "claim-sync-subject",
		groups:             []string{"admins", "developers"},
		groupsClaimPresent: true,
		idTokenInRefresh:   true,
		tokenExpiry:        time.Now().Add(time.Hour),
		keyA:               keyA,
		keyB:               keyB,
		signKey:            keyA,
	}

	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *claimMockIdP) discoveryURL() string {
	return m.srv.URL + "/.well-known/openid-configuration"
}

func (m *claimMockIdP) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		m.mu.Lock()
		issuer := m.discoveryIssuer
		m.mu.Unlock()
		if issuer == "" {
			issuer = m.srv.URL
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 issuer,
			"authorization_endpoint": m.srv.URL + "/authorize",
			"token_endpoint":         m.srv.URL + "/token",
			"jwks_uri":               m.srv.URL + "/keys",
			"userinfo_endpoint":      m.srv.URL + "/userinfo",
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
			"keys": []map[string]string{{
				"kty": "RSA", "kid": "test-kid", "use": "sig", "alg": "RS256", "n": n, "e": e,
			}},
		})
	case "/token":
		m.mu.Lock()
		m.tokenRequests++
		status := m.refreshStatus
		errorCode := m.refreshErrorCode
		includeIDToken := m.idTokenInRefresh
		m.mu.Unlock()

		if status != 0 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": errorCode, "error_description": "mock IdP temporary failure"})
			return
		}

		resp := map[string]any{
			"access_token":  "mock-access-token",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"refresh_token": "mock-refresh-token",
		}
		if includeIDToken {
			idToken, err := m.signIDToken(m.claims())
			require.NoError(m.t, err)
			resp["id_token"] = idToken
		}
		_ = json.NewEncoder(w).Encode(resp)
	default:
		http.NotFound(w, r)
	}
}

func (m *claimMockIdP) claims() jwt.MapClaims {
	m.mu.Lock()
	defer m.mu.Unlock()

	issuer := m.tokenIssuer
	if issuer == "" {
		issuer = m.srv.URL
	}
	audience := m.tokenAudience
	if audience == "" {
		audience = m.clientID
	}
	claims := jwt.MapClaims{
		"iss": m.srv.URL, // replaced below if a token-specific issuer is configured
		"aud": audience,
		"exp": m.tokenExpiry.Unix(),
		"iat": time.Now().Unix(),
		"sub": m.sub,
	}
	if issuer != m.srv.URL {
		claims["iss"] = issuer
	}
	if m.groupsClaimPresent {
		claims["groups"] = m.groups
	}
	return claims
}

// signIDToken signs the given claims with the currently configured signing key and kid.
func (m *claimMockIdP) signIDToken(claims jwt.MapClaims) (string, error) {
	m.mu.Lock()
	key := m.signKey
	m.mu.Unlock()

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = "test-kid"
	return token.SignedString(key)
}

func (m *claimMockIdP) requestCounts() (tokenRequests, jwksRequests int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tokenRequests, m.jwksRequests
}

// claimLogCapture collects log events written to the default logger at WARN and above.
type claimLogCapture struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (c *claimLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *claimLogCapture) Close() error { return nil }

func (c *claimLogCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func installClaimLogCapture(t *testing.T) *claimLogCapture {
	t.Helper()
	capture := &claimLogCapture{}
	writer := log.NewEventWriterBase("test-claim-sync-capture", "test", log.WriterMode{Level: log.WARN, BufferLen: 64})
	writer.OutputWriteCloser = capture
	logger := log.GetManager().GetLogger(log.DEFAULT)
	logger.AddWriters(writer)
	t.Cleanup(func() { _ = logger.RemoveWriter("test-claim-sync-capture") })
	return capture
}

// stopClaimLogCapture flushes and removes the capture writer and returns the recorded text.
func stopClaimLogCapture(t *testing.T, capture *claimLogCapture) string {
	t.Helper()
	require.NoError(t, log.GetManager().GetLogger(log.DEFAULT).RemoveWriter("test-claim-sync-capture"))
	return capture.String()
}

type claimSyncScenario struct {
	name              string
	configureIDP      func(idp *claimMockIdP)
	initialAdmin      bool
	initialTeamMember bool
	enabled           bool
	wantRefreshErr    bool
	wantAdmin         bool
	wantTeamMember    bool
	wantLogContains   []string
	wantJWKSFetched   bool
}

var claimSyncSeq int

type claimSyncFixture struct {
	source  *Source
	extUser *user_model.ExternalLoginUser
	user    *user_model.User
	org     *organization.Organization
	team    *organization.Team
}

func buildClaimSyncFixture(t *testing.T, tc claimSyncScenario, idp *claimMockIdP) *claimSyncFixture {
	t.Helper()
	ctx := t.Context()

	claimSyncSeq++
	seq := claimSyncSeq
	userName := fmt.Sprintf("claim-sync-user-%d", seq)
	orgName := fmt.Sprintf("claim-sync-org-%d", seq)
	sourceID := int64(414000 + seq)

	user := &user_model.User{
		Name:                    userName,
		Email:                   userName + "@example.com",
		LoginType:               auth_model.OAuth2,
		LoginSource:             sourceID,
		LoginName:               idp.sub,
		IsAdmin:                 tc.initialAdmin,
		AllowCreateOrganization: true,
	}
	require.NoError(t, user_model.CreateUser(ctx, user, &user_model.Meta{}, &user_model.CreateUserOverwriteOptions{
		AllowCreateOrganization: optional.Some(true),
	}))

	org := &organization.Organization{Name: orgName}
	require.NoError(t, organization.CreateOrganization(ctx, org, user))
	team := &organization.Team{OrgID: org.ID, Name: "sync-team"}
	require.NoError(t, org_service.NewTeam(ctx, team))
	if tc.initialTeamMember {
		require.NoError(t, org_service.AddTeamMember(ctx, team, user))
	}

	extUser := &user_model.ExternalLoginUser{
		ExternalID:    idp.sub,
		UserID:        user.ID,
		LoginSourceID: sourceID,
		Provider:      "openidConnect",
		AccessToken:   "old-access-token",
		RefreshToken:  "stored-refresh-token",
		ExpiresAt:     time.Now().Add(-time.Hour),
	}
	require.NoError(t, user_model.LinkExternalToUser(ctx, user, extUser))

	authSource := &auth_model.Source{
		ID:            sourceID,
		Type:          auth_model.OAuth2,
		Name:          "claim-sync-source-" + userName,
		IsActive:      true,
		IsSyncEnabled: true,
	}
	source := &Source{
		Provider:                      "openidConnect",
		ClientID:                      idp.clientID,
		ClientSecret:                  "test-client-secret",
		OpenIDConnectAutoDiscoveryURL: idp.discoveryURL(),
		GroupClaimName:                "groups",
		AdminGroup:                    "admins",
		GroupTeamMap:                  `{"developers":{"` + orgName + `":["sync-team"]}}`,
		GroupTeamMapRemoval:           true,
		ClaimSyncEnabled:              tc.enabled,
		ConfigBase:                    auth_model.ConfigBase{AuthSource: authSource},
	}
	return &claimSyncFixture{source: source, extUser: extUser, user: user, org: org, team: team}
}

func assertClaimSyncFinalState(t *testing.T, fx *claimSyncFixture, wantAdmin, wantTeamMember bool) {
	t.Helper()
	updatedUser, err := user_model.GetUserByID(t.Context(), fx.user.ID)
	require.NoError(t, err)
	assert.Equal(t, wantAdmin, updatedUser.IsAdmin, "final admin flag")

	isMember, err := organization.IsTeamMember(t.Context(), fx.org.ID, fx.team.ID, fx.user.ID)
	require.NoError(t, err)
	assert.Equal(t, wantTeamMember, isMember, "final team membership")
}

func runClaimSyncScenario(t *testing.T, tc claimSyncScenario) {
	t.Helper()

	idp := newClaimMockIdP(t)
	if tc.configureIDP != nil {
		tc.configureIDP(idp)
	}
	capture := installClaimLogCapture(t)

	fx := buildClaimSyncFixture(t, tc, idp)

	provider, err := createProvider(fx.source.AuthSource.Name, fx.source)
	require.NoError(t, err)
	err = fx.source.refresh(t.Context(), provider, fx.extUser)

	if tc.wantRefreshErr {
		require.Error(t, err)
	} else {
		require.NoError(t, err)
	}

	logs := stopClaimLogCapture(t, capture)

	assertClaimSyncFinalState(t, fx, tc.wantAdmin, tc.wantTeamMember)

	for _, fragment := range tc.wantLogContains {
		assert.Contains(t, logs, fragment, "expected log record containing %q; recorded logs:\n%s", fragment, logs)
	}
	if len(tc.wantLogContains) == 0 {
		assert.NotContains(t, logs, "claim sync", "unexpected claim-sync log records:\n%s", logs)
	}

	tokenRequests, jwksRequests := idp.requestCounts()
	assert.GreaterOrEqual(t, tokenRequests, 1, "refresh token endpoint must be called")
	if tc.wantJWKSFetched {
		assert.GreaterOrEqual(t, jwksRequests, 1, "JWKS must be fetched to verify the refreshed ID token")
	} else {
		assert.Zero(t, jwksRequests, "JWKS must not be fetched for this scenario")
	}
}

// TestSourceClaimSyncViaSyncEntry drives the same cron entry point as services/auth.SyncExternalUsers:
// Source.Sync selects expired external links with refresh tokens and calls refresh per user.
func TestSourceClaimSyncViaSyncEntry(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()

	tc := claimSyncScenario{
		name:              "revocation via Sync",
		configureIDP:      func(idp *claimMockIdP) { idp.groups = []string{} },
		initialAdmin:      true,
		initialTeamMember: true,
		enabled:           true,
		wantAdmin:         false,
		wantTeamMember:    false,
		wantJWKSFetched:   true,
	}
	idp := newClaimMockIdP(t)
	tc.configureIDP(idp)
	capture := installClaimLogCapture(t)
	fx := buildClaimSyncFixture(t, tc, idp)

	require.NoError(t, fx.source.Sync(t.Context(), true))

	_ = stopClaimLogCapture(t, capture)
	assertClaimSyncFinalState(t, fx, false, false)

	_, jwksRequests := idp.requestCounts()
	assert.GreaterOrEqual(t, jwksRequests, 1, "JWKS must be fetched through the Sync entry point")
}

func TestSourceClaimSyncOnRefresh(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()

	// Configs persisted before this option existed decode to the zero value (option disabled).
	t.Run("legacy config defaults to disabled", func(t *testing.T) {
		var legacy Source
		require.NoError(t, legacy.FromDB([]byte(`{"Provider":"openidConnect","GroupClaimName":"groups","AdminGroup":"admins"}`)))
		assert.False(t, legacy.ClaimSyncEnabled)
	})

	tests := []claimSyncScenario{
		{
			name:              "group revocation removes admin and team",
			configureIDP:      func(idp *claimMockIdP) { idp.groups = []string{} },
			initialAdmin:      true,
			initialTeamMember: true,
			enabled:           true,
			wantAdmin:         false,
			wantTeamMember:    false,
			wantJWKSFetched:   true,
		},
		{
			name:              "verified claims grant admin and team",
			configureIDP:      func(idp *claimMockIdP) { idp.groups = []string{"admins", "developers"} },
			initialAdmin:      false,
			initialTeamMember: false,
			enabled:           true,
			wantAdmin:         true,
			wantTeamMember:    true,
			wantJWKSFetched:   true,
		},
		{
			name: "invalid signature keeps permissions and records error",
			configureIDP: func(idp *claimMockIdP) {
				idp.signKey = idp.keyB // token signed by a key not published in JWKS
			},
			initialAdmin:      true,
			initialTeamMember: true,
			enabled:           true,
			wantAdmin:         true,
			wantTeamMember:    true,
			wantLogContains:   []string{"ignoring refreshed claims", "signature"},
			wantJWKSFetched:   true,
		},
		{
			name: "missing group claim keeps permissions and records warning",
			configureIDP: func(idp *claimMockIdP) {
				idp.groupsClaimPresent = false
				idp.groups = nil
			},
			initialAdmin:      true,
			initialTeamMember: true,
			enabled:           true,
			wantAdmin:         true,
			wantTeamMember:    true,
			wantLogContains:   []string{`contain no "groups" claim`},
			wantJWKSFetched:   true,
		},
		{
			name: "missing id token keeps permissions and records warning",
			configureIDP: func(idp *claimMockIdP) {
				idp.idTokenInRefresh = false
			},
			initialAdmin:      true,
			initialTeamMember: true,
			enabled:           true,
			wantAdmin:         true,
			wantTeamMember:    true,
			wantLogContains:   []string{"returned no ID token"},
		},
		{
			name: "provider refresh failure keeps permissions and returns error",
			configureIDP: func(idp *claimMockIdP) {
				idp.refreshStatus = http.StatusInternalServerError
				idp.refreshErrorCode = "temporarily_unavailable"
			},
			initialAdmin:      true,
			initialTeamMember: true,
			enabled:           true,
			wantRefreshErr:    true,
			wantAdmin:         true,
			wantTeamMember:    true,
		},
		{
			name:              "disabled option leaves revoked claims unapplied",
			configureIDP:      func(idp *claimMockIdP) { idp.groups = []string{} },
			initialAdmin:      true,
			initialTeamMember: true,
			enabled:           false,
			wantAdmin:         true,
			wantTeamMember:    true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runClaimSyncScenario(t, tc)
		})
	}
}
