package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alibuildswebsites-ux/kavachflow/internal/auth"
	"github.com/alibuildswebsites-ux/kavachflow/internal/controlplane"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/alibuildswebsites-ux/kavachflow/internal/webintel"
)

const apiTestPasswordHash = "scrypt$16384$8$1$Fyk_tmVOn-GAQhmb2cxpoA$7NIfIlmEDLvX7Fd0_UESVZHCLx7amhPiAchIbTfDWEA"

func newPasswordTestServer(t *testing.T, secure bool) (*Server, http.Handler) {
	t.Helper()
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	server.Environment = "production"
	server.SecureCookies = secure
	server.OwnerUsername = "ali"
	server.OwnerPasswordHash = apiTestPasswordHash
	server.PublicOrigin = "https://app.example"
	if err := server.SetSessionStore(auth.NewMemorySessionStore()); err != nil {
		t.Fatal(err)
	}
	return server, server.Handler(webintel.NewService(nil, nil), nil)
}

func TestPasswordLoginCreatesSecureCookieAndCSRFProtectedSession(t *testing.T) {
	server, handler := newPasswordTestServer(t, true)
	login := httptest.NewRequest(http.MethodPost, "/api/session/login", strings.NewReader(`{"username":"ali","password":"unit-test-password"}`))
	login.Header.Set("Content-Type", "application/json")
	login.Header.Set("Origin", "https://app.example")
	login.RemoteAddr = "127.0.0.1:2345"
	loginRecorder := httptest.NewRecorder()
	handler.ServeHTTP(loginRecorder, login)
	if loginRecorder.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", loginRecorder.Code, loginRecorder.Body.String())
	}
	cookies := loginRecorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected one session cookie, got %d", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != secureOwnerSessionCookie || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
		t.Fatalf("secure owner session cookie attributes incomplete: %+v", cookie)
	}
	var payload struct {
		Authenticated bool   `json:"authenticated"`
		CSRF          string `json:"csrf_token"`
		Subject       string `json:"subject"`
	}
	if err := json.Unmarshal(loginRecorder.Body.Bytes(), &payload); err != nil || !payload.Authenticated || payload.CSRF == "" || payload.Subject != "owner:ali" {
		t.Fatalf("login response=%+v err=%v", payload, err)
	}
	status := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	status.AddCookie(cookie)
	statusRecorder := httptest.NewRecorder()
	handler.ServeHTTP(statusRecorder, status)
	if statusRecorder.Code != http.StatusOK || !strings.Contains(statusRecorder.Body.String(), `"authenticated":true`) {
		t.Fatalf("session status=%d body=%s", statusRecorder.Code, statusRecorder.Body.String())
	}
	read := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	read.AddCookie(cookie)
	readRecorder := httptest.NewRecorder()
	handler.ServeHTTP(readRecorder, read)
	if readRecorder.Code != http.StatusOK {
		t.Fatalf("authenticated read status=%d body=%s", readRecorder.Code, readRecorder.Body.String())
	}
	mutation := httptest.NewRequest(http.MethodPost, "/api/permissions", strings.NewReader(`{"agent_id":"parent-orchestrator","tool":"terminal","resource":"workspace","operation":"execute","effect":"deny"}`))
	mutation.AddCookie(cookie)
	mutation.Header.Set("Content-Type", "application/json")
	mutationRecorder := httptest.NewRecorder()
	handler.ServeHTTP(mutationRecorder, mutation)
	if mutationRecorder.Code != http.StatusForbidden {
		t.Fatalf("mutation without CSRF status=%d, want forbidden", mutationRecorder.Code)
	}
	mutation = httptest.NewRequest(http.MethodPost, "/api/permissions", strings.NewReader(`{"agent_id":"parent-orchestrator","tool":"terminal","resource":"workspace","operation":"execute","effect":"deny"}`))
	mutation.AddCookie(cookie)
	mutation.Header.Set("Content-Type", "application/json")
	mutation.Header.Set("X-CSRF-Token", payload.CSRF)
	mutationRecorder = httptest.NewRecorder()
	handler.ServeHTTP(mutationRecorder, mutation)
	if mutationRecorder.Code != http.StatusCreated {
		t.Fatalf("mutation with CSRF status=%d body=%s", mutationRecorder.Code, mutationRecorder.Body.String())
	}
	logout := httptest.NewRequest(http.MethodPost, "/api/session/logout", nil)
	logout.AddCookie(cookie)
	logout.Header.Set("X-CSRF-Token", payload.CSRF)
	logoutRecorder := httptest.NewRecorder()
	handler.ServeHTTP(logoutRecorder, logout)
	if logoutRecorder.Code != http.StatusNoContent {
		t.Fatalf("logout status=%d body=%s", logoutRecorder.Code, logoutRecorder.Body.String())
	}
	if _, found, err := server.Sessions.Lookup(logout.Context(), cookie.Value); err != nil || found {
		t.Fatalf("session still exists after logout; found=%v err=%v", found, err)
	}
}

func TestPasswordLoginRejectsWrongCredentialsAndCrossOrigin(t *testing.T) {
	_, handler := newPasswordTestServer(t, true)
	for _, test := range []struct {
		name, body, origin string
		want               int
	}{
		{name: "wrong password", body: `{"username":"ali","password":"wrong"}`, origin: "https://app.example", want: http.StatusUnauthorized},
		{name: "wrong username", body: `{"username":"other","password":"unit-test-password"}`, origin: "https://app.example", want: http.StatusUnauthorized},
		{name: "cross origin", body: `{"username":"ali","password":"unit-test-password"}`, origin: "https://evil.example", want: http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/session/login", strings.NewReader(test.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", test.origin)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)
			if recorder.Code != test.want {
				t.Fatalf("status=%d body=%s want=%d", recorder.Code, recorder.Body.String(), test.want)
			}
		})
	}
}

func TestSecureCookieCanBeEnabledBehindDevelopmentModeReverseProxy(t *testing.T) {
	_, handler := newPasswordTestServer(t, false)
	request := httptest.NewRequest(http.MethodPost, "/api/session/login", strings.NewReader(`{"username":"ali","password":"unit-test-password"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://app.example")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	cookie := recorder.Result().Cookies()[0]
	if cookie.Name != ownerSessionCookie || cookie.Secure {
		t.Fatalf("unexpected non-secure test cookie: %+v", cookie)
	}
}
