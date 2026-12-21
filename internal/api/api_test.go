package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/controlplane"
	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/alibuildswebsites-ux/kavachflow/internal/queue"
	"github.com/alibuildswebsites-ux/kavachflow/internal/sandbox"
	"github.com/alibuildswebsites-ux/kavachflow/internal/webintel"
)

// Tests opt into the development bearer credential explicitly. Production code
// no longer supplies a built-in, publicly guessable owner token.
func TestMain(m *testing.M) {
	previous, hadPrevious := os.LookupEnv("KAVACHFLOW_OWNER_TOKEN")
	if err := os.Setenv("KAVACHFLOW_OWNER_TOKEN", "dev-owner-token"); err != nil {
		panic(err)
	}
	code := m.Run()
	if hadPrevious {
		_ = os.Setenv("KAVACHFLOW_OWNER_TOKEN", previous)
	} else {
		_ = os.Unsetenv("KAVACHFLOW_OWNER_TOKEN")
	}
	os.Exit(code)
}

func TestHealthAndReadinessAreUnauthenticatedAndReadinessFailsClosed(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	server.Environment = "production"
	server.SetReadinessCheck(func(context.Context) error { return errors.New("private dependency detail") })
	handler := server.Handler(webintel.NewService(nil, nil), nil)

	for _, tc := range []struct {
		path string
		want int
	}{{"/healthz", http.StatusOK}, {"/readyz", http.StatusServiceUnavailable}} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if recorder.Code != tc.want {
			t.Fatalf("%s status = %d, want %d", tc.path, recorder.Code, tc.want)
		}
		if strings.Contains(recorder.Body.String(), "private dependency detail") {
			t.Fatalf("%s leaked dependency error: %s", tc.path, recorder.Body.String())
		}
	}
}

type testDispatcher struct {
	events []queue.Event
	err    error
}

type auditFailureRepository struct {
	platform.Repository
}

func (auditFailureRepository) AppendAuditContext(context.Context, platform.AuditEvent) error {
	return errors.New("injected audit persistence failure")
}

func (d *testDispatcher) Publish(_ context.Context, event queue.Event) (string, error) {
	if d.err != nil {
		return "", d.err
	}
	d.events = append(d.events, event)
	return "1-0", nil
}

func testHandler() http.Handler {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	quota := controlplane.NewQuotaManager()
	quota.Configure("development", 10, 1000, 10)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), quota, controlplane.NewSkillRegistry(store))
	return server.Handler(webintel.NewService(nil, nil), nil)
}

func TestMutationRequiresOwner(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(`{"objective":"test"}`))
	recorder := httptest.NewRecorder()
	testHandler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want unauthorized", recorder.Code)
	}
}

func TestReadRequiresOwner(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	recorder := httptest.NewRecorder()
	testHandler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want unauthorized", recorder.Code)
	}
}

func TestOwnerBearerTokenIsExplicitAndDevelopmentOnly(t *testing.T) {
	newServer := func() *Server {
		store := platform.NewStore()
		policy := controlplane.NewPolicyEngine(store)
		return NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	}
	request := func(server *Server) int {
		req := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
		req.Header.Set("Authorization", "Bearer dev-owner-token")
		recorder := httptest.NewRecorder()
		server.Handler(webintel.NewService(nil, nil), nil).ServeHTTP(recorder, req)
		return recorder.Code
	}
	t.Setenv("KAVACHFLOW_OWNER_TOKEN", "")
	if got := request(newServer()); got != http.StatusUnauthorized {
		t.Fatalf("implicit development token status=%d, want unauthorized", got)
	}
	t.Setenv("KAVACHFLOW_OWNER_TOKEN", "dev-owner-token")
	if got := request(newServer()); got != http.StatusOK {
		t.Fatalf("explicit development token status=%d, want OK", got)
	}
	server := newServer()
	server.Environment = "production"
	if got := request(server); got != http.StatusUnauthorized {
		t.Fatalf("production bearer-token fallback status=%d, want unauthorized", got)
	}
}

func TestUnauthenticatedAPIRequestsAreDenied(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	quota := controlplane.NewQuotaManager()
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), quota, controlplane.NewSkillRegistry(store))
	server.Environment = "production"
	req := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	recorder := httptest.NewRecorder()
	server.Handler(webintel.NewService(nil, nil), nil).ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want unauthorized", recorder.Code)
	}
}

