package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kavachflow/kavachflow/internal/controlplane"
	"github.com/kavachflow/kavachflow/internal/platform"
	"github.com/kavachflow/kavachflow/internal/queue"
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
