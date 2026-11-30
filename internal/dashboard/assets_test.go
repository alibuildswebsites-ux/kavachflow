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
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `src="/app.js?v=20261115-chat-timeline-v2"`) || !strings.Contains(page.Body.String(), `href="/styles.css?v=20261115-chat-timeline-v2"`) {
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
	if !strings.Contains(asset.Body.String(), "/preview`)") || !strings.Contains(asset.Body.String(), "pre.textContent = preview.content") {
		t.Fatal("artifact preview is not fetched from the owner API and rendered as plain text")
	}
	if !strings.Contains(asset.Body.String(), "/api/sandbox-artifacts?limit=50") || !strings.Contains(asset.Body.String(), "/api/sandbox-artifacts/${encodeURIComponent(id)}/content") || !strings.Contains(asset.Body.String(), "Sandbox outputs") || !strings.Contains(asset.Body.String(), "sandbox-artifact-delete") || !strings.Contains(asset.Body.String(), "Retry deletion") {
		t.Fatal("owner dashboard does not expose raw sandbox artifact inventory, download, and deletion recovery")
	}
	if !strings.Contains(asset.Body.String(), "/verification/retry`, {})") || !strings.Contains(asset.Body.String(), "Retry verifier") {
		t.Fatal("task dashboard does not expose the owner-triggered verifier-only retry")
	}
}

