package platform

import (
	"context"
	"errors"
	"testing"
	"time"
)

func delegationFixture(t *testing.T) (*Store, Task, Agent, SignedAgentManifest) {
	t.Helper()
	store := NewStore()
	worker := store.CreateAgent(Agent{Name: "delegated researcher", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"}})
	if err := store.SetAgentStatusWithAudit(context.Background(), worker.ID, "active", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	parent := store.CreateTask(Task{Objective: "coordinate research", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent task could not be claimed before delegation")
	}
	nonce := "0123456789abcdef0123456789abcdef0123456789abcdef"
	manifest := AgentManifest{
		Version: 1, TaskID: "child-task-placeholder", ParentTaskID: parent.ID,
		AgentID: worker.ID, IssuerAgentID: "parent-orchestrator",
		AllowedTools: []string{"search_web"}, MemoryScopes: []string{"task-private"},
		Model: worker.Model, MaxLLMCalls: 4, ExpiresAt: time.Now().UTC().Add(30 * time.Minute), Nonce: nonce,
	}
	return store, parent, worker, SignedAgentManifest{KeyID: "test-key", Manifest: manifest, Signature: make([]byte, 64)}
}

func TestCreateDelegatedTaskPersistsTaskManifestOutboxAndAuditTogether(t *testing.T) {
	store, parent, worker, signed := delegationFixture(t)
	childID := NewTaskID()
	signed.Manifest.TaskID = childID
	task, err := store.CreateDelegatedTaskWithOutbox(context.Background(), Task{
		ID: childID, Objective: "research source A", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1,
		Acceptance: []string{"include source URLs"},
	}, signed, AuditEvent{Actor: "parent-orchestrator", Action: "task.delegated", Decision: "allow"})
	if err != nil {
		t.Fatal(err)
	}
	if task.ID != childID || task.Status != "queued" || task.ParentTaskID != parent.ID || task.Depth != 1 {
		t.Fatalf("delegated task = %+v", task)
	}
	manifest, found, err := store.GetAgentManifest(context.Background(), task.ID)
	if err != nil || !found || manifest.KeyID != signed.KeyID || manifest.Manifest.TaskID != task.ID || manifest.Manifest.AgentID != worker.ID {
		t.Fatalf("stored delegated manifest = %+v found=%v err=%v", manifest, found, err)
	}
	children, err := store.ChildTasks(context.Background(), parent.ID)
	if err != nil || len(children) != 1 || children[0].ID != task.ID {
		t.Fatalf("parent child tasks = %+v err=%v", children, err)
	}
	outbox, err := store.PendingOutbox(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var foundDispatch bool
	for _, event := range outbox {
		if event.ID == task.ID && event.Type == "task.created" && event.TaskID == task.ID {
			foundDispatch = true
		}
	}
	if !foundDispatch {
		t.Fatalf("delegated task dispatch intent missing from outbox: %+v", outbox)
	}
	audit := store.AuditEvents()[len(store.AuditEvents())-1]
	if audit.Action != "task.delegated" || audit.AgentID != "parent-orchestrator" || audit.TaskID != task.ID {
		t.Fatalf("delegation audit = %+v", audit)
	}
}

func TestCreateDelegatedTaskCannotExceedOwnerConfiguredModelCallBudget(t *testing.T) {
	store, parent, worker, signed := delegationFixture(t)
	store.mu.Lock()
	profile := store.agents[worker.ID]
	profile.MaxLLMCalls = 2
	store.agents[worker.ID] = profile
	store.mu.Unlock()
	childID := NewTaskID()
	signed.Manifest.TaskID = childID
	signed.Manifest.MaxLLMCalls = 3
	if _, err := store.CreateDelegatedTaskWithOutbox(context.Background(), Task{
		ID: childID, Objective: "budget enforcement", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1,
	}, signed, AuditEvent{Actor: "parent-orchestrator", Action: "task.delegated"}); err == nil {
		t.Fatal("delegated manifest exceeded owner-configured model-call budget")
	}
	if store.HasTask(childID) {
		t.Fatal("budget-rejected delegated task was persisted")
	}
}

func TestCreateDelegatedTaskRejectsManifestMismatchInactiveAgentAndExcessDepth(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*Task, *SignedAgentManifest, *Agent)
	}{
		{name: "wrong task binding", change: func(task *Task, signed *SignedAgentManifest, _ *Agent) { signed.Manifest.TaskID = "another-task" }},
		{name: "wrong parent binding", change: func(task *Task, signed *SignedAgentManifest, _ *Agent) {
			signed.Manifest.ParentTaskID = "another-parent"
		}},
		{name: "wrong issuer", change: func(task *Task, signed *SignedAgentManifest, _ *Agent) {
			signed.Manifest.IssuerAgentID = "some-other-agent"
		}},
		{name: "inactive target", change: func(_ *Task, _ *SignedAgentManifest, agent *Agent) { agent.Status = "paused" }},
		{name: "excess depth", change: func(task *Task, _ *SignedAgentManifest, _ *Agent) { task.Depth = 3 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, parent, worker, signed := delegationFixture(t)
			childID := NewTaskID()
			signed.Manifest.TaskID = childID
			task := Task{ID: childID, Objective: "child", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1}
			test.change(&task, &signed, &worker)
			if test.name == "inactive target" {
				if err := store.SetAgentStatusWithAudit(context.Background(), worker.ID, "paused", AuditEvent{Actor: "owner"}); err != nil {
					t.Fatal(err)
				}
			}
			before := len(store.Tasks())
			if _, err := store.CreateDelegatedTaskWithOutbox(context.Background(), task, signed, AuditEvent{Actor: "parent-orchestrator"}); err == nil {
				t.Fatal("invalid delegation accepted")
			}
			if len(store.Tasks()) != before {
				t.Fatal("invalid delegation partially persisted a task")
			}
			if manifest, found, err := store.GetAgentManifest(context.Background(), childID); err != nil || found || manifest.Manifest.TaskID != "" {
				t.Fatalf("invalid delegation partially persisted manifest: %+v found=%v err=%v", manifest, found, err)
			}
		})
	}
}

func TestCreateDelegatedTaskRequiresParentAndStableManifest(t *testing.T) {
	store, parent, worker, signed := delegationFixture(t)
	childID := NewTaskID()
	signed.Manifest.TaskID = childID
	bad := signed
	bad.Signature = nil
	if _, err := store.CreateDelegatedTaskWithOutbox(context.Background(), Task{ID: childID, Objective: "child", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1}, bad, AuditEvent{}); err == nil {
		t.Fatal("missing manifest signature accepted")
	}
	missingParent := signed
	missingParent.Manifest.ParentTaskID = "missing-parent"
	if _, err := store.CreateDelegatedTaskWithOutbox(context.Background(), Task{ID: childID, Objective: "child", AgentID: worker.ID, ParentTaskID: "missing-parent", Depth: 1}, missingParent, AuditEvent{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing parent error = %v", err)
	}
	if _, found, err := store.GetAgentManifest(context.Background(), childID); err != nil || found {
		t.Fatalf("failed delegation wrote manifest: found=%v err=%v", found, err)
	}
}

func TestCompleteTaskCanWaitForChildrenAndResumesParentAfterLastAcceptedChild(t *testing.T) {
	store, parent, worker, signed := delegationFixture(t)
	childID := NewTaskID()
	signed.Manifest.TaskID = childID
	child, err := store.CreateDelegatedTaskWithOutbox(context.Background(), Task{ID: childID, Objective: "research", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1}, signed, AuditEvent{Actor: "parent-orchestrator"})
	if err != nil {
		t.Fatal(err)
	}
	parentOutput := MemoryRecord{ID: "parent-plan-output", Scope: "task-private", Category: "agent-output", Content: "plan", Creator: "parent-orchestrator", SourceTask: parent.ID, Confidence: 0.5, Version: 1, Status: "active"}
	// The worker's earlier snapshot may incorrectly request verification. The
	// repository must promote the parent to awaiting_children because the
	// delegated child is still non-terminal at commit time.
	if err := store.CompleteTaskWithMemoryAndAuditStatus(context.Background(), parent.ID, parentOutput, AuditEvent{Actor: "parent-orchestrator", TaskID: parent.ID, Action: "task.agent_output"}, "awaiting_verification"); err != nil {
		t.Fatal(err)
	}
	if current, ok := store.GetTask(parent.ID); !ok || current.Status != "awaiting_children" {
		t.Fatalf("parent status=%+v found=%v", current, ok)
	}
	if !store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("child claim failed")
	}
	childOutput := MemoryRecord{ID: "child-research-output", Scope: "task-private", Category: "agent-output", Content: "research", Creator: worker.ID, SourceTask: child.ID, Confidence: 0.5, Version: 1, Status: "active"}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), child.ID, childOutput, AuditEvent{Actor: worker.ID, TaskID: child.ID, Action: "task.agent_output"}); err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyTaskWithAudit(context.Background(), child.ID, "accept", "reviewed", AuditEvent{Actor: "owner", TaskID: child.ID, Action: "task.verified"}); err != nil {
		t.Fatal(err)
	}
	if current, ok := store.GetTask(parent.ID); !ok || current.Status != "queued" {
		t.Fatalf("parent was not requeued after final child acceptance: %+v found=%v", current, ok)
	}
	outbox, err := store.PendingOutbox(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var resumed bool
	for _, event := range outbox {
		if event.Type == "task.resume" && event.TaskID == parent.ID {
			resumed = true
		}
	}
	if !resumed {
		t.Fatalf("parent resume event missing: %+v", outbox)
	}
}

func TestCreateDelegatedTaskEnforcesActiveChildLimitAtomically(t *testing.T) {
	store, parent, worker, template := delegationFixture(t)
	const maximum = 5
	for i := 0; i < maximum; i++ {
		childID := NewTaskID()
		signed := cloneSignedManifest(template)
		signed.Manifest.TaskID = childID
		signed.Manifest.Nonce = newID() + newID()
		task, err := store.CreateDelegatedTaskWithOutbox(context.Background(), Task{
			ID: childID, Objective: "bounded child", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1,
		}, signed, AuditEvent{Actor: "parent-orchestrator", Action: "task.delegated"})
		if err != nil || task.ID != childID {
			t.Fatalf("create child %d: task=%+v err=%v", i, task, err)
		}
	}
	childID := NewTaskID()
	signed := cloneSignedManifest(template)
	signed.Manifest.TaskID = childID
	signed.Manifest.Nonce = newID() + newID()
	if _, err := store.CreateDelegatedTaskWithOutbox(context.Background(), Task{
		ID: childID, Objective: "must be rejected", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1,
	}, signed, AuditEvent{Actor: "parent-orchestrator", Action: "task.delegated"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("sixth active child error = %v, want ErrConflict", err)
	}
	children, err := store.ChildTasks(context.Background(), parent.ID)
	if err != nil || len(children) != maximum {
		t.Fatalf("stored children=%d err=%v, want %d", len(children), err, maximum)
	}
}
