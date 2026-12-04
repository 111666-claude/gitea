// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/json"
	"gitea.dev/modules/log"

	"github.com/golang-jwt/jwt/v5"
	"github.com/markbates/goth"
)

// oidcMetadataTTL bounds how long discovery documents and JWKS are reused. An unknown
// signing kid forces a JWKS refresh, so key rotation is not blocked by this cache.
const oidcMetadataTTL = 10 * time.Minute

var oidcMetadataCache sync.Map // discovery URL -> *oidcMetadata

type oidcMetadata struct {
	issuer    string
	jwksURI   string
	keys      map[string]any // key ID -> verified public key
	expiresAt time.Time
}

type oidcDiscoveryDocument struct {
	Issuer  string `json:"issuer"`
	JWKSURI string `json:"jwks_uri"`
}

type oidcJWKSet struct {
	Keys []oidcJWK `json:"keys"`
}

type oidcJWK struct {
	KeyType string `json:"kty"`
	KeyID   string `json:"kid"`
	Curve   string `json:"crv"`
	N       string `json:"n"`
	E       string `json:"e"`
	X       string `json:"x"`
	Y       string `json:"y"`
}

var armoredBlockRe = regexp.MustCompile(`(?s)-----BEGIN PGP PUBLIC KEY BLOCK-----.*?-----END PGP PUBLIC KEY BLOCK-----`)

func oidcHTTPClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second}
}

// fetchOIDCMetadata loads the discovery document and its JWKS. A cached entry is returned
// while fresh; a failed refresh falls back to the last good metadata so a transient IdP
// outage does not invalidate already-verifiable tokens.
func fetchOIDCMetadata(ctx context.Context, discoveryURL string, forceRefresh bool) (*oidcMetadata, error) {
	if !forceRefresh {
		if cached, ok := oidcMetadataCache.Load(discoveryURL); ok {
			if metadata, ok := cached.(*oidcMetadata); ok && time.Now().Before(metadata.expiresAt) {
				return metadata, nil
			}
		}
	}

	metadata, err := loadOIDCMetadata(ctx, discoveryURL)
	if err != nil {
		if cached, ok := oidcMetadataCache.Load(discoveryURL); ok {
			if metadata, ok := cached.(*oidcMetadata); ok {
				log.Warn("Failed to refresh OIDC metadata for %s: %v; using cached metadata", discoveryURL, err)
				return metadata, nil
			}
		}
		return nil, err
	}
	oidcMetadataCache.Store(discoveryURL, metadata)
	return metadata, nil
}

