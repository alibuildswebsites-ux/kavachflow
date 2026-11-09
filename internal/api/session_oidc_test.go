package api

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kavachflow/kavachflow/internal/auth"
	"github.com/kavachflow/kavachflow/internal/controlplane"
	"github.com/kavachflow/kavachflow/internal/platform"
	"github.com/kavachflow/kavachflow/internal/webintel"
)

func TestOIDCSessionLoginCallbackMFAAndMutationCSRF(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://idp.example"
	nonce := ""
	includeOTP := true
	transport := oidcSessionTransport{key: key, nonce: &nonce, includeOTP: &includeOTP}
	client := &http.Client{Transport: transport}
	verifier, err := auth.NewVerifierWithSubjects(issuer, "kavachflow-client", []string{"owner-subject"}, client)
	if err != nil {
		t.Fatal(err)
	}
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	server.Environment = "production"
	server.AllowDevelopmentSessions = false
	server.PublicOrigin = "https://app.example"
	server.OIDC = verifier
	server.RequiredMFAClaim = "amr"
	server.RequiredMFAValue = "otp"
	sessionStore := auth.NewMemorySessionStore()
	server.Sessions, err = auth.NewSessionManager(sessionStore)
	if err != nil {
		t.Fatal(err)
	}
	server.OIDCLogin, err = auth.NewOIDCLogin(issuer, "kavachflow-client", "client-secret", server.PublicOrigin+"/api/session/callback", sessionStore, client)
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler(webintel.NewService(nil, nil), nil)

	login := httptest.NewRequest(http.MethodGet, "/api/session/login", nil)
	loginRecorder := httptest.NewRecorder()
	handler.ServeHTTP(loginRecorder, login)
	if loginRecorder.Code != http.StatusFound {
		t.Fatalf("OIDC login status=%d body=%s", loginRecorder.Code, loginRecorder.Body.String())
	}
	authorization, err := url.Parse(loginRecorder.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	nonce = authorization.Query().Get("nonce")
	state := authorization.Query().Get("state")
	if nonce == "" || state == "" {
		t.Fatalf("OIDC authorization URL missing nonce/state: %s", authorization)
	}
	var stateCookie *http.Cookie
	for _, cookie := range loginRecorder.Result().Cookies() {
		if cookie.Name == secureOIDCStateCookie {
			stateCookie = cookie
		}
	}
	if stateCookie == nil || !stateCookie.HttpOnly || !stateCookie.Secure || stateCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("OIDC state cookie attributes are incomplete: %+v", stateCookie)
	}

	callback := httptest.NewRequest(http.MethodGet, "/api/session/callback?code=authorization-code&state="+url.QueryEscape(state), nil)
	callback.AddCookie(stateCookie)
	callbackRecorder := httptest.NewRecorder()
	handler.ServeHTTP(callbackRecorder, callback)
	if callbackRecorder.Code != http.StatusSeeOther || callbackRecorder.Header().Get("Location") != "/" {
		t.Fatalf("OIDC callback status=%d location=%q body=%s", callbackRecorder.Code, callbackRecorder.Header().Get("Location"), callbackRecorder.Body.String())
	}
	var ownerCookie *http.Cookie
	for _, cookie := range callbackRecorder.Result().Cookies() {
		if cookie.Name == secureOwnerSessionCookie {
			ownerCookie = cookie
		}
	}
	if ownerCookie == nil || !ownerCookie.HttpOnly || !ownerCookie.Secure || ownerCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("owner session cookie attributes are incomplete: %+v", ownerCookie)
	}

	status := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	status.AddCookie(ownerCookie)
	statusRecorder := httptest.NewRecorder()
	handler.ServeHTTP(statusRecorder, status)
	var session struct {
		Authenticated bool   `json:"authenticated"`
		CSRF          string `json:"csrf_token"`
	}
	if err := json.Unmarshal(statusRecorder.Body.Bytes(), &session); err != nil || !session.Authenticated || session.CSRF == "" {
		t.Fatalf("session endpoint response=%+v err=%v body=%s", session, err, statusRecorder.Body.String())
	}

	mutation := httptest.NewRequest(http.MethodPost, "/api/permissions", strings.NewReader(`{"agent_id":"parent-orchestrator","tool":"terminal","resource":"workspace","operation":"execute","effect":"deny"}`))
	mutation.AddCookie(ownerCookie)
	mutation.Header.Set("X-CSRF-Token", session.CSRF)
	mutationRecorder := httptest.NewRecorder()
	handler.ServeHTTP(mutationRecorder, mutation)
	if mutationRecorder.Code != http.StatusCreated {
		t.Fatalf("MFA-authenticated CSRF-protected mutation status=%d body=%s", mutationRecorder.Code, mutationRecorder.Body.String())
	}
	server.RequiredMFAValue = "hardware-key"
	policyChanged := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	policyChanged.AddCookie(ownerCookie)
	policyChangedRecorder := httptest.NewRecorder()
	handler.ServeHTTP(policyChangedRecorder, policyChanged)
	if policyChangedRecorder.Code != http.StatusUnauthorized {
		t.Fatalf("session survived changed MFA policy: status=%d", policyChangedRecorder.Code)
	}
	server.RequiredMFAValue = "otp"

	includeOTP = false
	secondLogin := httptest.NewRecorder()
	handler.ServeHTTP(secondLogin, httptest.NewRequest(http.MethodGet, "/api/session/login", nil))
	secondAuthorization, err := url.Parse(secondLogin.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	var secondStateCookie *http.Cookie
	for _, cookie := range secondLogin.Result().Cookies() {
		if cookie.Name == secureOIDCStateCookie {
			secondStateCookie = cookie
		}
	}
	if secondStateCookie == nil {
		t.Fatal("second OIDC state cookie missing")
	}
	secondCallback := httptest.NewRequest(http.MethodGet, "/api/session/callback?code=authorization-code&state="+url.QueryEscape(secondAuthorization.Query().Get("state")), nil)
	secondCallback.AddCookie(secondStateCookie)
	secondCallbackRecorder := httptest.NewRecorder()
	handler.ServeHTTP(secondCallbackRecorder, secondCallback)
	if secondCallbackRecorder.Code != http.StatusUnauthorized {
		t.Fatalf("callback without configured MFA assurance status=%d body=%s", secondCallbackRecorder.Code, secondCallbackRecorder.Body.String())
	}
	for _, cookie := range secondCallbackRecorder.Result().Cookies() {
		if cookie.Name == secureOwnerSessionCookie && cookie.MaxAge >= 0 {
			t.Fatal("session was issued without the configured MFA claim")
		}
	}
	createdSessions := 0
	for _, event := range store.AuditEvents() {
		if event.Action == "owner.session.created" {
			createdSessions++
		}
	}
	if createdSessions != 1 {
		t.Fatalf("session created audit count=%d after one MFA failure; want 1", createdSessions)
	}
}

