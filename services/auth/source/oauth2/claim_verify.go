// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"sync"
	"time"

	"gitea.dev/modules/json"
	"gitea.dev/modules/log"

	"github.com/golang-jwt/jwt/v5"
)

// oidcMetadataCacheTTL bounds how long discovery documents and JWKS are reused before re-fetching.
// An unknown "kid" always triggers an immediate JWKS refresh, so key rotation is not delayed by it.
const oidcMetadataCacheTTL = time.Hour

var oidcAllowedSigningMethods = []string{
	jwt.SigningMethodRS256.Alg(),
	jwt.SigningMethodRS384.Alg(),
	jwt.SigningMethodRS512.Alg(),
	jwt.SigningMethodES256.Alg(),
	jwt.SigningMethodES384.Alg(),
	jwt.SigningMethodES512.Alg(),
}

type oidcDiscoveryDocument struct {
	Issuer  string `json:"issuer"`
	JWKSURI string `json:"jwks_uri"`
}

type oidcJWKSDocument struct {
	Keys []oidcJWK `json:"keys"`
}

type oidcJWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Crv string `json:"crv"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func (jwk oidcJWK) publicKey() (any, error) {
	decodeBase64URL := func(value string) ([]byte, error) {
		return base64.RawURLEncoding.DecodeString(value)
	}

	switch jwk.Kty {
	case "RSA":
		nBytes, err := decodeBase64URL(jwk.N)
		if err != nil {
			return nil, fmt.Errorf("decode RSA modulus: %w", err)
		}
		eBytes, err := decodeBase64URL(jwk.E)
		if err != nil {
			return nil, fmt.Errorf("decode RSA exponent: %w", err)
		}
		exponent := new(big.Int).SetBytes(eBytes).Int64()
		if exponent <= 0 || exponent > math.MaxInt32 {
			return nil, fmt.Errorf("invalid RSA exponent %d", exponent)
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: int(exponent)}, nil
	case "EC":
		var curve elliptic.Curve
		switch jwk.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, fmt.Errorf("unsupported EC curve %q", jwk.Crv)
		}
		xBytes, err := decodeBase64URL(jwk.X)
		if err != nil {
			return nil, fmt.Errorf("decode EC x coordinate: %w", err)
		}
		yBytes, err := decodeBase64URL(jwk.Y)
		if err != nil {
			return nil, fmt.Errorf("decode EC y coordinate: %w", err)
		}
		coordLen := (curve.Params().BitSize + 7) / 8
		if len(xBytes) == 0 || len(xBytes) > coordLen || len(yBytes) == 0 || len(yBytes) > coordLen {
			return nil, fmt.Errorf("invalid EC coordinate length for curve %q", jwk.Crv)
		}
		point := make([]byte, 1+2*coordLen)
		point[0] = 0x04 // uncompressed SEC 1 point
		copy(point[1+coordLen-len(xBytes):1+coordLen], xBytes)
		copy(point[1+2*coordLen-len(yBytes):], yBytes)
		key, err := ecdsa.ParseUncompressedPublicKey(curve, point)
		if err != nil {
			return nil, fmt.Errorf("parse EC public key: %w", err)
		}
		return key, nil
	default:
		return nil, fmt.Errorf("unsupported JWK key type %q", jwk.Kty)
	}
}

// oidcVerifier verifies refreshed ID tokens against one source's discovery document and JWKS.
type oidcVerifier struct {
	httpClient   *http.Client
	discoveryURL string

	mu          sync.Mutex
	issuer      string
	jwksURL     string
	discoveryAt time.Time
	keys        map[string]any // keyed by JWT "kid"
}

type oidcVerifierCache struct {
	mu        sync.Mutex
	verifiers map[string]*oidcVerifier
}

var oidcVerifiers = &oidcVerifierCache{verifiers: make(map[string]*oidcVerifier)}

func (cache *oidcVerifierCache) get(discoveryURL string) *oidcVerifier {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	verifier, ok := cache.verifiers[discoveryURL]
	if !ok {
		verifier = &oidcVerifier{
			httpClient:   &http.Client{Timeout: 15 * time.Second},
			discoveryURL: discoveryURL,
			keys:         make(map[string]any),
		}
		cache.verifiers[discoveryURL] = verifier
	}
	return verifier
}

// verifyRefreshedIDToken validates the signature (against the IdP JWKS), issuer, audience and
// expiry of an ID token obtained from a token-refresh response, and returns its claims.
func verifyRefreshedIDToken(ctx context.Context, source *Source, idToken string) (jwt.MapClaims, error) {
	if source.OpenIDConnectAutoDiscoveryURL == "" {
		return nil, fmt.Errorf("source %q has no OIDC discovery URL", source.AuthSource.Name)
	}
	verifier := oidcVerifiers.get(source.OpenIDConnectAutoDiscoveryURL)
	return verifier.verify(ctx, source.ClientID, idToken)
}

func (v *oidcVerifier) verify(ctx context.Context, clientID, idToken string) (jwt.MapClaims, error) {
	if err := v.loadDiscovery(ctx); err != nil {
		return nil, err
	}

	v.mu.Lock()
	issuer := v.issuer
	v.mu.Unlock()

	claims := jwt.MapClaims{}
	parser := jwt.NewParser(
		jwt.WithValidMethods(oidcAllowedSigningMethods),
		jwt.WithAudience(clientID),
		jwt.WithIssuer(issuer),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(10*time.Second),
	)
	token, err := parser.ParseWithClaims(idToken, claims, func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		return v.publicKeyFor(ctx, kid)
	})
	if err != nil {
		return nil, fmt.Errorf("parse and validate ID token: %w", err)
	}
	if token == nil || !token.Valid {
		return nil, errors.New("parse and validate ID token: invalid token")
	}
	return claims, nil
}

func (v *oidcVerifier) loadDiscovery(ctx context.Context) error {
	v.mu.Lock()
	cached := v.issuer != "" && time.Since(v.discoveryAt) < oidcMetadataCacheTTL
	v.mu.Unlock()
	if cached {
		return nil
	}

	var doc oidcDiscoveryDocument
	if err := v.fetchJSON(ctx, v.discoveryURL, &doc); err != nil {
		return fmt.Errorf("fetch OIDC discovery document %q: %w", v.discoveryURL, err)
	}
	if doc.Issuer == "" {
		return fmt.Errorf("OIDC discovery document %q does not advertise an issuer", v.discoveryURL)
	}
	if doc.JWKSURI == "" {
		return fmt.Errorf("OIDC discovery document %q does not advertise jwks_uri", v.discoveryURL)
	}

	v.mu.Lock()
	v.issuer = doc.Issuer
	v.jwksURL = doc.JWKSURI
	v.discoveryAt = time.Now()
	v.mu.Unlock()
	return nil
}

func (v *oidcVerifier) publicKeyFor(ctx context.Context, kid string) (any, error) {
	v.mu.Lock()
	key, ok := v.keys[kid]
	v.mu.Unlock()
	if ok {
		return key, nil
	}

	if err := v.loadJWKS(ctx); err != nil {
		return nil, err
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	key, ok = v.keys[kid]
	if !ok {
		return nil, fmt.Errorf("JWKS %q has no key matching kid %q", v.jwksURL, kid)
	}
	return key, nil
}

func (v *oidcVerifier) loadJWKS(ctx context.Context) error {
	v.mu.Lock()
	jwksURL := v.jwksURL
	v.mu.Unlock()
	if jwksURL == "" {
		return errors.New("JWKS endpoint is unknown; discovery document has not been loaded")
	}

	var doc oidcJWKSDocument
	if err := v.fetchJSON(ctx, jwksURL, &doc); err != nil {
		return fmt.Errorf("fetch OIDC JWKS %q: %w", jwksURL, err)
	}

	keys := make(map[string]any, len(doc.Keys))
	for _, jwk := range doc.Keys {
		key, err := jwk.publicKey()
		if err != nil {
			log.Warn("OIDC claim sync: skipping invalid JWK kid=%q kty=%q: %v", jwk.Kid, jwk.Kty, err)
			continue
		}
		keys[jwk.Kid] = key
	}
	if len(keys) == 0 {
		return fmt.Errorf("OIDC JWKS %q contains no usable public keys", jwksURL)
	}

	v.mu.Lock()
	v.keys = keys
	v.mu.Unlock()
	return nil
}

func (v *oidcVerifier) fetchJSON(ctx context.Context, url string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	// metadata documents are small; cap the body so a misbehaving provider cannot exhaust memory
	return json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(dst)
}

// claimString returns the string value of a claim, accepting the JSON string forms JWT uses.
func claimString(claims jwt.MapClaims, name string) string {
	value, ok := claims[name]
	if !ok {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", value)
}
