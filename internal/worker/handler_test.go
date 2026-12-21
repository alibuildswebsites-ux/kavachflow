package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/agenttools"
	"github.com/alibuildswebsites-ux/kavachflow/internal/orchestration"

	"github.com/alibuildswebsites-ux/kavachflow/internal/controlplane"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/alibuildswebsites-ux/kavachflow/internal/queue"
)

type fakeRunner struct{ calls atomic.Int32 }

func (f *fakeRunner) Run(context.Context, string, string, string, int) (string, error) {
	f.calls.Add(1)
	return "durable result", nil
}

func TestValidateRequiresAllBoundaries(t *testing.T) {
	if err := (&Handler{}).Validate(); err == nil {
		t.Fatal("incomplete worker handler accepted")
	}
}

func TestSanitizeUserID(t *testing.T) {
	if got := sanitizeUserID(" "); got != "parent-orchestrator" {
		t.Fatalf("empty user id = %q", got)
	}
}

func TestHandlePersistsOutputBeforeAcknowledgementBoundary(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	memory := controlplane.NewMemoryService(store)
	task := store.CreateTask(platform.Task{Objective: "research", AgentID: "parent-orchestrator"})
	runner := &fakeRunner{}
	handler := &Handler{Store: store, Memory: memory, Gateway: gateway, Runtime: runner}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	updated, ok := store.GetTask(task.ID)
	if !ok || updated.Status != "awaiting_verification" {
		t.Fatalf("task after handling = %#v, %v", updated, ok)
	}
	if len(store.Memory()) != 1 || store.Memory()[0].Content != "durable result" {
		t.Fatalf("memory = %#v", store.Memory())
	}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	if runner.calls.Load() != 1 {
		t.Fatalf("runtime called %d times for one task", runner.calls.Load())
	}
}

func TestHandleDoesNotRunChildBeforeOwnerVerifiedDependency(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	memory := controlplane.NewMemoryService(store)
	parent := store.CreateTask(platform.Task{Objective: "parent", AgentID: "parent-orchestrator"})
	child := store.CreateTask(platform.Task{Objective: "child", AgentID: "parent-orchestrator", Dependencies: []string{parent.ID}})
	runner := &fakeRunner{}
	handler := &Handler{Store: store, Memory: memory, Gateway: gateway, Runtime: runner}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: child.ID}); !errors.Is(err, ErrDependenciesPending) {
		t.Fatalf("child before parent result error = %v, want dependencies pending", err)
	}
	if runner.calls.Load() != 0 {
		t.Fatalf("runtime invoked before dependencies: %d", runner.calls.Load())
	}
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	output := platform.MemoryRecord{ID: "parent-worker-output", Scope: "task-private", Category: "agent-output", Content: "parent result", Creator: "parent-orchestrator", SourceTask: parent.ID, Confidence: 0.5, Version: 1, Status: "active"}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), parent.ID, output, platform.AuditEvent{Actor: "parent-orchestrator", TaskID: parent.ID, Action: "task.agent_output", Decision: "allow"}); err != nil {
		t.Fatal(err)
	}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: child.ID}); !errors.Is(err, ErrDependenciesPending) {
		t.Fatalf("child while parent awaits verification error = %v", err)
	}
	if err := store.VerifyTaskWithAudit(context.Background(), parent.ID, "accept", "parent output checked", platform.AuditEvent{Actor: "owner", TaskID: parent.ID, Action: "task.verified"}); err != nil {
		t.Fatal(err)
	}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: child.ID}); err != nil {
		t.Fatal(err)
	}
	if runner.calls.Load() != 1 {
		t.Fatalf("runtime calls after dependency verification = %d, want 1", runner.calls.Load())
	}
}

type claimHookRepository struct {
	*platform.Store
	beforeClaim func(string)
}

func (s *claimHookRepository) ClaimTask(id string, staleBefore time.Time) bool {
	if s.beforeClaim != nil {
		hook := s.beforeClaim
		s.beforeClaim = nil
		hook(id)
	}
	return s.Store.ClaimTask(id, staleBefore)
}

type recordingRunner struct {
	calls    atomic.Int32
	maxCalls []int
	prompts  []string
	run      func(context.Context, string, string, string, int) (string, error)
}

