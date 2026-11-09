package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kavachflow/kavachflow/internal/controlplane"
	"github.com/kavachflow/kavachflow/internal/evidence"
	"github.com/kavachflow/kavachflow/internal/platform"
	"github.com/kavachflow/kavachflow/internal/queue"
	"github.com/kavachflow/kavachflow/internal/webintel"
)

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

func TestProductionFailsClosedWithoutOIDC(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	quota := controlplane.NewQuotaManager()
	server := NewServer(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewMemoryService(store), quota, controlplane.NewSkillRegistry(store))
	server.Environment = "production"
	req := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	recorder := httptest.NewRecorder()
	server.Handler(webintel.NewService(nil, nil), nil).ServeHTTP(recorder, req)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want service unavailable", recorder.Code)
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
	skillResponse := doRequest(http.MethodPost, "/api/skills", `{"name":"review","source_url":"https://example.com/skill","commit_sha":"abc123","content_hash":"sha256:abc","version":"1"}`)
	if skillResponse.Code != http.StatusCreated {
		t.Fatalf("skill create status=%d body=%s", skillResponse.Code, skillResponse.Body.String())
	}
	var skill platform.Skill
	if err := json.Unmarshal(skillResponse.Body.Bytes(), &skill); err != nil || skill.ID == "" {
		t.Fatalf("skill response = %+v, err=%v", skill, err)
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
