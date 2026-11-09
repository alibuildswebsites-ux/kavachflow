package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var ErrInvalidToken = errors.New("invalid OIDC access token")

type Claims struct {
	Subject   string
	Issuer    string
	Audience  []string
	ExpiresAt time.Time
	Raw       map[string]any
}

func HasClaimValue(claims Claims, name, expected string) bool {
	if name == "" || expected == "" {
		return false
	}
	switch value := claims.Raw[name].(type) {
	case string:
		return value == expected
	case []any:
		for _, item := range value {
			if text, ok := item.(string); ok && text == expected {
				return true
			}
		}
	}
	return false
}

func (v *Verifier) AllowsSubject(subject string) bool {
	if v == nil || subject == "" {
		return false
	}
	_, allowed := v.allowedSubjects[subject]
	return allowed
}

type Verifier struct {
	issuer          string
	audience        string
	allowedSubjects map[string]struct{}
	client          *http.Client
	mu              sync.Mutex
	keys            map[string]*rsa.PublicKey
	keysUntil       time.Time
}

func NewVerifier(issuer, audience string, client *http.Client) (*Verifier, error) {
	// This legacy shape cannot express the owner allowlist, so it is intentionally
	// rejected instead of creating a verifier that trusts every subject.
	return nil, errors.New("owner subject allowlist is required; use NewVerifierWithSubjects")
}

// NewVerifierWithSubjects validates both the token's OIDC claims and the
// platform owner allowlist. Audience membership alone is not authorization.
func NewVerifierWithSubjects(issuer, audience string, subjects []string, client *http.Client) (*Verifier, error) {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(issuer), "/"))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return nil, errors.New("OIDC issuer must be an HTTPS URL")
	}
	if strings.TrimSpace(audience) == "" {
		return nil, errors.New("OIDC audience is required")
	}
	if len(subjects) == 0 {
		return nil, errors.New("at least one authorized owner subject is required")
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	// Discovery and JWKS must not silently follow an issuer-controlled
	// redirect to an unexpected host or scheme.
	if client.CheckRedirect == nil {
		clone := *client
		clone.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
		client = &clone
	}
	allowed := make(map[string]struct{}, len(subjects))
	for _, subject := range subjects {
		if subject = strings.TrimSpace(subject); subject != "" {
			allowed[subject] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		return nil, errors.New("at least one non-empty authorized owner subject is required")
	}
	return &Verifier{issuer: strings.TrimRight(issuer, "/"), audience: audience, allowedSubjects: allowed, client: client}, nil
}

func (v *Verifier) Verify(ctx context.Context, rawToken string) (Claims, error) {
	return v.VerifyWithNonce(ctx, rawToken, "")
}

func (v *Verifier) VerifyWithNonce(ctx context.Context, rawToken, expectedNonce string) (Claims, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return Claims{}, ErrInvalidToken
	}
	headerBytes, err := decodePart(parts[0])
	if err != nil {
		return Claims{}, ErrInvalidToken
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if json.Unmarshal(headerBytes, &header) != nil || header.Alg != "RS256" || header.Kid == "" {
		return Claims{}, ErrInvalidToken
	}
	key, err := v.key(ctx, header.Kid)
	if err != nil {
		return Claims{}, ErrInvalidToken
	}
	signature, err := decodePart(parts[2])
	if err != nil {
		return Claims{}, ErrInvalidToken
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
		return Claims{}, ErrInvalidToken
	}
	payloadBytes, err := decodePart(parts[1])
	if err != nil {
		return Claims{}, ErrInvalidToken
	}
	var payload map[string]any
	if json.Unmarshal(payloadBytes, &payload) != nil {
		return Claims{}, ErrInvalidToken
	}
	issuer, _ := payload["iss"].(string)
	if issuer != v.issuer {
		return Claims{}, ErrInvalidToken
	}
	subject, _ := payload["sub"].(string)
	if subject == "" {
		return Claims{}, ErrInvalidToken
	}
	if len(v.allowedSubjects) > 0 {
		if _, ok := v.allowedSubjects[subject]; !ok {
			return Claims{}, ErrInvalidToken
		}
	}
	audience := claimStrings(payload["aud"])
	validAudience := false
	for _, item := range audience {
		if item == v.audience {
			validAudience = true
			break
		}
	}
	if !validAudience {
		return Claims{}, ErrInvalidToken
	}
	if expectedNonce != "" {
		nonce, _ := payload["nonce"].(string)
		if len(nonce) != len(expectedNonce) || subtle.ConstantTimeCompare([]byte(nonce), []byte(expectedNonce)) != 1 {
			return Claims{}, ErrInvalidToken
		}
		issuedAt, ok := numericClaim(payload["iat"])
		if !ok || time.Now().UTC().Before(time.Unix(issuedAt, 0).Add(-30*time.Second)) {
			return Claims{}, ErrInvalidToken
		}
	}
	if len(audience) > 1 {
		azp, _ := payload["azp"].(string)
		if azp != v.audience {
			return Claims{}, ErrInvalidToken
		}
	}
	exp, ok := numericClaim(payload["exp"])
	if !ok || time.Now().UTC().After(time.Unix(exp, 0).Add(30*time.Second)) {
		return Claims{}, ErrInvalidToken
	}
	if nbf, ok := numericClaim(payload["nbf"]); ok && time.Now().UTC().Before(time.Unix(nbf, 0).Add(-30*time.Second)) {
		return Claims{}, ErrInvalidToken
	}
	return Claims{Subject: subject, Issuer: issuer, Audience: audience, ExpiresAt: time.Unix(exp, 0), Raw: payload}, nil
}

func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if time.Now().Before(v.keysUntil) {
		if key := v.keys[kid]; key != nil {
			return key, nil
		}
	}
	keys, err := v.fetchKeys(ctx)
	if err != nil {
		return nil, err
	}
	v.keys = keys
	v.keysUntil = time.Now().Add(10 * time.Minute)
	if key := keys[kid]; key != nil {
		return key, nil
	}
	return nil, errors.New("OIDC signing key not found")
}