type oidcSessionTransport struct {
	key        *rsa.PrivateKey
	nonce      *string
	includeOTP *bool
}

func (transport oidcSessionTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	status := http.StatusOK
	var body string
	switch request.URL.Path {
	case "/.well-known/openid-configuration":
		body = `{"issuer":"https://idp.example","jwks_uri":"https://idp.example/jwks","authorization_endpoint":"https://idp.example/authorize","token_endpoint":"https://idp.example/token"}`
	case "/jwks":
		modulus := base64.RawURLEncoding.EncodeToString(transport.key.N.Bytes())
		exponent := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(transport.key.E)).Bytes())
		data, _ := json.Marshal(map[string]any{"keys": []any{map[string]string{"kid": "key-1", "kty": "RSA", "alg": "RS256", "use": "sig", "n": modulus, "e": exponent}}})
		body = string(data)
	case "/token":
		if user, password, ok := request.BasicAuth(); !ok || user != "kavachflow-client" || password != "client-secret" {
			return responseForTest(request, http.StatusUnauthorized, `{}`), nil
		}
		methods := []string{"pwd"}
		if *transport.includeOTP {
			methods = append(methods, "otp")
		}
		claims := map[string]any{"iss": "https://idp.example", "sub": "owner-subject", "aud": "kavachflow-client", "iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix(), "nonce": *transport.nonce, "amr": methods}
		idToken, err := signIDToken(transport.key, claims)
		if err != nil {
			return nil, err
		}
		data, _ := json.Marshal(map[string]string{"id_token": idToken})
		body = string(data)
	default:
		status = http.StatusNotFound
		body = `{}`
	}
	return responseForTest(request, status, body), nil
}

func responseForTest(request *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: request}
}

func signIDToken(key *rsa.PrivateKey, claims map[string]any) (string, error) {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "key-1"})
	payload, _ := json.Marshal(claims)
	encode := base64.RawURLEncoding.EncodeToString
	message := encode(header) + "." + encode(payload)
	digest := sha256.Sum256([]byte(message))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return message + "." + encode(signature), nil
}