func TestPublicConfigExposesOnlyAllowedWorkerModels(t *testing.T) {
	t.Setenv("KAVACHFLOW_ENV", "development")
	t.Setenv("KAVACHFLOW_AGENT_MODEL", "gemini-3.5-flash-lite")
	t.Setenv("KAVACHFLOW_ALLOWED_WORKER_MODELS", "gemini-2.5-flash,gemini-2.5-flash-lite")
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	server.Handler(webintel.NewService(nil, nil), nil).ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("config status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var config struct {
		Default string   `json:"default_worker_model"`
		Models  []string `json:"allowed_worker_models"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &config); err != nil {
		t.Fatal(err)
	}
	if config.Default != "gemini-3.5-flash-lite" || len(config.Models) != 3 || config.Models[0] != config.Default {
		t.Fatalf("unexpected public worker model config: %+v", config)
	}
}

func TestEmptyCollectionResponsesAreJSONArrays(t *testing.T) {
	t.Setenv("KAVACHFLOW_ENV", "development")
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	request := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer dev-owner-token")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, recorder.Code, recorder.Body.String())
		}
		return recorder
	}
	var overview map[string]json.RawMessage
	if err := json.Unmarshal(request("/api/overview").Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"agents", "tasks", "approvals", "capabilities"} {
		var values []json.RawMessage
		if err := json.Unmarshal(overview[key], &values); err != nil || values == nil {
			t.Fatalf("overview.%s must be a JSON array, got %s (err=%v)", key, overview[key], err)
		}
	}
	for _, path := range []string{"/api/tasks", "/api/approvals", "/api/skills", "/api/permissions", "/api/memory", "/api/audit"} {
		var values []json.RawMessage
		body := request(path).Body.Bytes()
		if err := json.Unmarshal(body, &values); err != nil || values == nil {
			t.Fatalf("GET %s must return a JSON array, got %s (err=%v)", path, body, err)
		}
	}
}

func TestOwnerCanCreateTask(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(`{"objective":"test"}`))
	req.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	testHandler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestOwnerPermissionChangeWritesAudit(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	request := httptest.NewRequest(http.MethodPost, "/api/permissions", strings.NewReader(`{"agent_id":"parent-orchestrator","tool":"terminal","resource":"workspace","operation":"execute","effect":"deny"}`))
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	server.Handler(webintel.NewService(nil, nil), nil).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("permission write status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	for _, event := range store.AuditEvents() {
		if event.Action == "permission.changed" && event.AgentID == "parent-orchestrator" && event.Resource == "workspace" && event.Result == "deny" {
			return
		}
	}
	t.Fatal("permission mutation has no matching audit event")
}

func TestOwnerAgentMemoryAndSkillMutationsAreAudited(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	server.AllowedWorkerModels = append(server.AllowedWorkerModels, "test")
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	doRequest := func(method, path, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer dev-owner-token")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}
	agentResponse := doRequest(http.MethodPost, "/api/agents", `{"name":"worker","role":"worker","model":"test"}`)
	if agentResponse.Code != http.StatusCreated {
		t.Fatalf("agent create status=%d body=%s", agentResponse.Code, agentResponse.Body.String())
	}
	var agent platform.Agent
	if err := json.Unmarshal(agentResponse.Body.Bytes(), &agent); err != nil || agent.ID == "" {
		t.Fatalf("agent response = %+v, err=%v", agent, err)
	}
	memoryResponse := doRequest(http.MethodPost, "/api/memory", `{"scope":"workspace","category":"fact","content":"Use explicit repository transactions."}`)
	if memoryResponse.Code != http.StatusCreated {
		t.Fatalf("memory create status=%d body=%s", memoryResponse.Code, memoryResponse.Body.String())
	}
	var memory platform.MemoryRecord
	if err := json.Unmarshal(memoryResponse.Body.Bytes(), &memory); err != nil || memory.ID == "" {
		t.Fatalf("memory response = %+v, err=%v", memory, err)
	}
	deleteResponse := doRequest(http.MethodDelete, "/api/memory/"+memory.ID, "")
	if deleteResponse.Code != http.StatusNoContent {
		t.Fatalf("memory delete status=%d body=%s", deleteResponse.Code, deleteResponse.Body.String())
	}
	skillResponse := doRequest(http.MethodPost, "/api/skills", `{"name":"review","source_url":"https://example.com/skill","commit_sha":"abc123","content_hash":"sha256:abc","version":"1","security_status":"passed","compatibility":"installed:forged"}`)
	if skillResponse.Code != http.StatusCreated {
		t.Fatalf("skill create status=%d body=%s", skillResponse.Code, skillResponse.Body.String())
	}
	var skill platform.Skill
	if err := json.Unmarshal(skillResponse.Body.Bytes(), &skill); err != nil || skill.ID == "" {
		t.Fatalf("skill response = %+v, err=%v", skill, err)
	}
	if skill.SecurityStatus != "pending" || skill.Compatibility != "manual-registration-only" {
		t.Fatalf("manual registration must never mark a source installed or scan-passing: %+v", skill)
	}
	want := map[string]bool{"agent.created": false, "memory.created": false, "memory.deleted": false, "skill.registered": false}
	for _, event := range store.AuditEvents() {
		if _, ok := want[event.Action]; ok {
			want[event.Action] = true
		}
	}
	for action, found := range want {
		if !found {
			t.Errorf("missing audit event %q", action)
		}
	}
}

func TestOwnerKillSwitchAndAgentRevocationAreAudited(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	quota := controlplane.NewQuotaManager()
	agent := store.CreateAgent(platform.Agent{Name: "revocation-target", Role: "worker"})
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), quota, controlplane.NewSkillRegistry(store))
	server.SetGateway(controlplane.NewExecutionGateway(store, policy, server.Approvals, quota))
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	doRequest := func(path, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer dev-owner-token")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}
	if response := doRequest("/api/control/kill-switch", `{"enabled":true}`); response.Code != http.StatusOK {
		t.Fatalf("kill-switch status=%d body=%s", response.Code, response.Body.String())
	}
	if response := doRequest("/api/control/agents/"+agent.ID+"/revoke", "{}"); response.Code != http.StatusOK {
		t.Fatalf("agent revoke status=%d body=%s", response.Code, response.Body.String())
	}
	want := map[string]bool{"control.global_kill_switch": false, "execution.agent.revoked": false}
	for _, event := range store.AuditEvents() {
		if _, ok := want[event.Action]; ok {
			want[event.Action] = true
		}
	}
	for action, found := range want {
		if !found {
			t.Errorf("missing control audit event %q", action)
		}
	}
}

func TestMemorySecretRejectedAtAPI(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/memory", strings.NewReader(`{"content":"password=secret"}`))
	req.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	testHandler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want unprocessable", recorder.Code)
	}
}

func TestEvidenceListEnforcesPageBounds(t *testing.T) {
	store := platform.NewStore()
	registry, err := evidence.NewPersistentRegistry(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"https://example.com/one", "https://example.com/two"} {
		if _, err := registry.Add(evidence.Source{URL: url, Passage: "stored passage"}); err != nil {
			t.Fatal(err)
		}
	}
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	server.SetEvidence(registry)
	handler := server.Handler(webintel.NewService(nil, nil), nil)

	request := httptest.NewRequest(http.MethodGet, "/api/web/evidence?limit=1&offset=1", nil)
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	var page []evidence.Source
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusOK || len(page) != 1 {
		t.Fatalf("paged evidence response status=%d body=%s", recorder.Code, recorder.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/api/web/evidence?limit=101", nil)
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("oversized page status=%d, want 400", recorder.Code)
	}
}

func TestOwnerCreatesEvidenceWithAudit(t *testing.T) {
	store := platform.NewStore()
	registry, err := evidence.NewPersistentRegistry(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	server.SetEvidence(registry)
	handler := server.Handler(webintel.NewService(nil, nil), nil)

	request := httptest.NewRequest(http.MethodPost, "/api/web/evidence", strings.NewReader(`{"url":"https://example.com/source","passage":"Evidence creation audit transaction."}`))
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var source evidence.Source
	if err := json.Unmarshal(recorder.Body.Bytes(), &source); err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, event := range store.AuditEvents() {
		if event.Action == "evidence.added" && event.Resource == source.ID {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatal("evidence creation was not audited against its persisted source ID")
	}
}

func TestOwnerCanDeletePersistedEvidence(t *testing.T) {
	store := platform.NewStore()
	registry, err := evidence.NewPersistentRegistry(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	source, err := registry.Add(evidence.Source{URL: "https://example.com/page", Passage: "source passage"})
	if err != nil {
		t.Fatal(err)
	}
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	server.SetEvidence(registry)
	handler := server.Handler(webintel.NewService(nil, nil), nil)

	request := httptest.NewRequest(http.MethodDelete, "/api/web/evidence/"+source.ID, nil)
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if registry.VerifyClaim(source.ID, "source passage") {
		t.Fatal("deleted evidence remains available in registry")
	}
	foundAudit := false
	for _, event := range store.AuditEvents() {
		if event.Action == "evidence.deleted" && event.Resource == source.ID {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatal("evidence deletion was not audited")
	}
}

func TestTaskCreationStoresDurableDispatchIntent(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	quota := controlplane.NewQuotaManager()
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), quota, controlplane.NewSkillRegistry(store))
	request := httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(`{"objective":"dispatch me"}`))
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	server.Handler(webintel.NewService(nil, nil), nil).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	var created platform.Task
	if err := json.Unmarshal(recorder.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	pending, err := store.PendingOutbox(request.Context(), 10)
	if err != nil || len(pending) != 1 || pending[0].TaskID != created.ID || pending[0].Type != "task.created" {
		t.Fatalf("pending outbox = %#v, err=%v", pending, err)
	}
	dispatcher := &testDispatcher{err: errors.New("redis unavailable")}
	if count, err := queue.DispatchOutboxOnce(request.Context(), store, dispatcher, 10); count != 0 || err == nil {
		t.Fatalf("failed publication count=%d err=%v", count, err)
	}
	if pending, err = store.PendingOutbox(request.Context(), 10); err != nil || len(pending) != 1 {
		t.Fatalf("failed publication lost outbox intent: %#v, err=%v", pending, err)
	}
	dispatcher.err = nil
	if count, err := queue.DispatchOutboxOnce(request.Context(), store, dispatcher, 10); err != nil || count != 1 {
		t.Fatalf("dispatch count=%d err=%v", count, err)
	}
	if len(dispatcher.events) != 1 || dispatcher.events[0].ID != pending[0].ID {
		t.Fatalf("events = %#v", dispatcher.events)
	}
	if count, err := queue.DispatchOutboxOnce(request.Context(), store, dispatcher, 10); err != nil || count != 0 {
		t.Fatalf("second dispatch count=%d err=%v", count, err)
	}
}

func TestOwnerCanVerifyTaskAndDependencyOnlyUnblocksAfterAcceptance(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	parent := store.CreateTask(platform.Task{Objective: "parent", AgentID: "parent-orchestrator"})
	child := store.CreateTask(platform.Task{Objective: "child", AgentID: "parent-orchestrator", Dependencies: []string{parent.ID}})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	output := platform.MemoryRecord{ID: "api-parent-output", Scope: "task-private", Category: "agent-output", Content: "parent result", Creator: "parent-orchestrator", SourceTask: parent.ID, Confidence: 0.5, Version: 1, Status: "active"}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), parent.ID, output, platform.AuditEvent{Actor: "parent-orchestrator", TaskID: parent.ID, Action: "task.agent_output", Decision: "allow"}); err != nil {
		t.Fatal(err)
	}
	verify := func(body string, authenticated bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/tasks/"+parent.ID+"/verification", strings.NewReader(body))
		if authenticated {
			req.Header.Set("Authorization", "Bearer dev-owner-token")
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	if response := verify(`{"decision":"accept","note":"checked"}`, false); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated verification status=%d body=%s", response.Code, response.Body.String())
	}
	ready, err := store.TaskDependenciesSatisfied(context.Background(), child.ID)
	if err != nil || ready {
		t.Fatalf("child became ready before owner verification = %v err=%v", ready, err)
	}
	if response := verify(`{"decision":"accept","note":"checked"}`, true); response.Code != http.StatusOK {
		t.Fatalf("owner verification status=%d body=%s", response.Code, response.Body.String())
	}
	ready, err = store.TaskDependenciesSatisfied(context.Background(), child.ID)
	if err != nil || !ready {
		t.Fatalf("child did not unblock after owner acceptance = %v err=%v", ready, err)
	}
	if response := verify(`{"decision":"reject"}`, true); response.Code != http.StatusConflict {
		t.Fatalf("duplicate verification status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestTaskVerificationRejectsInvalidDecisionAndOversizedNote(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	task := store.CreateTask(platform.Task{Objective: "verify", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim failed")
	}
	output := platform.MemoryRecord{ID: "api-invalid-output", Scope: "task-private", Category: "agent-output", Content: "output", Creator: "parent-orchestrator", SourceTask: task.ID, Confidence: 0.5, Version: 1, Status: "active"}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), task.ID, output, platform.AuditEvent{Actor: "parent-orchestrator", TaskID: task.ID, Action: "task.agent_output", Decision: "allow"}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"decision":"maybe"}`, `{"decision":"accept","note":"` + strings.Repeat("x", 1001) + `"}`} {
		req := httptest.NewRequest(http.MethodPost, "/api/tasks/"+task.ID+"/verification", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer dev-owner-token")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("invalid verification status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
	if current, ok := store.GetTask(task.ID); !ok || current.Status != "awaiting_verification" {
		t.Fatalf("invalid verification changed task: %+v found=%v", current, ok)
	}
}

func TestVerifierRetryRouteIsOwnerOnlyAndQueuesDurableOutbox(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	task := store.CreateTask(platform.Task{Objective: "verify result", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim task failed")
	}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), task.ID, platform.MemoryRecord{ID: "saved-output", Scope: "task-private", Category: "agent-output", Content: "completed", Creator: "parent-orchestrator", SourceTask: task.ID, Version: 1, Status: "active"}, platform.AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	request := func(owner bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/tasks/"+task.ID+"/verification/retry", strings.NewReader(`{}`))
		if owner {
			req.Header.Set("Authorization", "Bearer dev-owner-token")
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	if got := request(false); got.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous verifier retry status=%d", got.Code)
	}
	if got := request(true); got.Code != http.StatusAccepted {
		t.Fatalf("owner verifier retry status=%d body=%s", got.Code, got.Body.String())
	}
	if got := request(true); got.Code != http.StatusConflict {
		t.Fatalf("duplicate verifier retry status=%d", got.Code)
	}
	taskState, _ := store.GetTask(task.ID)
	if taskState.Status != "verifier_queued" {
		t.Fatalf("queued task status=%s", taskState.Status)
	}
	events, err := store.PendingOutbox(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		found = found || event.Type == "task.verify" && event.TaskID == task.ID
	}
	if !found {
		t.Fatal("owner retry did not persist a task.verify outbox event")
	}
}

func TestOwnerMustActivateWorkerBeforeAssigningTasks(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	server.AllowedWorkerModels = append(server.AllowedWorkerModels, "gemini-2.5-flash-lite")
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	doRequest := func(method, path, body string, owner bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if owner {
			req.Header.Set("Authorization", "Bearer dev-owner-token")
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	created := doRequest(http.MethodPost, "/api/agents", `{"name":"researcher","role":"worker","model":"gemini-2.5-flash-lite","instructions":"Cite official sources.","max_llm_calls":3,"tools":["search_web"],"memory_scopes":["task-private"]}`, true)
	if created.Code != http.StatusCreated {
		t.Fatalf("create agent status=%d body=%s", created.Code, created.Body.String())
	}
	var agent platform.Agent
	if err := json.Unmarshal(created.Body.Bytes(), &agent); err != nil || agent.Status != "paused" || agent.Model != "gemini-2.5-flash-lite" || agent.Instructions != "Cite official sources." || agent.MaxLLMCalls != 3 {
		t.Fatalf("created worker = %+v err=%v", agent, err)
	}
	unapprovedTask := doRequest(http.MethodPost, "/api/tasks", `{"objective":"work","agent_id":"`+agent.ID+`"}`, true)
	if unapprovedTask.Code != http.StatusConflict {
		t.Fatalf("task assigned to paused worker status=%d body=%s", unapprovedTask.Code, unapprovedTask.Body.String())
	}
	if status := doRequest(http.MethodPost, "/api/agents/"+agent.ID+"/status", `{"status":"active"}`, false).Code; status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated worker activation status=%d", status)
	}
	activated := doRequest(http.MethodPost, "/api/agents/"+agent.ID+"/status", `{"status":"active"}`, true)
	if activated.Code != http.StatusOK {
		t.Fatalf("worker activation status=%d body=%s", activated.Code, activated.Body.String())
	}
	assigned := doRequest(http.MethodPost, "/api/tasks", `{"objective":"work","agent_id":"`+agent.ID+`"}`, true)
	if assigned.Code != http.StatusCreated {
		t.Fatalf("task assigned to active worker status=%d body=%s", assigned.Code, assigned.Body.String())
	}
	paused := doRequest(http.MethodPost, "/api/agents/"+agent.ID+"/status", `{"status":"paused"}`, true)
	if paused.Code != http.StatusOK {
		t.Fatalf("worker pause status=%d body=%s", paused.Code, paused.Body.String())
	}
	reserved := doRequest(http.MethodPost, "/api/agents/parent-orchestrator/status", `{"status":"active"}`, true)
	if reserved.Code != http.StatusConflict {
		t.Fatalf("built-in orchestrator status change = %d body=%s", reserved.Code, reserved.Body.String())
	}
}

func TestOwnerCreatedAgentMustHaveWorkerRole(t *testing.T) {
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/agents", strings.NewReader(`{"name":"fake-parent","role":"orchestrator","model":"test"}`))
	req.Header.Set("Authorization", "Bearer dev-owner-token")
	testHandler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("non-worker agent role status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestOwnerCanUpdatePausedWorkerProfileWithVersionCheck(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	agent := store.CreateAgent(platform.Agent{Name: "researcher", Role: "worker", Model: "gemini-3.5-flash-lite"})
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	request := httptest.NewRequest(http.MethodPut, "/api/agents/"+agent.ID+"/profile", strings.NewReader(`{"expected_profile_version":1,"model":"gemini-3.5-flash-lite","instructions":"Prefer official sources","max_llm_calls":10}`))
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("profile update status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	updated, ok := store.GetAgent(agent.ID)
	if !ok || updated.ProfileVersion != 2 || updated.Instructions != "Prefer official sources" || updated.MaxLLMCalls != 10 {
		t.Fatalf("updated worker profile=%+v found=%v", updated, ok)
	}
	stale := httptest.NewRequest(http.MethodPut, "/api/agents/"+agent.ID+"/profile", strings.NewReader(`{"expected_profile_version":1,"model":"gemini-3.5-flash-lite","instructions":"stale","max_llm_calls":10}`))
	stale.Header.Set("Authorization", "Bearer dev-owner-token")
	staleResult := httptest.NewRecorder()
	handler.ServeHTTP(staleResult, stale)
	if staleResult.Code != http.StatusConflict {
		t.Fatalf("stale profile status=%d body=%s", staleResult.Code, staleResult.Body.String())
	}
	for _, event := range store.AuditEvents() {
		if event.Action == "agent.profile.updated" {
			if event.AgentID != agent.ID || strings.Contains(event.Result, "Prefer official sources") {
				t.Fatalf("profile audit event has wrong identity or leaked instructions: %+v", event)
			}
			return
		}
	}
	t.Fatal("profile update did not create an audit event")
}

func TestWorkerProfileModelMustBeDeploymentAllowed(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	agent := store.CreateAgent(platform.Agent{Name: "worker", Role: "worker", Model: "gemini-3.5-flash-lite"})
	request := httptest.NewRequest(http.MethodPut, "/api/agents/"+agent.ID+"/profile", strings.NewReader(`{"expected_profile_version":1,"model":"unapproved-model","instructions":"","max_llm_calls":8}`))
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	server.Handler(webintel.NewService(nil, nil), nil).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("unapproved model status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestOwnerReviewsAndAppliesArtifactMergeWithBaseHashGuard(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "coordinate changes", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	worker := store.CreateAgent(platform.Agent{Name: "merge worker", Role: "worker", Model: "model"})
	if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	child := store.CreateTask(platform.Task{Objective: "update source", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("child claim failed")
	}
	claim, err := store.CreateFileClaimWithAudit(ctx, platform.FileClaim{ID: "api-claim", TaskID: child.ID, AgentID: worker.ID, Path: "src/main.go", ExpiresAt: time.Now().Add(5 * time.Minute)}, platform.AuditEvent{Actor: worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectRoot, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	const oldContent = "package original\n"
	const newContent = "<img src=x onerror=alert(1)>\n"
	targetPath := filepath.Join(projectRoot, "src", "main.go")
	if err := os.WriteFile(targetPath, []byte(oldContent), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(newContent))
	hexDigest := fmt.Sprintf("%x", digest[:])
	objectDirectory := filepath.Join(artifactRoot, "objects", hexDigest[:2])
	if err := os.MkdirAll(objectDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(objectDirectory, hexDigest), []byte(newContent), 0o400); err != nil {
		t.Fatal(err)
	}
	proposal, err := store.CreateMergeProposalWithAudit(ctx, platform.MergeProposal{
		ID: "api-proposal", TaskID: child.ID, AgentID: worker.ID, ClaimID: claim.ID,
		ArtifactID: "sha256:" + hexDigest, ContentSHA256: hexDigest, BaseSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(oldContent))),
	}, platform.AuditEvent{Actor: worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	rawArtifact := platform.SandboxArtifact{
		ID: "raw-api-artifact", TaskID: child.ID, AgentID: worker.ID,
		ArtifactID: "sha256:" + hexDigest, Name: "src/main.go", SHA256: hexDigest,
		Size: int64(len(newContent)), Status: "active", CreatedAt: time.Now().UTC(),
	}
	if err := store.RegisterSandboxArtifactsWithAudit(ctx, []platform.SandboxArtifact{rawArtifact}, platform.AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatalf("register raw sandbox artifact fixture: %v", err)
	}
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	merger, err := sandbox.NewProjectMerger(projectRoot, artifactRoot, sandbox.DefaultMaxMergeBytes)
	if err != nil {
		t.Fatal(err)
	}
	server.SetProjectMerger(merger)
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	ownerRequest := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer dev-owner-token")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	if recorder := ownerRequest(http.MethodGet, "/api/tasks/"+child.ID+"/file-claims", ""); recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), claim.ID) {
		t.Fatalf("file claims endpoint status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if recorder := ownerRequest(http.MethodGet, "/api/tasks/"+child.ID+"/merge-proposals", ""); recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), proposal.ID) {
		t.Fatalf("merge proposals endpoint status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	unauthorizedRawInventory := httptest.NewRecorder()
	handler.ServeHTTP(unauthorizedRawInventory, httptest.NewRequest(http.MethodGet, "/api/sandbox-artifacts", nil))
	if unauthorizedRawInventory.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous sandbox artifact inventory status=%d want unauthorized", unauthorizedRawInventory.Code)
	}
	var rawPage sandboxArtifactInventoryPage
	rawInventory := ownerRequest(http.MethodGet, "/api/sandbox-artifacts?limit=10", "")
	if err := json.Unmarshal(rawInventory.Body.Bytes(), &rawPage); err != nil || rawInventory.Code != http.StatusOK || len(rawPage.Items) != 1 || rawPage.Items[0].ID != rawArtifact.ID {
		t.Fatalf("owner raw artifact inventory status=%d page=%+v err=%v body=%s", rawInventory.Code, rawPage, err, rawInventory.Body.String())
	}
	unauthorizedRawDownload := httptest.NewRecorder()
	handler.ServeHTTP(unauthorizedRawDownload, httptest.NewRequest(http.MethodGet, "/api/sandbox-artifacts/"+rawArtifact.ID+"/content", nil))
	if unauthorizedRawDownload.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous sandbox artifact download status=%d want unauthorized", unauthorizedRawDownload.Code)
	}
	rawDownload := ownerRequest(http.MethodGet, "/api/sandbox-artifacts/"+rawArtifact.ID+"/content", "")
	if rawDownload.Code != http.StatusOK || rawDownload.Body.String() != newContent || rawDownload.Header().Get("Cache-Control") != "private, no-store" || rawDownload.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("owner sandbox artifact download status=%d headers=%v body=%q", rawDownload.Code, rawDownload.Header(), rawDownload.Body.String())
	}
	unauthorizedRawDelete := httptest.NewRecorder()
	handler.ServeHTTP(unauthorizedRawDelete, httptest.NewRequest(http.MethodDelete, "/api/sandbox-artifacts/"+rawArtifact.ID, nil))
	if unauthorizedRawDelete.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous sandbox artifact deletion status=%d want unauthorized", unauthorizedRawDelete.Code)
	}
	if response := ownerRequest(http.MethodDelete, "/api/sandbox-artifacts/"+rawArtifact.ID, ""); response.Code != http.StatusConflict {
		t.Fatalf("owner deleted artifact still referenced by merge proposal: status=%d body=%s", response.Code, response.Body.String())
	}
	unauthorizedArtifact := httptest.NewRecorder()
	handler.ServeHTTP(unauthorizedArtifact, httptest.NewRequest(http.MethodGet, "/api/merge-proposals/"+proposal.ID+"/artifact", nil))
	if unauthorizedArtifact.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous artifact download status=%d want unauthorized", unauthorizedArtifact.Code)
	}
	artifactDownload := ownerRequest(http.MethodGet, "/api/merge-proposals/"+proposal.ID+"/artifact", "")
	if artifactDownload.Code != http.StatusOK || artifactDownload.Body.String() != newContent || artifactDownload.Header().Get("Content-Type") != "application/octet-stream" || !strings.Contains(artifactDownload.Header().Get("Content-Disposition"), "main.go") || artifactDownload.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("owner artifact download status=%d headers=%v body=%q", artifactDownload.Code, artifactDownload.Header(), artifactDownload.Body.String())
	}
	unauthorizedPreview := httptest.NewRecorder()
	handler.ServeHTTP(unauthorizedPreview, httptest.NewRequest(http.MethodGet, "/api/merge-proposals/"+proposal.ID+"/preview", nil))
	if unauthorizedPreview.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous artifact preview status=%d want unauthorized", unauthorizedPreview.Code)
	}
	preview := ownerRequest(http.MethodGet, "/api/merge-proposals/"+proposal.ID+"/preview", "")
	var previewBody struct {
		ProposalID string `json:"proposal_id"`
		Path       string `json:"path"`
		SHA256     string `json:"sha256"`
		Content    string `json:"content"`
	}
	if err := json.Unmarshal(preview.Body.Bytes(), &previewBody); err != nil || preview.Code != http.StatusOK || previewBody.ProposalID != proposal.ID || previewBody.Path != "src/main.go" || previewBody.SHA256 != hexDigest || previewBody.Content != newContent || preview.Header().Get("Cache-Control") != "private, no-store" || preview.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(preview.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("owner artifact preview status=%d headers=%v body=%q decoded=%+v err=%v", preview.Code, preview.Header(), preview.Body.String(), previewBody, err)
	}
	var downloaded, previewed, rawDownloaded bool
	for _, event := range store.AuditEvents() {
		downloaded = downloaded || event.Action == "artifact.downloaded" && event.Resource == "src/main.go" && strings.Contains(event.Result, hexDigest)
		previewed = previewed || event.Action == "artifact.previewed" && event.Resource == "src/main.go" && strings.Contains(event.Result, hexDigest)
		rawDownloaded = rawDownloaded || event.Action == "sandbox.artifact.downloaded" && event.Resource == "src/main.go" && strings.Contains(event.Result, hexDigest)
	}
	if !downloaded || !previewed || !rawDownloaded {
		t.Fatalf("artifact retrieval audits missing: downloaded=%v previewed=%v rawDownloaded=%v audit=%+v", downloaded, previewed, rawDownloaded, store.AuditEvents())
	}
	largeContent := strings.Repeat("x", maxArtifactPreviewBytes+1)
	largeDigest := sha256.Sum256([]byte(largeContent))
	largeHash := fmt.Sprintf("%x", largeDigest[:])
	largeObjectDir := filepath.Join(artifactRoot, "objects", largeHash[:2])
	if err := os.MkdirAll(largeObjectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(largeObjectDir, largeHash), []byte(largeContent), 0o400); err != nil {
		t.Fatal(err)
	}
	largeClaim, err := store.CreateFileClaimWithAudit(ctx, platform.FileClaim{ID: "api-large-claim", TaskID: child.ID, AgentID: worker.ID, Path: "src/large.txt", ExpiresAt: time.Now().Add(5 * time.Minute)}, platform.AuditEvent{Actor: worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	largeProposal, err := store.CreateMergeProposalWithAudit(ctx, platform.MergeProposal{ID: "api-large-proposal", TaskID: child.ID, AgentID: worker.ID, ClaimID: largeClaim.ID, ArtifactID: "sha256:" + largeHash, ContentSHA256: largeHash}, platform.AuditEvent{Actor: worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	if response := ownerRequest(http.MethodGet, "/api/merge-proposals/"+largeProposal.ID+"/preview", ""); response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized artifact preview status=%d body=%s want 413", response.Code, response.Body.String())
	}
	binaryContent := []byte{0xff, 0xfe}
	binaryDigest := sha256.Sum256(binaryContent)
	binaryHash := fmt.Sprintf("%x", binaryDigest[:])
	binaryObjectDir := filepath.Join(artifactRoot, "objects", binaryHash[:2])
	if err := os.MkdirAll(binaryObjectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binaryObjectDir, binaryHash), binaryContent, 0o400); err != nil {
		t.Fatal(err)
	}
	binaryClaim, err := store.CreateFileClaimWithAudit(ctx, platform.FileClaim{ID: "api-binary-claim", TaskID: child.ID, AgentID: worker.ID, Path: "src/image.bin", ExpiresAt: time.Now().Add(5 * time.Minute)}, platform.AuditEvent{Actor: worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	binaryProposal, err := store.CreateMergeProposalWithAudit(ctx, platform.MergeProposal{ID: "api-binary-proposal", TaskID: child.ID, AgentID: worker.ID, ClaimID: binaryClaim.ID, ArtifactID: "sha256:" + binaryHash, ContentSHA256: binaryHash}, platform.AuditEvent{Actor: worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	if response := ownerRequest(http.MethodGet, "/api/merge-proposals/"+binaryProposal.ID+"/preview", ""); response.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("binary artifact preview status=%d body=%s want 415", response.Code, response.Body.String())
	}
	if response := ownerRequest(http.MethodGet, "/api/artifacts?limit=2", ""); response.Code != http.StatusOK {
		t.Fatalf("owner artifact inventory status=%d body=%s", response.Code, response.Body.String())
	} else {
		var page artifactInventoryPage
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Items) != 2 || page.NextCursor == "" {
			t.Fatalf("first artifact inventory page=%+v err=%v body=%s", page, err, response.Body.String())
		}
		secondPage := ownerRequest(http.MethodGet, "/api/artifacts?limit=2&cursor="+url.QueryEscape(page.NextCursor), "")
		var second artifactInventoryPage
		if err := json.Unmarshal(secondPage.Body.Bytes(), &second); err != nil || secondPage.Code != http.StatusOK || len(second.Items) != 1 || second.NextCursor != "" {
			t.Fatalf("second artifact inventory status=%d page=%+v err=%v body=%s", secondPage.Code, second, err, secondPage.Body.String())
		}
		seen := map[string]bool{}
		for _, item := range append(page.Items, second.Items...) {
			if seen[item.ID] {
				t.Fatalf("artifact pagination repeated proposal %s", item.ID)
			}
			seen[item.ID] = true
		}
	}
	unauthorizedInventory := httptest.NewRecorder()
	handler.ServeHTTP(unauthorizedInventory, httptest.NewRequest(http.MethodGet, "/api/artifacts", nil))
	if unauthorizedInventory.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous artifact inventory status=%d want unauthorized", unauthorizedInventory.Code)
	}
	server.Store = auditFailureRepository{Repository: store}
	if response := ownerRequest(http.MethodGet, "/api/sandbox-artifacts/"+rawArtifact.ID+"/content", ""); response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), newContent) {
		t.Fatalf("raw artifact download with failed audit status=%d body=%q", response.Code, response.Body.String())
	}
	if response := ownerRequest(http.MethodGet, "/api/merge-proposals/"+proposal.ID+"/preview", ""); response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), newContent) {
		t.Fatalf("preview with failed audit status=%d body=%q; artifact bytes must not be served", response.Code, response.Body.String())
	}
	unknownArtifact := ownerRequest(http.MethodGet, "/api/merge-proposals/not-a-proposal/artifact", "")
	if unknownArtifact.Code != http.StatusNotFound {
		t.Fatalf("unknown proposal artifact status=%d body=%s", unknownArtifact.Code, unknownArtifact.Body.String())
	}
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodPost, "/api/merge-proposals/"+proposal.ID+"/review", strings.NewReader(`{"decision":"approve"}`)))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous merge review status=%d want unauthorized", unauthorized.Code)
	}
	if recorder := ownerRequest(http.MethodPost, "/api/merge-proposals/"+proposal.ID+"/apply", "{}"); recorder.Code != http.StatusConflict {
		t.Fatalf("pending proposal apply status=%d body=%s want conflict", recorder.Code, recorder.Body.String())
	}
	if recorder := ownerRequest(http.MethodPost, "/api/merge-proposals/"+proposal.ID+"/review", `{"decision":"approve","note":"Reviewed the exact source diff."}`); recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"status":"approved"`) {
		t.Fatalf("owner merge review status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if recorder := ownerRequest(http.MethodPost, "/api/merge-proposals/"+proposal.ID+"/apply", "{}"); recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"status":"applied"`) {
		t.Fatalf("owner merge apply status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	actual, err := os.ReadFile(targetPath)
	if err != nil || string(actual) != newContent {
		t.Fatalf("project file=%q err=%v", actual, err)
	}
	server.Store = store
	deletableTask := store.CreateTask(platform.Task{Objective: "export retention-test artifact", AgentID: worker.ID})
	if !store.ClaimTask(deletableTask.ID, time.Now()) {
		t.Fatal("claim artifact deletion fixture task")
	}
	const deletableContent = "unreferenced output"
	deletableDigest := sha256.Sum256([]byte(deletableContent))
	deletableHash := fmt.Sprintf("%x", deletableDigest[:])
	deletableDir := filepath.Join(artifactRoot, "objects", deletableHash[:2])
	if err := os.MkdirAll(deletableDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deletableDir, deletableHash), []byte(deletableContent), 0o400); err != nil {
		t.Fatal(err)
	}
	deletableArtifact := platform.SandboxArtifact{ID: "raw-api-deletable", TaskID: deletableTask.ID, AgentID: worker.ID, ArtifactID: "sha256:" + deletableHash, Name: "out.txt", SHA256: deletableHash, Size: int64(len(deletableContent)), Status: "active", CreatedAt: time.Now().UTC()}
	if err := store.RegisterSandboxArtifactsWithAudit(ctx, []platform.SandboxArtifact{deletableArtifact}, platform.AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatal(err)
	}
	if response := ownerRequest(http.MethodDelete, "/api/sandbox-artifacts/"+deletableArtifact.ID, ""); response.Code != http.StatusNoContent {
		t.Fatalf("owner raw artifact deletion status=%d body=%s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(filepath.Join(deletableDir, deletableHash)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted raw artifact remains on disk: %v", err)
	}
}

func TestTaskChildReportsAreOwnerOnlyAndIncludeAdvisoryOutput(t *testing.T) {
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "parent research task", AgentID: "parent-orchestrator"})
	child := store.CreateTask(platform.Task{Objective: "research child", AgentID: "worker", ParentTaskID: parent.ID, Depth: 1})
	store.PutMemory(platform.MemoryRecord{ID: "parent-output", Scope: "task-private", Category: "agent-output", Content: "parent result", Creator: "parent-orchestrator", SourceTask: parent.ID, Confidence: 0.5, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	store.PutMemory(platform.MemoryRecord{ID: "child-output", Scope: "task-private", Category: "agent-output", Content: `{"summary":"done","verification":{"status":"needs_owner"}}`, Creator: "worker", SourceTask: child.ID, Confidence: 0.5, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/api/tasks/"+parent.ID+"/children", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous child-report request status=%d want unauthorized", unauthorized.Code)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/tasks/"+parent.ID+"/children", nil)
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), child.ID) || !strings.Contains(recorder.Body.String(), "needs_owner") {
		t.Fatalf("owner child-report request status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	outputRequest := httptest.NewRequest(http.MethodGet, "/api/tasks/"+parent.ID+"/output", nil)
	outputRequest.Header.Set("Authorization", "Bearer dev-owner-token")
	outputRecorder := httptest.NewRecorder()
	handler.ServeHTTP(outputRecorder, outputRequest)
	if outputRecorder.Code != http.StatusOK || !strings.Contains(outputRecorder.Body.String(), "parent result") {
		t.Fatalf("owner task-output status=%d body=%s", outputRecorder.Code, outputRecorder.Body.String())
	}
	unknown := httptest.NewRecorder()
	unknownRequest := httptest.NewRequest(http.MethodGet, "/api/tasks/missing-task/children", nil)
	unknownRequest.Header.Set("Authorization", "Bearer dev-owner-token")
	handler.ServeHTTP(unknown, unknownRequest)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown parent child-report status=%d body=%s", unknown.Code, unknown.Body.String())
	}
}

func TestMergeProposalApplyFailsClosedWithoutProjectRootAndPreservesStaleProposal(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	proposal := platform.MergeProposal{ID: "approved-without-merger", Status: "approved"}
	// Repository records require the owner review transition; this test verifies
	// that the API refuses an apply request before attempting any filesystem IO.
	parent := store.CreateTask(platform.Task{Objective: "parent"})
	if err := store.AppendAuditContext(context.Background(), platform.AuditEvent{Actor: "owner", TaskID: parent.ID, Action: "test.fixture"}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/merge-proposals/"+proposal.ID+"/apply", strings.NewReader(`{}`))
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	server.Handler(webintel.NewService(nil, nil), nil).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("apply without configured project root status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestOwnerCanRevokeTaskTreeFileClaim(t *testing.T) {
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "parent"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	worker := store.CreateAgent(platform.Agent{Name: "worker", Role: "worker", Model: "model"})
	if err := store.SetAgentStatusWithAudit(context.Background(), worker.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	child := store.CreateTask(platform.Task{Objective: "child", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("child claim failed")
	}
	claim, err := store.CreateFileClaimWithAudit(context.Background(), platform.FileClaim{ID: "owner-revoke-claim", TaskID: child.ID, AgentID: worker.ID, Path: "src/locked.go", ExpiresAt: time.Now().Add(time.Minute)}, platform.AuditEvent{Actor: worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	request := httptest.NewRequest(http.MethodPost, "/api/file-claims/"+claim.ID+"/release", strings.NewReader(`{}`))
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("owner claim revoke status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	claims, err := store.FileClaimsForTaskTree(context.Background(), parent.ID)
	if err != nil || len(claims) != 1 || claims[0].Status != "released" {
		t.Fatalf("released task-tree claims=%+v err=%v", claims, err)
	}
}

func TestTaskCollaborationViewsRequireOwnerAuthentication(t *testing.T) {
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "private collaboration metadata"})
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	handler := server.Handler(webintel.NewService(nil, nil), nil)
	for _, path := range []string{
		"/api/tasks/" + parent.ID + "/file-claims",
		"/api/tasks/" + parent.ID + "/merge-proposals",
	} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		unauthorized := httptest.NewRecorder()
		handler.ServeHTTP(unauthorized, request)
		if unauthorized.Code != http.StatusUnauthorized {
			t.Errorf("anonymous GET %s status=%d body=%s, want unauthorized", path, unauthorized.Code, unauthorized.Body.String())
		}
		request = httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer dev-owner-token")
		owner := httptest.NewRecorder()
		handler.ServeHTTP(owner, request)
		if owner.Code != http.StatusOK {
			t.Errorf("owner GET %s status=%d body=%s, want OK", path, owner.Code, owner.Body.String())
		}
	}
}

func TestOwnerTaskConversationReturnsFullDelegationTranscriptAndOutputs(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), controlplane.NewQuotaManager(), controlplane.NewSkillRegistry(store))
	handler := server.Handler(webintel.NewService(nil, nil), nil)

	workerA := store.CreateAgent(platform.Agent{Name: "Research agent", Role: "worker", Model: "test-model"})
	workerB := store.CreateAgent(platform.Agent{Name: "Review agent", Role: "worker", Model: "test-model"})
	for _, worker := range []platform.Agent{workerA, workerB} {
		if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
			t.Fatal(err)
		}
	}
	root := store.CreateTask(platform.Task{Objective: "Investigate a technical question"})
	childA := store.CreateTask(platform.Task{Objective: "Collect primary sources", ParentTaskID: root.ID, AgentID: workerA.ID, Depth: 1})
	childB := store.CreateTask(platform.Task{Objective: "Validate the sources", ParentTaskID: root.ID, AgentID: workerB.ID, Depth: 1})
	for _, child := range []platform.Task{childA, childB} {
		if !store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
			t.Fatalf("could not claim %s", child.ID)
		}
	}
	content := "I found two official sources; please verify the publication dates."
	digest := sha256.Sum256([]byte(content))
	message := platform.AgentMessage{
		ID: platform.NewTaskID(), TaskID: childA.ID, SenderAgentID: workerA.ID, RecipientAgentID: workerB.ID,
		Nonce: platform.NewTaskID() + platform.NewTaskID(), KeyID: "test-key", Kind: "request", Content: content,
		ContentHash: fmt.Sprintf("%x", digest), Signature: make([]byte, 64), CreatedAt: time.Now().UTC(),
	}
	if err := store.CreateAgentMessageWithAudit(ctx, message, platform.AuditEvent{}); err != nil {
		t.Fatalf("store agent request: %v", err)
	}
	if !store.ClaimTask(childB.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("recipient task did not resume after receiving the request")
	}
	replyContent := "Gold is Au, from the Latin aurum."
	replyDigest := sha256.Sum256([]byte(replyContent))
	reply := platform.AgentMessage{
		ID: platform.NewTaskID(), TaskID: childB.ID, SenderAgentID: workerB.ID, RecipientAgentID: workerA.ID,
		Nonce: platform.NewTaskID() + platform.NewTaskID(), KeyID: "test-key", Kind: "reply", InReplyTo: message.ID,
		Content: replyContent, ContentHash: fmt.Sprintf("%x", replyDigest), Signature: make([]byte, 64), CreatedAt: time.Now().UTC().Add(time.Second),
	}
	if err := store.CreateAgentMessageWithAudit(ctx, reply, platform.AuditEvent{}); err != nil {
		t.Fatalf("store agent reply: %v", err)
	}
	store.AppendAudit(platform.AuditEvent{Actor: "parent-orchestrator", AgentID: "parent-orchestrator", TaskID: root.ID, Action: "execution.lease.created", Decision: "allow", Result: "root lease", CreatedAt: time.Now().UTC()})
	store.AppendAudit(platform.AuditEvent{Actor: workerA.ID, AgentID: workerA.ID, TaskID: childA.ID, Action: "skill.discovery.completed", Decision: "allow", Resource: "github-skills", Result: `{"query":"research skills","candidate_count":1,"top_candidates":[{"repository":"acme/research-skill","skill_path":"skills/research/SKILL.md","commit_sha":"0123456789abcdef0123456789abcdef01234567","license":"MIT","stars":12,"score":80}]}`, CreatedAt: time.Now().UTC().Add(2 * time.Second)})
	store.AppendAudit(platform.AuditEvent{Actor: workerA.ID, AgentID: workerA.ID, TaskID: childA.ID, Action: "skill.installed", Decision: "allow", Resource: "skill:research", Result: "repo=acme/research-skill commit=0123456789abcdef0123456789abcdef01234567", CreatedAt: time.Now().UTC().Add(3 * time.Second)})
	unrelatedTask := store.CreateTask(platform.Task{Objective: "Unrelated conversation"})
	store.AppendAudit(platform.AuditEvent{Actor: "owner", TaskID: unrelatedTask.ID, Action: "task.created", Decision: "allow", Result: "outside conversation", CreatedAt: time.Now().UTC().Add(4 * time.Second)})
	output := platform.MemoryRecord{
		ID: platform.NewTaskID(), Scope: "task-private", Category: "agent-output", Content: "Validated source report.",
		Creator: workerA.ID, SourceTask: childA.ID, Confidence: 1, Version: 1, Status: "active", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	store.PutMemory(output)

	request := httptest.NewRequest(http.MethodGet, "/api/tasks/"+root.ID+"/conversation", nil)
	request.Header.Set("Authorization", "Bearer dev-owner-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("conversation status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		RootTask platform.Task   `json:"root_task"`
		Tasks    []platform.Task `json:"tasks"`
		Messages []struct {
			ID        string `json:"id"`
			Sender    string `json:"sender_agent_id"`
			Recipient string `json:"recipient_agent_id"`
			Content   string `json:"content"`
			Kind      string `json:"kind"`
			InReplyTo string `json:"in_reply_to"`
		} `json:"messages"`
		Events []struct {
			TaskID  string `json:"task_id"`
			AgentID string `json:"agent_id"`
			Action  string `json:"action"`
			Result  string `json:"result"`
		} `json:"events"`
		TasksTruncated  bool `json:"tasks_truncated"`
		EventsTruncated bool `json:"events_truncated"`
		Outputs         []struct {
			TaskID  string `json:"task_id"`
			Content string `json:"content"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.RootTask.ID != root.ID || len(response.Tasks) != 3 {
		t.Fatalf("conversation task tree is incomplete: root=%+v tasks=%+v", response.RootTask, response.Tasks)
	}
	if len(response.Messages) != 2 || response.Messages[0].ID != message.ID || response.Messages[0].Sender != workerA.ID || response.Messages[0].Recipient != workerB.ID || response.Messages[0].Content != content || response.Messages[1].ID != reply.ID || response.Messages[1].Sender != workerB.ID || response.Messages[1].Recipient != workerA.ID || response.Messages[1].Kind != "reply" || response.Messages[1].InReplyTo != message.ID {
		t.Fatalf("conversation omitted full agent request/reply exchange: %+v", response.Messages)
	}
	if len(response.Events) != 6 {
		t.Fatalf("conversation should include request wake, two message events, root execution and skill events, got %+v", response.Events)
	}
	var sawRootStart, sawDiscovery, sawInstall bool
	for _, event := range response.Events {
		if event.TaskID == unrelatedTask.ID {
			t.Fatalf("conversation leaked an unrelated audit event: %+v", event)
		}
		switch event.Action {
		case "execution.lease.created":
			sawRootStart = event.TaskID == root.ID && event.AgentID == "parent-orchestrator"
		case "skill.discovery.completed":
			sawDiscovery = event.TaskID == childA.ID && strings.Contains(event.Result, "acme/research-skill")
		case "skill.installed":
			sawInstall = event.TaskID == childA.ID && strings.Contains(event.Result, "0123456789abcdef")
		}
	}
	if !sawRootStart || !sawDiscovery || !sawInstall {
		t.Fatalf("conversation omitted parent start or skill research/install events: %+v", response.Events)
	}
	if response.TasksTruncated || response.EventsTruncated {
		t.Fatalf("small conversation unexpectedly marked truncated: tasks=%v events=%v", response.TasksTruncated, response.EventsTruncated)
	}
	if len(response.Outputs) != 1 || response.Outputs[0].TaskID != childA.ID || response.Outputs[0].Content != output.Content {
		t.Fatalf("conversation omitted specialist output: %+v", response.Outputs)
	}
	if strings.Contains(recorder.Body.String(), "test-key") || strings.Contains(recorder.Body.String(), `"signature"`) || strings.Contains(recorder.Body.String(), message.Nonce) || strings.Contains(recorder.Body.String(), reply.Nonce) {
		t.Fatalf("owner transcript leaked message signing material: %s", recorder.Body.String())
	}

	unauthenticated := httptest.NewRequest(http.MethodGet, "/api/tasks/"+root.ID+"/conversation", nil)
	denied := httptest.NewRecorder()
	handler.ServeHTTP(denied, unauthenticated)
	if denied.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated conversation status=%d, want unauthorized", denied.Code)
	}
}
