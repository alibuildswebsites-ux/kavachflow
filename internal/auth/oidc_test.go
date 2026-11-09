package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestNewVerifierRequiresHTTPSAndAudience(t *testing.T) {
	if _, err := NewVerifierWithSubjects("http://issuer.example", "aud", []string{"owner"}, nil); err == nil {
		t.Fatal("HTTP issuer was accepted")
	}
	if _, err := NewVerifierWithSubjects("https://issuer.example", "", []string{"owner"}, nil); err == nil {
		t.Fatal("empty audience was accepted")
	}
	if _, err := NewVerifier("https://issuer.example", "aud", nil); err == nil {
		t.Fatal("constructor without an owner allowlist was accepted")
	}
}

func TestNewVerifierRequiresNonEmptyOwnerAllowlist(t *testing.T) {
	if _, err := NewVerifierWithSubjects("https://issuer.example", "aud", nil, nil); err == nil {
		t.Fatal("empty owner allowlist accepted")
	}
	if _, err := NewVerifierWithSubjects("https://issuer.example", "aud", []string{"", "  "}, nil); err == nil {
		t.Fatal("blank owner allowlist accepted")
	}
	if _, err := NewVerifierWithSubjects("https://issuer.example", "aud", []string{"owner-123"}, nil); err != nil {
		t.Fatalf("valid owner allowlist rejected: %v", err)
	}
}

func TestClaimHelpers(t *testing.T) {
	if got := claimStrings([]any{"a", "b"}); len(got) != 2 {
		t.Fatalf("audience = %#v", got)
	}
	if value, ok := numericClaim(float64(42)); !ok || value != 42 {
		t.Fatalf("numeric claim = %d, %v", value, ok)
	}
}

func TestVerifierRequiresSignatureAudienceAndOwnerSubject(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://issuer.example"
	n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
	jwks, _ := json.Marshal(map[string]any{"keys": []any{map[string]string{"kid": "key-1", "kty": "RSA", "alg": "RS256", "use": "sig", "n": n, "e": e}}})
	client := &http.Client{Transport: staticOIDCTransport{jwks: jwks}}
	verifier, err := NewVerifierWithSubjects(issuer, "kavachflow", []string{"owner-1"}, client)
	if err != nil {
		t.Fatal(err)
	}
	valid := signedTestToken(t, key, map[string]any{"iss": issuer, "sub": "owner-1", "aud": "kavachflow", "exp": time.Now().Add(time.Minute).Unix()})
	if claims, err := verifier.Verify(context.Background(), valid); err != nil || claims.Subject != "owner-1" {
		t.Fatalf("valid owner token failed: %#v, %v", claims, err)
	}
	if !verifier.AllowsSubject("owner-1") || verifier.AllowsSubject("other") {
		t.Fatal("owner subject allowlist lookup is incorrect")
	}
	withNonce := signedTestToken(t, key, map[string]any{"iss": issuer, "sub": "owner-1", "aud": "kavachflow", "iat": time.Now().Unix(), "nonce": "nonce-1", "amr": []string{"pwd", "otp"}, "exp": time.Now().Add(time.Minute).Unix()})
	claims, err := verifier.VerifyWithNonce(context.Background(), withNonce, "nonce-1")
	if err != nil || !HasClaimValue(claims, "amr", "otp") || HasClaimValue(claims, "amr", "mfa") {
		t.Fatalf("nonce/MFA claim verification failed: claims=%#v err=%v", claims, err)
	}
	if _, err := verifier.VerifyWithNonce(context.Background(), withNonce, "wrong-nonce"); err == nil {
		t.Fatal("ID token with wrong nonce was accepted")
	}
	for _, claims := range []map[string]any{
		{"iss": issuer, "sub": "other", "aud": "kavachflow", "exp": time.Now().Add(time.Minute).Unix()},
		{"iss": issuer, "sub": "owner-1", "aud": "other", "exp": time.Now().Add(time.Minute).Unix()},
		{"iss": issuer, "sub": "owner-1", "aud": []string{"kavachflow", "other"}, "azp": "other", "exp": time.Now().Add(time.Minute).Unix()},
	} {
		if _, err := verifier.Verify(context.Background(), signedTestToken(t, key, claims)); err == nil {
			t.Fatalf("unauthorized claims accepted: %#v", claims)
		}
	}
}

type staticOIDCTransport struct{ jwks []byte }

func (t staticOIDCTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body := `{"jwks_uri":"https://issuer.example/jwks"}`
	if request.URL.Path == "/jwks" {
		body = string(t.jwks)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
}

func signedTestToken(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "key-1"})
	payload, _ := json.Marshal(claims)
	encode := base64.RawURLEncoding.EncodeToString
	message := encode(header) + "." + encode(payload)
	digest := sha256.Sum256([]byte(message))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(fmt.Errorf("sign test token: %w", err))
	}
	return message + "." + encode(signature)
}