func (v *Verifier) fetchKeys(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	configURL := v.issuer + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, configURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OIDC discovery returned %d", resp.StatusCode)
	}
	var discovery struct {
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 128<<10)).Decode(&discovery); err != nil || discovery.JWKSURI == "" {
		return nil, errors.New("OIDC discovery missing jwks_uri")
	}
	jwksURL, err := url.Parse(discovery.JWKSURI)
	if err != nil || jwksURL.Scheme != "https" || jwksURL.Host == "" {
		return nil, errors.New("OIDC jwks_uri must be HTTPS")
	}
	keyReq, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL.String(), nil)
	if err != nil {
		return nil, err
	}
	keyResp, err := v.client.Do(keyReq)
	if err != nil {
		return nil, err
	}
	defer keyResp.Body.Close()
	if keyResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OIDC JWKS returned %d", keyResp.StatusCode)
	}
	var set struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			Alg string `json:"alg"`
			Use string `json:"use"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(keyResp.Body, 512<<10)).Decode(&set); err != nil {
		return nil, errors.New("invalid OIDC JWKS")
	}
	keys := make(map[string]*rsa.PublicKey)
	for _, item := range set.Keys {
		if item.Kty != "RSA" || item.Kid == "" || (item.Alg != "" && item.Alg != "RS256") || item.Use == "enc" {
			continue
		}
		nBytes, err1 := base64.RawURLEncoding.DecodeString(item.N)
		eBytes, err2 := base64.RawURLEncoding.DecodeString(item.E)
		if err1 != nil || err2 != nil || len(eBytes) == 0 {
			continue
		}
		modulus := new(big.Int).SetBytes(nBytes)
		if modulus.BitLen() < 2048 {
			continue
		}
		e := 0
		for _, b := range eBytes {
			e = e<<8 | int(b)
		}
		keys[item.Kid] = &rsa.PublicKey{N: modulus, E: e}
	}
	if len(keys) == 0 {
		return nil, errors.New("OIDC JWKS has no RSA signing keys")
	}
	return keys, nil
}

func decodePart(value string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(value) }
func claimStrings(value any) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
func numericClaim(value any) (int64, bool) {
	switch n := value.(type) {
	case float64:
		return int64(n), true
	case json.Number:
		v, err := n.Int64()
		return v, err == nil
	}
	return 0, false
}