func loadOIDCMetadata(ctx context.Context, discoveryURL string) (*oidcMetadata, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discoveryURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := oidcHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OIDC discovery returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	discovery := new(oidcDiscoveryDocument)
	if err := json.Unmarshal(body, discovery); err != nil {
		return nil, fmt.Errorf("decode OIDC discovery document: %w", err)
	}
	if discovery.Issuer == "" {
		return nil, errors.New("OIDC discovery document has no issuer")
	}
	if discovery.JWKSURI == "" {
		return nil, errors.New("OIDC discovery document has no jwks_uri")
	}

	jwksReq, err := http.NewRequestWithContext(ctx, http.MethodGet, discovery.JWKSURI, nil)
	if err != nil {
		return nil, err
	}
	jwksResp, err := oidcHTTPClient().Do(jwksReq)
	if err != nil {
		return nil, err
	}
	defer jwksResp.Body.Close()
	if jwksResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OIDC JWKS endpoint returned status %d", jwksResp.StatusCode)
	}
	jwksBody, err := io.ReadAll(io.LimitReader(jwksResp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	jwks := new(oidcJWKSet)
	if err := json.Unmarshal(jwksBody, jwks); err != nil {
		return nil, fmt.Errorf("decode OIDC JWKS: %w", err)
	}

	metadata := &oidcMetadata{
		issuer:    discovery.Issuer,
		jwksURI:   discovery.JWKSURI,
		keys:      make(map[string]any, len(jwks.Keys)),
		expiresAt: time.Now().Add(oidcMetadataTTL),
	}
	for _, key := range jwks.Keys {
		publicKey, err := key.publicKey()
		if err != nil {
			log.Warn("Skipping unsupported OIDC JWK %q (kty=%s): %v", key.KeyID, key.KeyType, err)
			continue
		}
		metadata.keys[key.KeyID] = publicKey
	}
	if len(metadata.keys) == 0 {
		return nil, errors.New("OIDC JWKS contains no usable public keys")
	}
	return metadata, nil
}

func decodeJWKBase64(value string) ([]byte, error) {
	if raw, err := base64.RawURLEncoding.DecodeString(value); err == nil {
		return raw, nil
	}
	return base64.URLEncoding.DecodeString(value)
}

func (key oidcJWK) publicKey() (any, error) {
	switch key.KeyType {
	case "RSA":
		nBytes, err := decodeJWKBase64(key.N)
		if err != nil {
			return nil, fmt.Errorf("decode RSA modulus: %w", err)
		}
		eBytes, err := decodeJWKBase64(key.E)
		if err != nil {
			return nil, fmt.Errorf("decode RSA exponent: %w", err)
		}
		if len(eBytes) == 0 {
			return nil, errors.New("empty RSA exponent")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: int(new(big.Int).SetBytes(eBytes).Int64())}, nil
	case "EC":
		var curve elliptic.Curve
		switch key.Curve {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, fmt.Errorf("unsupported EC curve %q", key.Curve)
		}
		xBytes, err := decodeJWKBase64(key.X)
		if err != nil {
			return nil, fmt.Errorf("decode EC x coordinate: %w", err)
		}
		yBytes, err := decodeJWKBase64(key.Y)
		if err != nil {
			return nil, fmt.Errorf("decode EC y coordinate: %w", err)
		}
		// Assemble the uncompressed SEC1 point (0x04 || X || Y) with fixed-width coordinates.
		coordLen := (curve.Params().BitSize + 7) / 8
		point := make([]byte, 1+2*coordLen)
		point[0] = 0x04
		copy(point[1+coordLen-len(xBytes):1+coordLen], xBytes)
		copy(point[1+2*coordLen-len(yBytes):], yBytes)
		publicKey, err := ecdsa.ParseUncompressedPublicKey(curve, point)
		if err != nil {
			return nil, fmt.Errorf("parse EC JWK public key: %w", err)
		}
		return publicKey, nil
	case "OKP":
		if key.Curve != "Ed25519" {
			return nil, fmt.Errorf("unsupported OKP curve %q", key.Curve)
		}
		raw, err := decodeJWKBase64(key.X)
		if err != nil {
			return nil, fmt.Errorf("decode Ed25519 public key: %w", err)
		}
		if len(raw) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("invalid Ed25519 public key length %d", len(raw))
		}
		return ed25519.PublicKey(raw), nil
	default:
		return nil, fmt.Errorf("unsupported key type %q", key.KeyType)
	}
}

