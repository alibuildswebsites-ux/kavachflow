package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kavachflow/kavachflow/internal/auth"
	"github.com/kavachflow/kavachflow/internal/controlplane"
	"github.com/kavachflow/kavachflow/internal/platform"
	"github.com/kavachflow/kavachflow/internal/webintel"
)

func TestDashboardOwnerSessionUsesHTTPOnlyCookieAndCSRF(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	server.Environment = "development"
	server.AllowDevelopmentSessions = true
	if err := server.SetSessionStore(auth.NewMemorySessionStore()); err != nil {
		t.Fatal(err)
	}
	handler := server.Handler(webintel.NewService(nil, nil), nil)

	login := httptest.NewRequest(http.MethodGet, "/api/session/login", nil)
	loginRecorder := httptest.NewRecorder()
	handler.ServeHTTP(loginRecorder, login)
	if loginRecorder.Code != http.StatusSeeOther {
		t.Fatalf("login status=%d body=%s", loginRecorder.Code, loginRecorder.Body.String())
	}
	cookie := loginRecorder.Result().Cookies()[0]
	if cookie.Name != ownerSessionCookie || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
		t.Fatalf("owner cookie attributes are incomplete: %+v", cookie)
	}

	status := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	status.AddCookie(cookie)
	statusRecorder := httptest.NewRecorder()
	handler.ServeHTTP(statusRecorder, status)
	var session struct {
		Authenticated bool   `json:"authenticated"`
		CSRF          string `json:"csrf_token"`
	}
	if err := json.Unmarshal(statusRecorder.Body.Bytes(), &session); err != nil || !session.Authenticated || session.CSRF == "" {
		t.Fatalf("session status=%+v err=%v", session, err)
	}

	read := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	read.AddCookie(cookie)
	readRecorder := httptest.NewRecorder()
	handler.ServeHTTP(readRecorder, read)
	if readRecorder.Code != http.StatusOK {
		t.Fatalf("session-authenticated read status=%d body=%s", readRecorder.Code, readRecorder.Body.String())
	}

	mutation := func(csrf string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/permissions", strings.NewReader(`{"agent_id":"parent-orchestrator","tool":"terminal","resource":"workspace","operation":"execute","effect":"deny"}`))
		request.AddCookie(cookie)
		request.Header.Set("Content-Type", "application/json")
		if csrf != "" {
			request.Header.Set("X-CSRF-Token", csrf)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}
	if got := mutation("").Code; got != http.StatusForbidden {
		t.Fatalf("mutation without CSRF token status=%d, want forbidden", got)
	}
	if got := mutation(session.CSRF).Code; got != http.StatusCreated {
		t.Fatalf("mutation with CSRF token status=%d, want created", got)
	}

	logout := httptest.NewRequest(http.MethodPost, "/api/session/logout", nil)
	logout.AddCookie(cookie)
	logout.Header.Set("X-CSRF-Token", session.CSRF)
	logoutRecorder := httptest.NewRecorder()
	handler.ServeHTTP(logoutRecorder, logout)
	if logoutRecorder.Code != http.StatusNoContent {
		t.Fatalf("logout status=%d body=%s", logoutRecorder.Code, logoutRecorder.Body.String())
	}
	for _, action := range []string{"owner.session.created", "owner.session.revoked"} {
		found := false
		for _, event := range store.AuditEvents() {
			if event.Action == action {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing audit event %q", action)
		}
	}
	readAfterLogout := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	readAfterLogout.AddCookie(cookie)
	readAfterLogoutRecorder := httptest.NewRecorder()
	handler.ServeHTTP(readAfterLogoutRecorder, readAfterLogout)
	if readAfterLogoutRecorder.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session access status=%d, want unauthorized", readAfterLogoutRecorder.Code)
	}
}

func TestProductionSessionCookieIsSecureAndOriginRequiresHTTPS(t *testing.T) {
	recorder := httptest.NewRecorder()
	setOwnerSessionCookie(recorder, "opaque-value", time.Now().Add(time.Hour), true)
	cookie := recorder.Result().Cookies()[0]
	if cookie.Name != secureOwnerSessionCookie || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
		t.Fatalf("production cookie attributes are incomplete: %+v", cookie)
	}
	if !IsValidHTTPSOrigin("https://kavachflow.example") || IsValidHTTPSOrigin("http://kavachflow.example") || IsValidHTTPSOrigin("https://kavachflow.example/path") {
		t.Fatal("public origin validation accepted a non-HTTPS or non-origin URL")
	}
}

func TestDevelopmentDashboardSessionRequiresExplicitSafeBinding(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	server.Environment = "development"
	server.AllowDevelopmentSessions = false
	recorder := httptest.NewRecorder()
	server.Handler(webintel.NewService(nil, nil), nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/session/login", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled development session login status=%d, want service unavailable", recorder.Code)
	}
}