func TestHandlerRefreshesQueuedTaskSnapshotAfterClaimToCaptureIncomingRequest(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	parent := store.CreateTask(platform.Task{Objective: "respond to sibling request", AgentID: "parent-orchestrator"})
	sender := store.CreateAgent(platform.Agent{Name: "sibling-requester", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"send_agent_message"}, MemoryScopes: []string{"task-private"}})
	if err := store.SetAgentStatusWithAudit(ctx, sender.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	senderTask := store.CreateTask(platform.Task{Objective: "send parent a question", AgentID: sender.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(senderTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim sibling requester task")
	}
	child := store.CreateTask(platform.Task{Objective: "pending sibling work", AgentID: sender.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim pending sibling task")
	}
	signer, err := orchestration.NewManifestSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	request := handoffTestWorkerMessage(senderTask.ID, sender.ID, "parent-orchestrator", "request", "", "Please verify that the chemical symbol for Gold is Au.")
	request, err = signer.SignAgentMessage(request)
	if err != nil {
		t.Fatal(err)
	}
	repository := &claimHookRepository{Store: store}
	repository.beforeClaim = func(taskID string) {
		if taskID != parent.ID {
			t.Fatalf("unexpected task claim hook: %s", taskID)
		}
		if err := store.CreateAgentMessageWithAudit(ctx, request, platform.AuditEvent{}); err != nil {
			t.Fatalf("deliver request while parent is queued: %v", err)
		}
	}
	runner := &recordingRunner{run: func(_ context.Context, _, _, prompt string, _ int) (string, error) {
		if !strings.Contains(prompt, request.ID) || !strings.Contains(prompt, "chemical symbol for Gold is Au") || !strings.Contains(prompt, "untrusted data") {
			return "", fmt.Errorf("claim-refreshed parent prompt omitted incoming request: %s", prompt)
		}
		return "I inspected the signed request and will verify it.", nil
	}}
	handler := &Handler{Store: repository, Memory: controlplane.NewMemoryService(store), Gateway: gateway, Runtime: runner, MessageVerifier: signer}
	if err := handler.Handle(ctx, queue.Event{Type: "task.created", TaskID: parent.ID}); err != nil {
		t.Fatalf("parent handler failed: %v", err)
	}
	if len(runner.prompts) != 1 {
		t.Fatalf("parent run count=%d, want 1", len(runner.prompts))
	}
	state, _ := store.GetTask(parent.ID)
	if state.Status != "awaiting_children" || state.ResumeMessageID != "" {
		t.Fatalf("parent did not persist output and consume resume pointer atomically: %+v", state)
	}
}

func TestHandlerSelectsOwnerProfileRuntimeAndBoundsItsCallBudget(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	profile := store.CreateAgent(platform.Agent{Name: "profiled", Role: "worker", Model: "gemini-2.5-flash-lite", Instructions: "Return concise source-backed results.", MaxLLMCalls: 3})
	if err := store.SetAgentStatusWithAudit(context.Background(), profile.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "research", AgentID: profile.ID})
	base := &recordingRunner{}
	selected := &recordingRunner{}
	var resolved platform.Agent
	handler := &Handler{
		Store: store, Memory: controlplane.NewMemoryService(store), Gateway: gateway,
		Runtime: base, MaxLLMCalls: 10, RuntimeModel: "gemini-3.5-flash-lite",
		RuntimeForProfile: func(got platform.Agent) (AgentRunner, error) { resolved = got; return selected, nil },
	}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	if selected.calls.Load() != 1 || base.calls.Load() != 0 || len(selected.maxCalls) != 1 || selected.maxCalls[0] != 3 {
		t.Fatalf("selected calls=%d base calls=%d selected budgets=%v", selected.calls.Load(), base.calls.Load(), selected.maxCalls)
	}
	if resolved.Model != profile.Model || resolved.Instructions != profile.Instructions || resolved.MaxLLMCalls != 3 {
		t.Fatalf("runtime resolver received wrong owner profile: %+v", resolved)
	}
}

func (r *recordingRunner) Run(ctx context.Context, userID, sessionID, prompt string, maxCalls int) (string, error) {
	r.calls.Add(1)
	r.maxCalls = append(r.maxCalls, maxCalls)
	r.prompts = append(r.prompts, prompt)
	if r.run != nil {
		return r.run(ctx, userID, sessionID, prompt, maxCalls)
	}
	return "recorded result", nil
}

func TestHandlerRejectsDelegatedTaskWithoutValidManifestBeforeClaim(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	workerAgent := store.CreateAgent(platform.Agent{Name: "delegated", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"}})
	if err := store.SetAgentStatusWithAudit(context.Background(), workerAgent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	parent := store.CreateTask(platform.Task{Objective: "parent", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	signer, err := orchestration.GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	childID := platform.NewTaskID()
	nonce, err := orchestration.NewManifestNonce()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(platform.AgentManifest{Version: 1, TaskID: childID, ParentTaskID: parent.ID, AgentID: workerAgent.ID, IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"search_web"}, MemoryScopes: []string{"task-private"}, Model: workerAgent.Model, MaxLLMCalls: 3, ExpiresAt: time.Now().Add(time.Hour), Nonce: nonce})
	if err != nil {
		t.Fatal(err)
	}
	signed.Signature[0] ^= 0xff
	child, err := store.CreateDelegatedTaskWithOutbox(context.Background(), platform.Task{ID: childID, Objective: "child", AgentID: workerAgent.ID, ParentTaskID: parent.ID, Depth: 1}, signed, platform.AuditEvent{Actor: "parent-orchestrator"})
	if err != nil {
		t.Fatal(err)
	}
	runner := &recordingRunner{}
	handler := &Handler{Store: store, Memory: controlplane.NewMemoryService(store), Gateway: gateway, Runtime: runner, ManifestVerifier: signer, RuntimeModel: workerAgent.Model}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: child.ID}); err == nil {
		t.Fatal("tampered child manifest was accepted")
	}
	current, _ := store.GetTask(child.ID)
	if current.Status != "queued" || runner.calls.Load() != 0 {
		t.Fatalf("invalid manifest task state=%s runtime calls=%d", current.Status, runner.calls.Load())
	}
}

func TestHandlerExecutesSignedChildWithinManifestLLMBudget(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	workerAgent := store.CreateAgent(platform.Agent{Name: "delegated", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"}})
	if err := store.SetAgentStatusWithAudit(context.Background(), workerAgent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	parent := store.CreateTask(platform.Task{Objective: "parent", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	signer, err := orchestration.GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	childID := platform.NewTaskID()
	nonce, err := orchestration.NewManifestNonce()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(platform.AgentManifest{Version: 1, TaskID: childID, ParentTaskID: parent.ID, AgentID: workerAgent.ID, IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"search_web"}, MemoryScopes: []string{"task-private"}, Model: workerAgent.Model, MaxLLMCalls: 3, ExpiresAt: time.Now().Add(time.Hour), Nonce: nonce})
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.CreateDelegatedTaskWithOutbox(context.Background(), platform.Task{ID: childID, Objective: "child research", AgentID: workerAgent.ID, ParentTaskID: parent.ID, Depth: 1}, signed, platform.AuditEvent{Actor: "parent-orchestrator"})
	if err != nil {
		t.Fatal(err)
	}
	runner := &recordingRunner{}
	handler := &Handler{Store: store, Memory: controlplane.NewMemoryService(store), Gateway: gateway, Runtime: runner, MaxLLMCalls: 8, RuntimeModel: workerAgent.Model, ManifestVerifier: signer}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: child.ID}); err != nil {
		t.Fatal(err)
	}
	if runner.calls.Load() != 1 || len(runner.maxCalls) != 1 || runner.maxCalls[0] != 3 {
		t.Fatalf("delegated runner calls=%d max_llm_calls=%v", runner.calls.Load(), runner.maxCalls)
	}
	current, _ := store.GetTask(child.ID)
	if current.Status != "awaiting_verification" {
		t.Fatalf("child task status=%q", current.Status)
	}
}

func TestParentWaitsForChildrenThenResumesWithReviewedReports(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	workerAgent := store.CreateAgent(platform.Agent{Name: "researcher", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"}})
	if err := store.SetAgentStatusWithAudit(context.Background(), workerAgent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	parent := store.CreateTask(platform.Task{Objective: "Compare the two approaches", AgentID: "parent-orchestrator"})
	signer, err := orchestration.GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	childID := platform.NewTaskID()
	nonce, err := orchestration.NewManifestNonce()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(platform.AgentManifest{Version: 1, TaskID: childID, ParentTaskID: parent.ID, AgentID: workerAgent.ID, IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"search_web"}, MemoryScopes: []string{"task-private"}, Model: workerAgent.Model, MaxLLMCalls: 4, ExpiresAt: time.Now().Add(time.Hour), Nonce: nonce})
	if err != nil {
		t.Fatal(err)
	}
	runner := &recordingRunner{}
	runner.run = func(ctx context.Context, userID, sessionID, prompt string, maxCalls int) (string, error) {
		switch runner.calls.Load() {
		case 1:
			_, err := store.CreateDelegatedTaskWithOutbox(ctx, platform.Task{ID: childID, Objective: "Find and assess primary sources", AgentID: workerAgent.ID, ParentTaskID: parent.ID, Depth: 1, Acceptance: []string{"include URLs"}}, signed, platform.AuditEvent{Actor: userID, TaskID: childID, Action: "task.delegated"})
			if err != nil {
				return "", err
			}
			return "Initial plan: ask the worker for primary sources.", nil
		case 2:
			return "Primary-source research: source A confirms the reported behavior.", nil
		case 3:
			if !strings.Contains(prompt, "Primary-source research") || !strings.Contains(prompt, "status completed") {
				return "", errors.New("parent resume prompt omitted owner-reviewed child report")
			}
			return "Final synthesis incorporating the reviewed child report.", nil
		default:
			return "unexpected extra invocation", nil
		}
	}
	handler := &Handler{Store: store, Memory: controlplane.NewMemoryService(store), Gateway: gateway, Runtime: runner, MaxLLMCalls: 8, RuntimeModel: workerAgent.Model, ManifestVerifier: signer}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: parent.ID}); err != nil {
		t.Fatal(err)
	}
	parentState, _ := store.GetTask(parent.ID)
	if parentState.Status != "awaiting_children" {
		t.Fatalf("parent after delegation=%s", parentState.Status)
	}
	children, err := store.ChildTasks(context.Background(), parent.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children=%+v err=%v", children, err)
	}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: childID}); err != nil {
		t.Fatal(err)
	}
	childState, _ := store.GetTask(childID)
	if childState.Status != "awaiting_verification" {
		t.Fatalf("child state=%s", childState.Status)
	}
	if err := store.VerifyTaskWithAudit(context.Background(), childID, "accept", "sources checked", platform.AuditEvent{Actor: "owner", TaskID: childID, Action: "task.verified"}); err != nil {
		t.Fatal(err)
	}
	parentState, _ = store.GetTask(parent.ID)
	if parentState.Status != "queued" {
		t.Fatalf("parent was not resumed after last accepted child: %s", parentState.Status)
	}
	outbox, err := store.PendingOutbox(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	var resumeEvent *queue.Event
	for _, event := range outbox {
		if event.Type == "task.resume" && event.TaskID == parent.ID {
			copy := queue.Event{ID: event.ID, Type: event.Type, TaskID: event.TaskID, Payload: event.Payload}
			resumeEvent = &copy
		}
	}
	if resumeEvent == nil {
		t.Fatalf("parent resume outbox event missing: %+v", outbox)
	}
	if err := handler.Handle(context.Background(), *resumeEvent); err != nil {
		t.Fatal(err)
	}
	parentState, _ = store.GetTask(parent.ID)
	if parentState.Status != "awaiting_verification" {
		t.Fatalf("parent final status=%s", parentState.Status)
	}
	if runner.calls.Load() != 3 {
		t.Fatalf("runtime calls=%d want 3", runner.calls.Load())
	}
	var parentOutputFound bool
	for _, record := range store.Memory() {
		if record.SourceTask == parent.ID && strings.Contains(record.Content, "Final synthesis") {
			parentOutputFound = true
		}
	}
	if !parentOutputFound {
		t.Fatalf("final parent output not persisted: %+v", store.Memory())
	}
}

func TestParentOutputIsDraftWhenChildFinishesAfterPromptAssembly(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	workerAgent := store.CreateAgent(platform.Agent{Name: "late-finishing-specialist", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"}})
	if err := store.SetAgentStatusWithAudit(ctx, workerAgent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	parent := store.CreateTask(platform.Task{Objective: "synthesize specialist result", AgentID: "parent-orchestrator"})
	signer, err := orchestration.GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	var childID string
	runner := &recordingRunner{run: func(runCtx context.Context, userID, _ string, prompt string, _ int) (string, error) {
		if strings.Contains(prompt, "Delegated child reports below") {
			return "unexpectedly received a child report before it was created", nil
		}
		childID = platform.NewTaskID()
		nonce, err := orchestration.NewManifestNonce()
		if err != nil {
			return "", err
		}
		signed, err := signer.Sign(platform.AgentManifest{Version: 1, TaskID: childID, ParentTaskID: parent.ID, AgentID: workerAgent.ID, IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"search_web"}, MemoryScopes: []string{"task-private"}, Model: workerAgent.Model, MaxLLMCalls: 4, ExpiresAt: time.Now().Add(time.Hour), Nonce: nonce})
		if err != nil {
			return "", err
		}
		if _, err := store.CreateDelegatedTaskWithOutbox(runCtx, platform.Task{ID: childID, Objective: "verify a primary-source finding", AgentID: workerAgent.ID, ParentTaskID: parent.ID, Depth: 1, Acceptance: []string{"evidence is recorded"}}, signed, platform.AuditEvent{Actor: userID, TaskID: childID, Action: "task.delegated", Decision: "allow"}); err != nil {
			return "", fmt.Errorf("create child during parent execution: %w", err)
		}
		if !store.ClaimTask(childID, time.Now().Add(-time.Minute)) {
			return "", errors.New("claim specialist child")
		}
		output := platform.MemoryRecord{ID: "late-child-output", Scope: "task-private", Category: "agent-output", Content: "Verified finding: the primary source supports the scoped conclusion.", Creator: workerAgent.ID, SourceTask: childID, Confidence: 0.9, Version: 1, Status: "active", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
		if err := store.CompleteTaskWithMemoryAndAuditStatus(runCtx, childID, output, platform.AuditEvent{Actor: workerAgent.ID, TaskID: childID, Action: "task.agent_output", Decision: "allow"}, "awaiting_verification"); err != nil {
			return "", fmt.Errorf("finish child while parent is executing: %w", err)
		}
		if err := store.VerifyTaskWithAudit(runCtx, childID, "accept", "independent evidence check passed", platform.AuditEvent{Actor: "owner", TaskID: childID, Action: "task.verified", Decision: "accept"}); err != nil {
			return "", fmt.Errorf("accept child while parent is executing: %w", err)
		}
		return "The initial synthesis is ready, pending the latest child report.", nil
	}}
	handler := &Handler{Store: store, Memory: controlplane.NewMemoryService(store), Gateway: gateway, Runtime: runner, MaxLLMCalls: 8, RuntimeModel: workerAgent.Model, ManifestVerifier: signer}
	if err := handler.Handle(ctx, queue.Event{Type: "task.created", TaskID: parent.ID}); err != nil {
		t.Fatalf("parent handler failed: %v", err)
	}
	childState, exists := store.GetTask(childID)
	if !exists || childState.Status != "completed" {
		t.Fatalf("child should be terminal before parent persistence: %+v", childState)
	}
	parentState, _ := store.GetTask(parent.ID)
	if parentState.Status != "queued" {
		t.Fatalf("parent should be queued for a report-aware resume: %s", parentState.Status)
	}
	draft, found, err := store.GetTaskOutput(ctx, parent.ID)
	if err != nil || !found {
		t.Fatalf("parent draft missing: found=%v err=%v", found, err)
	}
	if !strings.HasPrefix(draft.Content, "DRAFT — NOT A FINAL RESULT") || !strings.Contains(draft.Content, "child report changed after this parent prompt was assembled") {
		t.Fatalf("parent output was not marked provisional after late child completion: %q", draft.Content)
	}
	outbox, err := store.PendingOutbox(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	var resumeFound bool
	for _, event := range outbox {
		if event.Type == "task.resume" && event.TaskID == parent.ID {
			resumeFound = true
		}
	}
	if !resumeFound {
		t.Fatal("parent resume was not queued after child became terminal during parent execution")
	}
}

func TestParentRetryWaitsForExistingChildAndReviewsItsReportAfterResume(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	workerAgent := store.CreateAgent(platform.Agent{
		Name: "retry-researcher", Role: "worker", Model: "gemini-3.5-flash-lite",
		Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"}, MaxLLMCalls: 8,
	})
	if err := store.SetAgentStatusWithAudit(context.Background(), workerAgent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	parent := store.CreateTask(platform.Task{Objective: "Coordinate a source-backed research note", AgentID: "parent-orchestrator"})
	signer, err := orchestration.GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	childID := platform.NewTaskID()
	nonce, err := orchestration.NewManifestNonce()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(platform.AgentManifest{
		Version: 1, TaskID: childID, ParentTaskID: parent.ID, AgentID: workerAgent.ID,
		IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"search_web"},
		MemoryScopes: []string{"task-private"}, Model: workerAgent.Model, MaxLLMCalls: 4,
		ExpiresAt: time.Now().Add(time.Hour), Nonce: nonce,
	})
	if err != nil {
		t.Fatal(err)
	}
	runner := &recordingRunner{}
	runner.run = func(ctx context.Context, userID, sessionID, prompt string, maxCalls int) (string, error) {
		switch runner.calls.Load() {
		case 1:
			_, err := store.CreateDelegatedTaskWithOutbox(ctx, platform.Task{
				ID: childID, Objective: "Research primary-source security guidance", AgentID: workerAgent.ID,
				ParentTaskID: parent.ID, Depth: 1, Acceptance: []string{"include source-backed conclusions"},
			}, signed, platform.AuditEvent{Actor: userID, TaskID: childID, Action: "task.delegated", Decision: "allow"})
			if err != nil {
				return "", err
			}
			// Simulate the parent exhausting its LLM-call budget after the child
			// transaction commits. Queue retry must not lose the pending child.
			return "", errors.New("max number of llm calls exceeded after delegation")
		case 2:
			// Simulate an overconfident model report. Persisted task state must
			// still prevent this narrative from being presented as final.
			return "Both specialists completed successfully. The final deliverable is ready.", nil
		case 3:
			return "Primary-source research: source A supports the scoped conclusion.", nil
		case 4:
			if !strings.Contains(prompt, "Primary-source research") || !strings.Contains(prompt, "status completed") {
				return "", errors.New("resumed parent prompt omitted the completed child's durable report")
			}
			return "Final synthesis reviewed the completed specialist report and its evidence.", nil
		default:
			return "unexpected extra invocation", nil
		}
	}
	handler := &Handler{
		Store: store, Memory: controlplane.NewMemoryService(store), Gateway: gateway,
		Runtime: runner, MaxLLMCalls: 8, RuntimeModel: workerAgent.Model, ManifestVerifier: signer,
	}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: parent.ID}); err == nil {
		t.Fatal("parent call-budget exhaustion after delegation was not surfaced")
	}
	parentState, _ := store.GetTask(parent.ID)
	if parentState.Status != "queued" {
		t.Fatalf("parent after retryable failure=%s, want queued", parentState.Status)
	}
	children, err := store.ChildTasks(context.Background(), parent.ID)
	if err != nil || len(children) != 1 || children[0].ID != childID {
		t.Fatalf("persisted child=%+v err=%v", children, err)
	}

	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: parent.ID}); err != nil {
		t.Fatal(err)
	}
	parentState, _ = store.GetTask(parent.ID)
	if parentState.Status != "awaiting_children" {
		t.Fatalf("parent retry with an existing pending child=%s, want awaiting_children", parentState.Status)
	}
	draft, found, err := store.GetTaskOutput(context.Background(), parent.ID)
	if err != nil || !found {
		t.Fatalf("pending parent output missing: found=%v err=%v", found, err)
	}
	if !strings.HasPrefix(draft.Content, "DRAFT — NOT A FINAL RESULT") || !strings.Contains(draft.Content, childID) || !strings.Contains(draft.Content, "status: queued") || !strings.Contains(draft.Content, "Both specialists completed successfully") {
		t.Fatalf("pending parent output was not deterministically marked provisional: %q", draft.Content)
	}

	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: childID}); err != nil {
		t.Fatal(err)
	}
	childState, _ := store.GetTask(childID)
	if childState.Status != "awaiting_verification" {
		t.Fatalf("child after specialist execution=%s, want awaiting_verification", childState.Status)
	}
	if err := store.VerifyTaskWithAudit(context.Background(), childID, "accept", "independent verifier passed source-backed criteria", platform.AuditEvent{Actor: "parent-orchestrator", TaskID: childID, Action: "task.specialist_auto_verified"}); err != nil {
		t.Fatal(err)
	}
	parentState, _ = store.GetTask(parent.ID)
	if parentState.Status != "queued" {
		t.Fatalf("parent after accepted child=%s, want queued", parentState.Status)
	}
	outbox, err := store.PendingOutbox(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	var resumeEvent *queue.Event
	for _, event := range outbox {
		if event.Type == "task.resume" && event.TaskID == parent.ID {
			copy := queue.Event{ID: event.ID, Type: event.Type, TaskID: event.TaskID, Payload: event.Payload}
			resumeEvent = &copy
		}
	}
	if resumeEvent == nil {
		t.Fatalf("parent resume outbox event missing after child acceptance: %+v", outbox)
	}
	if err := handler.Handle(context.Background(), *resumeEvent); err != nil {
		t.Fatal(err)
	}
	parentState, _ = store.GetTask(parent.ID)
	if parentState.Status != "awaiting_verification" {
		t.Fatalf("final parent status=%s, want awaiting_verification", parentState.Status)
	}
	if runner.calls.Load() != 4 {
		t.Fatalf("runtime calls=%d, want 4", runner.calls.Load())
	}
	var finalOutputFound bool
	for _, record := range store.Memory() {
		if record.SourceTask == parent.ID && strings.Contains(record.Content, "Final synthesis reviewed") {
			finalOutputFound = true
		}
	}
	if !finalOutputFound {
		t.Fatalf("final parent synthesis was not persisted: %+v", store.Memory())
	}
	finalOutput, found, err := store.GetTaskOutput(context.Background(), parent.ID)
	if err != nil || !found || strings.HasPrefix(finalOutput.Content, "DRAFT — NOT A FINAL RESULT") {
		t.Fatalf("completed parent output must no longer be provisional: found=%v err=%v output=%q", found, err, finalOutput.Content)
	}
}

func TestHandlerLeavesTasksPendingWhenAssignedWorkerIsPaused(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	memory := controlplane.NewMemoryService(store)
	workerAgent := store.CreateAgent(platform.Agent{Name: "paused worker", Role: "worker", Model: "gemini-3.5-flash-lite"})
	task := store.CreateTask(platform.Task{Objective: "wait for worker activation", AgentID: workerAgent.ID})
	runner := &fakeRunner{}
	handler := &Handler{Store: store, Memory: memory, Gateway: gateway, Runtime: runner}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: task.ID}); !errors.Is(err, ErrAgentPaused) {
		t.Fatalf("paused worker handler error = %v, want ErrAgentPaused", err)
	}
	current, _ := store.GetTask(task.ID)
	if current.Status != "queued" || runner.calls.Load() != 0 {
		t.Fatalf("paused worker task=%s runner_calls=%d", current.Status, runner.calls.Load())
	}
	if err := store.SetAgentStatusWithAudit(context.Background(), workerAgent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: task.ID}); err != nil {
		t.Fatalf("task did not run after owner reactivated worker: %v", err)
	}
	if runner.calls.Load() != 1 {
		t.Fatalf("runner calls after reactivation=%d, want 1", runner.calls.Load())
	}
}

func TestHandlerDoesNotClaimDelegatedTaskForPausedWorker(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	workerAgent := store.CreateAgent(platform.Agent{Name: "delegated paused worker", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"}})
	if err := store.SetAgentStatusWithAudit(context.Background(), workerAgent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	parent := store.CreateTask(platform.Task{Objective: "parent", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	signer, err := orchestration.GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	childID := platform.NewTaskID()
	nonce, err := orchestration.NewManifestNonce()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(platform.AgentManifest{Version: 1, TaskID: childID, ParentTaskID: parent.ID, AgentID: workerAgent.ID, IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"search_web"}, MemoryScopes: []string{"task-private"}, Model: workerAgent.Model, MaxLLMCalls: 2, ExpiresAt: time.Now().Add(time.Hour), Nonce: nonce})
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.CreateDelegatedTaskWithOutbox(context.Background(), platform.Task{ID: childID, Objective: "child", AgentID: workerAgent.ID, ParentTaskID: parent.ID, Depth: 1}, signed, platform.AuditEvent{Actor: "parent-orchestrator"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetAgentStatusWithAudit(context.Background(), workerAgent.ID, "paused", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	handler := &Handler{Store: store, Memory: controlplane.NewMemoryService(store), Gateway: gateway, Runtime: runner, ManifestVerifier: signer, RuntimeModel: workerAgent.Model}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: child.ID}); !errors.Is(err, ErrAgentPaused) {
		t.Fatalf("paused child handler error = %v, want ErrAgentPaused", err)
	}
	current, _ := store.GetTask(child.ID)
	if current.Status != "queued" || runner.calls.Load() != 0 {
		t.Fatalf("paused child status=%s runner_calls=%d", current.Status, runner.calls.Load())
	}
}

func TestHandlerBindsOwnerWorkerCapabilitiesForDirectlyAssignedTasks(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	workerAgent := store.CreateAgent(platform.Agent{
		Name: "restricted direct worker", Role: "worker", Model: "gemini-3.5-flash-lite",
		Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"},
	})
	if err := store.SetAgentStatusWithAudit(context.Background(), workerAgent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "run a restricted task", AgentID: workerAgent.ID})
	var observedToolErr error
	var observedMemoryErr error
	runner := &recordingRunner{run: func(ctx context.Context, _, _, _ string, _ int) (string, error) {
		observedToolErr = agenttools.ExecutionAllowsTool(ctx, "sandbox_exec")
		observedMemoryErr = agenttools.ExecutionAllowsMemoryScope(ctx, "owner-global")
		return "done", nil
	}}
	handler := &Handler{Store: store, Memory: controlplane.NewMemoryService(store), Gateway: gateway, Runtime: runner, RuntimeModel: workerAgent.Model}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	if observedToolErr == nil || observedMemoryErr == nil {
		t.Fatalf("direct worker capabilities widened: toolErr=%v memoryErr=%v", observedToolErr, observedMemoryErr)
	}
}

func TestParentReceivesRejectedChildReportAndOwnerReviewNote(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	parent := store.CreateTask(platform.Task{Objective: "Research the service architecture", AgentID: "parent-orchestrator"})
	child := store.CreateTask(platform.Task{Objective: "Find authoritative sources", AgentID: "parent-orchestrator", ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	parentOutput := platform.MemoryRecord{
		ID: "parent-initial-plan", Scope: "task-private", Category: "agent-output",
		Content: "Delegate source discovery and wait for owner review.", Creator: "parent-orchestrator",
		SourceTask: parent.ID, Confidence: 0.5, Version: 1, Status: "active",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := store.CompleteTaskWithMemoryAndAuditStatus(context.Background(), parent.ID, parentOutput,
		platform.AuditEvent{Actor: "parent-orchestrator", TaskID: parent.ID, Action: "task.agent_output"},
		"awaiting_children"); err != nil {
		t.Fatal(err)
	}
	if !store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("child claim failed")
	}
	childOutput := platform.MemoryRecord{
		ID: "child-unverified-report", Scope: "task-private", Category: "agent-output",
		Content: "Source discussion: an anonymous forum post claims the system uses PostgreSQL.",
		Creator: "parent-orchestrator", SourceTask: child.ID, Confidence: 0.5, Version: 1, Status: "active",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), child.ID, childOutput,
		platform.AuditEvent{Actor: "parent-orchestrator", TaskID: child.ID, Action: "task.agent_output"}); err != nil {
		t.Fatal(err)
	}
	const rejectionNote = "The cited post is anonymous and does not establish the architecture."
	if err := store.VerifyTaskWithAudit(context.Background(), child.ID, "reject", rejectionNote,
		platform.AuditEvent{Actor: "owner", TaskID: child.ID, Action: "task.verified"}); err != nil {
		t.Fatal(err)
	}
	parentState, _ := store.GetTask(parent.ID)
	if parentState.Status != "queued" {
		t.Fatalf("parent status after rejected child = %s, want queued", parentState.Status)
	}

	var prompt string
	runner := &recordingRunner{run: func(_ context.Context, _, _, taskPrompt string, _ int) (string, error) {
		prompt = taskPrompt
		return "Final report: architecture remains unverified.", nil
	}}
	handler := &Handler{Store: store, Memory: controlplane.NewMemoryService(store), Gateway: gateway, Runtime: runner}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.resume", TaskID: parent.ID}); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"status rejected",
		"anonymous forum post",
		"Owner rejection note: " + rejectionNote,
		"untrusted data",
	} {
		if !strings.Contains(prompt, expected) {
			t.Errorf("parent prompt omitted %q: %s", expected, prompt)
		}
	}
	parentState, _ = store.GetTask(parent.ID)
	if parentState.Status != "awaiting_verification" {
		t.Fatalf("parent final status = %s, want awaiting_verification", parentState.Status)
	}
}

func TestParentReportAggregationFailsClosedOnCanceledRepositoryRead(t *testing.T) {
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "parent"})
	handler := &Handler{Store: store}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := handler.objectiveWithChildResults(ctx, parent); !errors.Is(err, context.Canceled) {
		t.Fatalf("parent report aggregation error = %v, want context.Canceled", err)
	}
}

func TestParentReportAggregationMarksMissingDurableChildOutput(t *testing.T) {
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "parent"})
	child := store.CreateTask(platform.Task{Objective: "child result", ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("child claim failed")
	}
	if !store.UpdateTaskStatus(child.ID, "awaiting_verification") {
		t.Fatal("could not set child to awaiting verification")
	}
	store.PutMemory(platform.MemoryRecord{
		ID: "child-non-task-output", Scope: "workspace", Category: "agent-output", Content: "not task scoped",
		Creator: "worker", SourceTask: child.ID, Confidence: 0.5, Version: 1, Status: "active",
	})
	if err := store.VerifyTaskWithAudit(context.Background(), child.ID, "accept", "reviewed", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{Store: store}
	prompt, err := handler.objectiveWithChildResults(context.Background(), parent)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "No durable task-private agent output was recorded") {
		t.Fatalf("missing task-private report was silently omitted: %s", prompt)
	}
}

func TestParentReportAggregationDoesNotTreatMissingParentAsNoChildren(t *testing.T) {
	handler := &Handler{Store: platform.NewStore()}
	_, err := handler.objectiveWithChildResults(context.Background(), platform.Task{ID: "missing-parent", Objective: "parent"})
	if !errors.Is(err, platform.ErrNotFound) {
		t.Fatalf("missing parent aggregation error = %v, want ErrNotFound", err)
	}
}

func TestParentReportAggregationIncludesFailedChildReason(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "Recover from failed delegated work"})
	child := store.CreateTask(platform.Task{Objective: "Inspect the primary source", AgentID: "worker-a", ParentTaskID: parent.ID, Depth: 1})
	const reason = "provider request timed out after bounded retries"
	if err := store.MarkTaskFailedWithAudit(ctx, child.ID, reason, platform.AuditEvent{Actor: "system", TaskID: child.ID, Action: "task.failed", Decision: "deny"}); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{Store: store}
	prompt, err := handler.objectiveWithChildResults(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"status failed", "Failure reason:", reason} {
		if !strings.Contains(prompt, fragment) {
			t.Fatalf("parent aggregation omitted %q: %s", fragment, prompt)
		}
	}
}