// VerifiedGPGKeyClaim returns the armored GPG public keys carried by the configured claim.
// The OIDC ID token is verified against the IdP JWKS (signature and algorithm), and its
// issuer and identity subject are checked against the discovery document and the external
// identity Gitea resolved for this login. Only claims passing all checks may drive key
// synchronization. A missing claim yields an empty slice (the source revokes its keys);
// a disabled mapping returns nil without work.
func (source *Source) VerifiedGPGKeyClaim(ctx context.Context, gothUser *goth.User) ([]string, error) {
	claimName := strings.TrimSpace(source.GPGPublicKeyClaimName)
	if claimName == "" {
		return nil, nil
	}
	// Both the plain OpenID Connect provider and AWS Cognito (which embeds it) authenticate
	// through the discovery document and JWKS, so the discovery URL is the real capability gate.
	if strings.TrimSpace(source.OpenIDConnectAutoDiscoveryURL) == "" {
		return nil, errors.New("GPG key claim mapping requires an OpenID Connect discovery URL")
	}
	if gothUser == nil || gothUser.IDToken == "" {
		return nil, errors.New("OIDC ID token is missing, cannot verify the GPG key claim")
	}

	claims := jwt.MapClaims{}
	parser := jwt.NewParser(
		jwt.WithLeeway(10*time.Second),
		jwt.WithValidMethods([]string{
			jwt.SigningMethodRS256.Alg(), jwt.SigningMethodRS384.Alg(), jwt.SigningMethodRS512.Alg(),
			jwt.SigningMethodES256.Alg(), jwt.SigningMethodES384.Alg(), jwt.SigningMethodES512.Alg(),
			jwt.SigningMethodPS256.Alg(), jwt.SigningMethodPS384.Alg(), jwt.SigningMethodPS512.Alg(),
			jwt.SigningMethodEdDSA.Alg(),
		}),
		jwt.WithAudience(source.ClientID),
	)
	token, err := parser.ParseWithClaims(gothUser.IDToken, claims, func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		metadata, err := fetchOIDCMetadata(ctx, source.OpenIDConnectAutoDiscoveryURL, false)
		if err != nil {
			return nil, err
		}
		if publicKey, ok := metadata.keys[kid]; ok {
			return publicKey, nil
		}
		// The token may reference a freshly rotated key; refresh the JWKS once.
		metadata, err = fetchOIDCMetadata(ctx, source.OpenIDConnectAutoDiscoveryURL, true)
		if err != nil {
			return nil, err
		}
		if publicKey, ok := metadata.keys[kid]; ok {
			return publicKey, nil
		}
		return nil, fmt.Errorf("OIDC signing key %q is not published in the IdP JWKS", kid)
	})
	if err != nil {
		return nil, fmt.Errorf("verify OIDC ID token signature: %w", err)
	}
	if token == nil || !token.Valid {
		return nil, errors.New("OIDC ID token failed validation")
	}

	metadata, err := fetchOIDCMetadata(ctx, source.OpenIDConnectAutoDiscoveryURL, false)
	if err != nil {
		return nil, err
	}
	issuer, _ := claims["iss"].(string)
	if issuer != metadata.issuer {
		return nil, fmt.Errorf("OIDC issuer mismatch: token claims %q, discovery advertises %q", issuer, metadata.issuer)
	}

	identityClaim := strings.TrimSpace(source.ExternalIDClaim)
	if identityClaim == "" {
		identityClaim = "sub"
	}
	identity, _ := claims[identityClaim].(string)
	if identity == "" {
		return nil, fmt.Errorf("verified OIDC token does not contain a non-empty %q claim", identityClaim)
	}
	if gothUser.UserID != "" && identity != gothUser.UserID {
		return nil, fmt.Errorf("OIDC %s claim %q does not match the authenticated external user %q", identityClaim, identity, gothUser.UserID)
	}

	rawClaim, exists := claims[claimName]
	if !exists {
		return []string{}, nil
	}
	return normalizeGPGClaimValues(rawClaim)
}

// normalizeGPGClaimValues accepts a list of armored key strings or a single string that may
// contain several concatenated armored blocks, matching the shapes IdPs use for key claims.
func normalizeGPGClaimValues(value any) ([]string, error) {
	switch typed := value.(type) {
	case string:
		blocks := armoredBlockRe.FindAllString(typed, -1)
		if len(blocks) > 0 {
			return blocks, nil
		}
		return []string{typed}, nil
	case []string:
		return typed, nil
	case []any:
		keys := make([]string, 0, len(typed))
		for _, item := range typed {
			key, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("invalid GPG key claim item type %T", item)
			}
			keys = append(keys, key)
		}
		return keys, nil
	default:
		return nil, fmt.Errorf("invalid GPG key claim value type %T", value)
	}
}
