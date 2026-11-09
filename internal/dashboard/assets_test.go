package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerServesControlPlaneDashboard(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "KavachFlow Control Plane") {
		t.Fatal("dashboard title missing")
	}
}

func TestHandlerSupportsDashboardDeepLinks(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/approvals", nil)
	Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "KavachFlow Control Plane") {
		t.Fatalf("deep link status=%d", recorder.Code)
	}
}

func TestDashboardLoadsExternalAssetsWithoutPersistentTokenStorage(t *testing.T) {
	page := httptest.NewRecorder()
	Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `src="/app.js"`) || !strings.Contains(page.Body.String(), `href="/styles.css"`) {
		t.Fatalf("dashboard page did not load external assets: status=%d", page.Code)
	}
	if strings.Contains(page.Body.String(), "<script>") || strings.Contains(page.Body.String(), "<style>") {
		t.Fatal("dashboard contains inline script or style blocks")
	}
	asset := httptest.NewRecorder()
	Handler().ServeHTTP(asset, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	if asset.Code != http.StatusOK {
		t.Fatalf("app.js status = %d", asset.Code)
	}
	if strings.Contains(asset.Body.String(), `localStorage.setItem("kavachflow-owner-token"`) || !strings.Contains(asset.Body.String(), `localStorage.removeItem("kavachflow-owner-token")`) {
		t.Fatal("dashboard token persistence cleanup is missing or token is stored")
	}
	if strings.Contains(asset.Body.String(), "Authorization") || !strings.Contains(asset.Body.String(), "/api/session/login") || !strings.Contains(asset.Body.String(), "X-CSRF-Token") {
		t.Fatal("dashboard is not using the server session and CSRF flow")
	}
}
