package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestOIDCLoginUsesStatePKCEAndConsumesCallbackOnce(t *testing.T) {
	const providerURL = "https://issuer.example"
	var authorizationURL string
	client := &http.Client{Transport: oidcLoginTestTransport{t: t, authorizationURL: &authorizationURL}}
	login, err := NewOIDCLogin(providerURL, "client", "client-secret", "https://app.example/api/session/callback", NewMemorySessionStore(), client)
	if err != nil {
		t.Fatal(err)
	}
	authorizationURL, state, err := login.BeginAuthorization(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(authorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if query.Get("response_type") != "code" || query.Get("scope") != "openid" || query.Get("client_id") != "client" || query.Get("state") != state || query.Get("nonce") == "" || query.Get("code_challenge_method") != "S256" || len(query.Get("code_challenge")) != 43 || query.Get("realm") != "team" {
		t.Fatalf("authorization request has missing security parameters: %v", query)
	}
	if _, _, err := login.Exchange(context.Background(), "authorization-code", state, "different-state"); err == nil {
		t.Fatal("callback with mismatched state was accepted")
	}
	idToken, nonce, err := login.Exchange(context.Background(), "authorization-code", state, state)
	if err != nil || idToken != "signed-id-token" || nonce != query.Get("nonce") {
		t.Fatalf("authorization-code exchange = token %q nonce %q err %v", idToken, nonce, err)
	}
	if _, _, err := login.Exchange(context.Background(), "authorization-code", state, state); err == nil {
		t.Fatal("OIDC authorization state was reusable")
	}
}

type oidcLoginTestTransport struct {
	t                *testing.T
	authorizationURL *string
}

func (transport oidcLoginTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	var body string
	status := http.StatusOK
	switch request.URL.Path {
	case "/.well-known/openid-configuration":
		body = `{"issuer":"https://issuer.example","authorization_endpoint":"https://issuer.example/authorize?realm=team","token_endpoint":"https://issuer.example/token"}`
	case "/token":
		if user, password, ok := request.BasicAuth(); !ok || user != "client" || password != "client-secret" {
			transport.t.Errorf("client authentication = %q %q %v", user, password, ok)
		}
		requestBody, _ := io.ReadAll(request.Body)
		form, err := url.ParseQuery(string(requestBody))
		if err != nil || form.Get("grant_type") != "authorization_code" || form.Get("code") != "authorization-code" || form.Get("redirect_uri") != "https://app.example/api/session/callback" {
			transport.t.Errorf("token request form = %s, err=%v", requestBody, err)
		}
		verifier := form.Get("code_verifier")
		digest := sha256.Sum256([]byte(verifier))
		challenge := base64.RawURLEncoding.EncodeToString(digest[:])
		parsed, _ := url.Parse(*transport.authorizationURL)
		if verifier == "" || challenge != parsed.Query().Get("code_challenge") {
			transport.t.Errorf("PKCE verifier did not match challenge")
		}
		body = `{"id_token":"signed-id-token"}`
	default:
		status = http.StatusNotFound
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
}

func TestNewOIDCLoginRejectsUnsafeConfiguration(t *testing.T) {
	store := NewMemorySessionStore()
	for _, config := range [][4]string{
		{"http://issuer.example", "client", "secret", "https://app.example/callback"},
		{"https://issuer.example", "client", "", "https://app.example/callback"},
		{"https://issuer.example", "client", "secret", "http://app.example/callback"},
	} {
		if _, err := NewOIDCLogin(config[0], config[1], config[2], config[3], store, nil); err == nil {
			t.Fatalf("unsafe OIDC login config accepted: %#v", config)
		}
	}
}