func TestDashboardUsesNativeOwnerLoginAndDropdownFields(t *testing.T) {
	app := httptest.NewRecorder()
	Handler().ServeHTTP(app, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	for _, expected := range []string{
		"function asArray(value)", "overview?.tasks", "workerToolOptions",
		"permissionToolOperations", "permission-operation", "multiSelectOptions(workerToolOptions)",
		"callBudgetOptions(agent.max_llm_calls)", "id=\"permission-resource-options\"",
	} {
		if !strings.Contains(app.Body.String(), expected) {
			t.Errorf("dashboard app is missing collection guard/dropdown control %q", expected)
		}
	}
}

func TestDashboardEmbedsReferenceFontsAndFavicon(t *testing.T) {
	for _, path := range []string{"/favicon.svg", "/assets/fonts/inter-latin-variable.woff2", "/assets/fonts/instrument-serif-latin.woff2"} {
		recorder := httptest.NewRecorder()
		Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK || recorder.Body.Len() == 0 {
			t.Fatalf("asset %s: status=%d bytes=%d", path, recorder.Code, recorder.Body.Len())
		}
	}
}

func TestDashboardUsesResponsiveReferenceDesignSystem(t *testing.T) {
	page := httptest.NewRecorder()
	Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	for _, expected := range []string{"/favicon.svg", "data-theme=\"light\"", "id=\"sidebar-new-chat\"", "id=\"conversation-list\"", "id=\"sidebar-toggle\"", "id=\"sidebar-backdrop\"", "page-description", "theme-toggle", "SINGLE-OWNER CONSOLE"} {
		if !strings.Contains(page.Body.String(), expected) {
			t.Fatalf("dashboard shell is missing %q", expected)
		}
	}
	app := httptest.NewRecorder()
	Handler().ServeHTTP(app, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	for _, expected := range []string{"welcome-card", "renderDisconnectedView", "chat-empty-state", "function renderChat(poll = false)", "Message the parent orchestrator"} {
		if !strings.Contains(app.Body.String(), expected) {
			t.Fatalf("dashboard disconnected state is missing %q", expected)
		}
	}
	style := httptest.NewRecorder()
	Handler().ServeHTTP(style, httptest.NewRequest(http.MethodGet, "/styles.css", nil))
	for _, expected := range []string{"Instrument Serif", "font-family: \"Inter\"", "#faf9f6", "#191d1a", "prefers-reduced-motion", "max-width: 760px", "min-width: 761px", "min-height: 44px", "translate: 0 10px", "width: calc(100% - 24px)"} {
		if !strings.Contains(style.Body.String(), expected) {
			t.Fatalf("dashboard styles are missing %q", expected)
		}
	}
}

func TestDashboardExposesSingleOwnerOperationsWorkflows(t *testing.T) {
	app := httptest.NewRecorder()
	Handler().ServeHTTP(app, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	for _, expected := range []string{
		"create-agent-form", "Create paused worker", "agent-revoke", "agent-restore",
		"open-task-conversation", "archive-search", "release-claim", "proposal-review", "proposal-apply",
		"approval-status-filter", "memory-form", "memory-export", "skill-form", "permission-form",
		"research-search-form", "research-fetch-form", "/api/web/search", "/api/web/fetch", "/api/capabilities",
		"evidence-form", "evidence-verify-form", "audit-filter", "owner-dialog", "Not reported by overview API",
		"Estimated / reserved usage", "process-local and in-memory", "API reachable",
	} {
		if !strings.Contains(app.Body.String(), expected) {
			t.Errorf("dashboard app is missing single-owner workflow %q", expected)
		}
	}
}

func TestDashboardProvidesStructuralNavigationAndOperationalContext(t *testing.T) {
	page := httptest.NewRecorder()
	Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	for _, expected := range []string{
		`class="skip-link" href="#main-content"`,
		`class="nav-item active" data-view="overview" href="/overview"`,
		`class="nav-item" data-view="audit" href="/audit"`,
		`<button class="sidebar-new-chat" id="sidebar-new-chat"`,
		`<div id="conversation-list" class="conversation-list">`,
		`<button id="sidebar-toggle" class="icon-button sidebar-toggle"`,
		`id="main-content" tabindex="-1"`,
		`id="title" tabindex="-1"`,
		`id="refresh-view"`,
		`id="content" aria-busy="false"`,
	} {
		if !strings.Contains(page.Body.String(), expected) {
			t.Errorf("dashboard shell is missing structural accessibility feature %q", expected)
		}
	}
	app := httptest.NewRecorder()
	Handler().ServeHTTP(app, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	for _, expected := range []string{
		"function enhanceRenderedContent()", "Scrollable table", "focusPageHeading()",
		"Needs your attention", "Execution pipeline", "Recently updated tasks",
		"awaitingOwnerReview", "pendingApprovalItems", "hasUnsavedChanges",
		"beforeunload", "Refresh current view",
	} {
		if !strings.Contains(app.Body.String(), expected) {
			t.Errorf("dashboard app is missing structural workflow or interaction %q", expected)
		}
	}
	style := httptest.NewRecorder()
	Handler().ServeHTTP(style, httptest.NewRequest(http.MethodGet, "/styles.css", nil))
	for _, expected := range []string{
		".skip-link", ".overview-ops-grid", ".workflow-steps", ".table-wrap:focus-visible",
		"@media (max-width: 360px)", "max-height: 520px", "prefers-reduced-motion",
		"#content > .card", "background: var(--card);", "max-width: none;",
	} {
		if !strings.Contains(style.Body.String(), expected) {
			t.Errorf("dashboard styles are missing structural responsive rule %q", expected)
		}
	}
}

func TestDashboardChatFirstWorkspaceKeepsAgentWorkInsideOneConversation(t *testing.T) {
	page := httptest.NewRecorder()
	Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	for _, expected := range []string{
		`id="workspace-sidebar"`, `id="sidebar-new-chat"`, `id="conversation-list"`,
		`id="new-chat-topbar"`, `id="sidebar-toggle"`, `id="sidebar-backdrop"`,
		`<details class="sidebar-management">`, `id="content" aria-busy="false"`,
	} {
		if !strings.Contains(page.Body.String(), expected) {
			t.Errorf("chat-first shell is missing %q", expected)
		}
	}
	app := httptest.NewRecorder()
	Handler().ServeHTTP(app, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	for _, expected := range []string{
		`const targetPath = activeView === "chat" ? "/"`,
		`/api/tasks/${encodeURIComponent(requestedConversationID)}/conversation`,
		`function chatMessageEntry(message, snapshot, agents)`,
		`function chatTaskEntry(task, snapshot, agents, skills)`,
		`function chatActivityEntry(event, agents, snapshot, skills)`,
		`function chatParentSetupEntry(agents, skills, createdAt)`,
		`research.search.failed`, `research.page.open_failed`, `skill.install.failed`,
		`function chatApprovalEntry(approval, agents)`,
		`function drawConversationHistory(tasks)`,
		`setInterval(async () =>`, `3500`,
		`await post("/api/tasks", { objective })`,
	} {
		if !strings.Contains(app.Body.String(), expected) {
			t.Errorf("chat-first conversation workflow is missing %q", expected)
		}
	}
	style := httptest.NewRecorder()
	Handler().ServeHTTP(style, httptest.NewRequest(http.MethodGet, "/styles.css", nil))
	for _, expected := range []string{
		`.chat-shell`, `.chat-transcript`, `.chat-composer-frame`, `.conversation-history-item`,
		`.sidebar-open .sidebar`, `.main.is-chat-main`, `env(safe-area-inset-bottom)`,
		`font-family: "Instrument Serif", Georgia, serif`, `font-family: "Inter", ui-sans-serif, system-ui, sans-serif`, `.chat-agent-config`, `.chat-activity-card`,
	} {
		if !strings.Contains(style.Body.String(), expected) {
			t.Errorf("chat-first responsive design is missing %q", expected)
		}
	}
}