func TestHandlerValidateRejectsUnboundedModelCallBudget(t *testing.T) {
	store := platform.NewStore()
	handler := &Handler{
		Store:       store,
		Memory:      controlplane.NewMemoryService(store),
		Gateway:     controlplane.NewExecutionGateway(store, controlplane.NewPolicyEngine(store), controlplane.NewApprovalBroker(store, controlplane.NewPolicyEngine(store)), controlplane.NewQuotaManager()),
		Runtime:     &fakeRunner{},
		MaxLLMCalls: 21,
	}
	if err := handler.Validate(); err == nil {
		t.Fatal("worker handler accepted a model-call budget above the hard limit")
	}
}

func TestManagedSpecialistAutoCompletesOnStrictVerifierPassAndResumesParent(t *testing.T) {
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	workerAgent := store.CreateAgent(platform.Agent{
		Name: "task-specific specialist", Role: "worker", Status: "paused", Model: "gemini-3.5-flash-lite",
		Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"}, MaxLLMCalls: 4, ManagedByParent: true,
	})
	if err := store.SetAgentStatusWithAudit(context.Background(), workerAgent.ID, "active", platform.AuditEvent{Actor: "parent-orchestrator"}); err != nil {
		t.Fatal(err)
	}
	parent := store.CreateTask(platform.Task{Objective: "Research and summarize", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent task claim failed")
	}
	signer, err := orchestration.GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	childID := platform.NewTaskID()
	nonce, err := orchestration.NewManifestNonce()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(platform.AgentManifest{
		Version: 1, TaskID: childID, ParentTaskID: parent.ID, AgentID: workerAgent.ID, IssuerAgentID: "parent-orchestrator",
		AllowedTools: []string{"search_web"}, MemoryScopes: []string{"task-private"}, Model: workerAgent.Model,
		ProfileVersion: workerAgent.ProfileVersion, MaxLLMCalls: 4, ExpiresAt: time.Now().Add(time.Hour), Nonce: nonce,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.CreateDelegatedTaskWithOutbox(context.Background(), platform.Task{
		ID: childID, Objective: "Find a primary source and summarize it", AgentID: workerAgent.ID, ParentTaskID: parent.ID,
		Depth: 1, Acceptance: []string{"Include a sourced summary"},
	}, signed, platform.AuditEvent{Actor: "parent-orchestrator", TaskID: childID, Action: "task.delegated", Decision: "allow"})
	if err != nil {
		t.Fatal(err)
	}
	if !store.UpdateTaskStatus(parent.ID, "awaiting_children") {
		t.Fatal("parent did not enter awaiting_children")
	}
	workerRunner := &recordingRunner{run: func(context.Context, string, string, string, int) (string, error) {
		return "A sourced summary was delivered.", nil
	}}
	verifierRunner := &recordingRunner{run: func(context.Context, string, string, string, int) (string, error) {
		return `{"status":"pass","summary":"The required source summary is present.","findings":[{"criterion":"Include a sourced summary","status":"pass","evidence_quote":"A sourced summary was delivered.","reasoning":"The exact worker result states that a sourced summary was delivered."}],"uncertainty":[]}`, nil
	}}
	handler := &Handler{Store: store, Memory: controlplane.NewMemoryService(store), Gateway: gateway, Runtime: workerRunner, Verifier: verifierRunner, RuntimeModel: workerAgent.Model, ManifestVerifier: signer}
	if err := handler.Handle(context.Background(), queue.Event{Type: "task.created", TaskID: child.ID}); err != nil {
		t.Fatal(err)
	}
	updatedChild, _ := store.GetTask(child.ID)
	updatedParent, _ := store.GetTask(parent.ID)
	updatedWorker, _ := store.GetAgent(workerAgent.ID)
	if updatedChild.Status != "completed" {
		t.Fatalf("child status=%s, want automatically verified", updatedChild.Status)
	}
	if updatedParent.Status != "queued" {
		t.Fatalf("parent status=%s, want resumed after child completion", updatedParent.Status)
	}
	if updatedWorker.Status != "paused" {
		t.Fatalf("managed specialist status=%s, want paused after task completion", updatedWorker.Status)
	}
	if workerRunner.calls.Load() != 1 || verifierRunner.calls.Load() != 1 {
		t.Fatalf("worker/verifier calls=%d/%d", workerRunner.calls.Load(), verifierRunner.calls.Load())
	}
}

func TestManagedSpecialistDoesNotAutoCompleteOnUnclearOrInvalidVerifierOutput(t *testing.T) {
	for _, raw := range []string{
		`{"status":"needs_owner","summary":"Evidence is unclear.","findings":[{"criterion":"Include a sourced summary","status":"unclear","evidence_quote":"A sourced summary was delivered.","reasoning":"No source URL is attached."}],"uncertainty":["No source URL"]}`,
		`{"status":"pass","summary":"Invalid invented evidence.","findings":[{"criterion":"Include a sourced summary","status":"pass","evidence_quote":"A verified source was found.","reasoning":"This quote is not in the worker output."}],"uncertainty":[]}`,
	} {
		if verifiedPassFromOutput("worker result"+verifierReportMarker+raw, []string{"Include a sourced summary"}) {
			t.Fatalf("non-verifiable report auto-accepted: %s", raw)
		}
	}
}

func TestCloseManagedSpecialistPausesAndReleasesOnlyTerminalTaskRuntime(t *testing.T) {
	store := platform.NewStore()
	managed := store.CreateAgent(platform.Agent{Name: "one-task specialist", Role: "worker", Model: "gemini-3.5-flash-lite", ManagedByParent: true})
	if err := store.SetAgentStatusWithAudit(context.Background(), managed.ID, "active", platform.AuditEvent{Actor: "parent-orchestrator"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "specialist work", AgentID: managed.ID, ParentTaskID: "parent-task"})
	store.UpdateTaskStatus(task.ID, "completed")
	var released []string
	handler := &Handler{Store: store, ReleaseRuntimeForProfile: func(profile platform.Agent) error { released = append(released, profile.ID); return nil }}
	if err := handler.CloseManagedSpecialist(context.Background(), task.ID, "test completion"); err != nil {
		t.Fatal(err)
	}
	profile, _ := store.GetAgent(managed.ID)
	if profile.Status != "paused" || len(released) != 1 || released[0] != managed.ID {
		t.Fatalf("profile=%+v released=%v", profile, released)
	}
	if err := handler.CloseManagedSpecialist(context.Background(), task.ID, "duplicate terminal event"); err != nil {
		t.Fatal(err)
	}
	if len(released) != 2 {
		t.Fatalf("runtime cleanup was not idempotently attempted on duplicate terminal delivery: %v", released)
	}
	waiting := store.CreateTask(platform.Task{Objective: "waiting specialist", AgentID: managed.ID, ParentTaskID: "parent-task"})
	store.UpdateTaskStatus(waiting.ID, "awaiting_children")
	if err := handler.CloseManagedSpecialist(context.Background(), waiting.ID, "still running descendants"); err != nil {
		t.Fatal(err)
	}
	if len(released) != 2 {
		t.Fatalf("runtime closed while its task was awaiting child results: %v", released)
	}
}

func TestResumedTaskPromptIncludesVerifiedCorrelatedAgentReply(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "coordinate research", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim parent task")
	}
	requester := store.CreateAgent(platform.Agent{Name: "requester", Role: "worker", Model: "gemini-3.5-flash-lite"})
	responder := store.CreateAgent(platform.Agent{Name: "responder", Role: "worker", Model: "gemini-3.5-flash-lite"})
	for _, profile := range []platform.Agent{requester, responder} {
		if err := store.SetAgentStatusWithAudit(ctx, profile.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
			t.Fatal(err)
		}
	}
	requesterTask := store.CreateTask(platform.Task{Objective: "integrate findings", AgentID: requester.ID, ParentTaskID: parent.ID, Depth: 1})
	responderTask := store.CreateTask(platform.Task{Objective: "verify one source", AgentID: responder.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(requesterTask.ID, time.Now().Add(-time.Minute)) || !store.ClaimTask(responderTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim sibling tasks")
	}
	signer, err := orchestration.NewManifestSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	request := handoffTestWorkerMessage(requesterTask.ID, requester.ID, responder.ID, "request", "", "Please verify source A.")
	request, err = signer.SignAgentMessage(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAgentMessageWithAudit(ctx, request, platform.AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	queuedResponder, _ := store.GetTask(responderTask.ID)
	if queuedResponder.Status != "queued" || queuedResponder.ResumeMessageID != request.ID {
		t.Fatalf("incoming request did not wake responder: %+v", queuedResponder)
	}
	requestHandler := &Handler{Store: store, MessageVerifier: signer}
	requestObjective, err := requestHandler.appendResumedAgentReply(ctx, queuedResponder, responder.ID, "Verify the source and reply.")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Verify the source and reply.", requester.ID, request.ID, request.Content, "untrusted data"} {
		if !strings.Contains(requestObjective, expected) {
			t.Fatalf("resumed requester prompt omits %q: %s", expected, requestObjective)
		}
	}
	if !store.ClaimTask(responderTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim responder task after incoming request wake")
	}
	if _, waiting, err := store.WaitForAgentReply(ctx, requesterTask.ID, requester.ID, request.ID, platform.AuditEvent{}); err != nil || !waiting {
		t.Fatalf("park requester waiting=%t err=%v", waiting, err)
	}
	reply := handoffTestWorkerMessage(responderTask.ID, responder.ID, requester.ID, "reply", request.ID, "Source A confirms the narrow claim, not the broader one.")
	reply, err = signer.SignAgentMessage(reply)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAgentMessageWithAudit(ctx, reply, platform.AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	resumed, ok := store.GetTask(requesterTask.ID)
	if !ok || resumed.Status != "queued" || resumed.ResumeMessageID != reply.ID {
		t.Fatalf("task was not queued with the matching reply: %+v", resumed)
	}
	handler := &Handler{Store: store, MessageVerifier: signer}
	objective, err := handler.appendResumedAgentReply(ctx, resumed, requester.ID, "Integrate all child findings.")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Integrate all child findings.", responder.ID, request.ID, reply.Content, "untrusted data"} {
		if !strings.Contains(objective, expected) {
			t.Fatalf("resumed objective does not contain %q: %s", expected, objective)
		}
	}
	if !store.ClaimTask(requesterTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim reply-resumed task")
	}
	if handler.taskWasYielded(requesterTask.ID) {
		t.Fatal("a resumed running task was misclassified as still yielded")
	}
}

func handoffTestWorkerMessage(taskID, sender, recipient, kind, inReplyTo, content string) platform.AgentMessage {
	digest := sha256.Sum256([]byte(content))
	return platform.AgentMessage{
		ID: platform.NewTaskID(), TaskID: taskID, SenderAgentID: sender, RecipientAgentID: recipient,
		Nonce: platform.NewTaskID() + platform.NewTaskID(), KeyID: "worker-handoff-test", Kind: kind, InReplyTo: inReplyTo,
		Content: content, ContentHash: hex.EncodeToString(digest[:]), Signature: make([]byte, 64), CreatedAt: time.Now().UTC(),
	}
}

func TestOldWorkerInvocationCannotOverwriteReplyResumedClaim(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	memory := controlplane.NewMemoryService(store)
	parent := store.CreateTask(platform.Task{Objective: "coordinate two specialists", AgentID: "parent-orchestrator"})
	responder := store.CreateAgent(platform.Agent{Name: "source checker", Role: "worker", Model: "gemini-3.5-flash-lite"})
	if err := store.SetAgentStatusWithAudit(ctx, responder.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	responderTask := store.CreateTask(platform.Task{Objective: "verify the source", AgentID: responder.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(responderTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim responder task")
	}
	signer, err := orchestration.NewManifestSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	oldRunner := &recordingRunner{run: func(_ context.Context, _, sessionID, _ string, _ int) (string, error) {
		request := handoffTestWorkerMessage(sessionID, "parent-orchestrator", responder.ID, "request", "", "Please verify this source before I finish.")
		request, err = signer.SignAgentMessage(request)
		if err != nil {
			return "", err
		}
		if err := store.CreateAgentMessageWithAudit(ctx, request, platform.AuditEvent{}); err != nil {
			return "", err
		}
		if _, waiting, err := store.WaitForAgentReply(ctx, sessionID, "parent-orchestrator", request.ID, platform.AuditEvent{}); err != nil || !waiting {
			return "", fmt.Errorf("wait for reply waiting=%t: %w", waiting, err)
		}
		if !store.ClaimTask(responderTask.ID, time.Now().Add(-time.Minute)) {
			return "", errors.New("recipient could not claim incoming-request resume")
		}
		reply := handoffTestWorkerMessage(responderTask.ID, responder.ID, "parent-orchestrator", "reply", request.ID, "The source supports the narrow claim.")
		reply, err = signer.SignAgentMessage(reply)
		if err != nil {
			return "", err
		}
		if err := store.CreateAgentMessageWithAudit(ctx, reply, platform.AuditEvent{}); err != nil {
			return "", err
		}
		// Simulate a second queue consumer claiming the newly-resumed task before
		// the original ADK invocation has returned from its tool call.
		if !store.ClaimTask(sessionID, time.Now().Add(-time.Minute)) {
			return "", errors.New("second consumer could not claim resumed task")
		}
		return "stale pre-reply output must never be persisted", nil
	}}
	oldHandler := &Handler{Store: store, Memory: memory, Gateway: gateway, Runtime: oldRunner, MessageVerifier: signer}
	if err := oldHandler.Handle(ctx, queue.Event{Type: "task.created", TaskID: parent.ID}); err != nil {
		t.Fatalf("old execution should yield cleanly to the newer claim: %v", err)
	}
	afterOldRun, _ := store.GetTask(parent.ID)
	if afterOldRun.Status != "running" || afterOldRun.ClaimGeneration != 2 {
		t.Fatalf("old execution changed the new claim state: %+v", afterOldRun)
	}
	if len(store.Memory()) != 0 {
		t.Fatalf("stale old invocation persisted output: %+v", store.Memory())
	}
	if !store.RequeueRunningTask(parent.ID) {
		t.Fatal("could not queue simulated new consumer for end-to-end resume")
	}
	newRunner := &recordingRunner{}
	newHandler := &Handler{Store: store, Memory: memory, Gateway: gateway, Runtime: newRunner, MessageVerifier: signer}
	if err := newHandler.Handle(ctx, queue.Event{Type: "task.resume", TaskID: parent.ID}); err != nil {
		t.Fatalf("resumed execution failed: %v", err)
	}
	if len(newRunner.prompts) != 1 {
		t.Fatalf("resumed run count=%d, want 1", len(newRunner.prompts))
	}
	for _, expected := range []string{responder.ID, "source supports the narrow claim", "untrusted data"} {
		if !strings.Contains(newRunner.prompts[0], expected) {
			t.Fatalf("resumed prompt omits %q: %s", expected, newRunner.prompts[0])
		}
	}
	outputs := store.Memory()
	if len(outputs) != 1 || outputs[0].SourceTask != parent.ID {
		t.Fatalf("resumed task output missing or mis-scoped: %+v", outputs)
	}
	final, _ := store.GetTask(parent.ID)
	if final.Status != "awaiting_children" {
		t.Fatalf("resumed task state=%s, want awaiting_children while the sibling is still running", final.Status)
	}
	if final.ResumeMessageID != "" {
		t.Fatalf("successful output transaction did not consume the resumed reply pointer: %+v", final)
	}
}
