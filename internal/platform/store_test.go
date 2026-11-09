package platform

import (
	"context"
	"testing"
	"time"
)

func TestSetPermissionWithAuditIsAtomicAndHonorsCanceledContext(t *testing.T) {
	store := NewStore()
	permission := ToolPermission{AgentID: "parent-orchestrator", Tool: "terminal", Resource: "workspace", Operation: "execute", Effect: "deny"}
	event := AuditEvent{Actor: "owner", AgentID: permission.AgentID, Action: "permission.changed", Decision: "allow", Resource: permission.Resource, Result: permission.Effect}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.SetPermissionWithAudit(canceled, permission, event); err == nil {
		t.Fatal("canceled permission write succeeded")
	}
	for _, got := range store.Permissions() {
		if got.Tool == permission.Tool && got.Resource == permission.Resource {
			t.Fatal("canceled permission write changed policy")
		}
	}
	before := len(store.AuditEvents())
	if err := store.SetPermissionWithAudit(context.Background(), permission, event); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, got := range store.Permissions() {
		if got.AgentID == permission.AgentID && got.Tool == permission.Tool && got.Resource == permission.Resource && got.Operation == permission.Operation && got.Effect == permission.Effect {
			found = true
		}
	}
	if !found {
		t.Fatal("permission was not stored")
	}
	audit := store.AuditEvents()
	if len(audit) != before+1 || audit[len(audit)-1].Action != "permission.changed" || audit[len(audit)-1].Resource != permission.Resource {
		t.Fatalf("permission audit record missing or duplicated: before=%d after=%+v", before, audit)
	}
}

func TestAppendAuditOnceIsIdempotent(t *testing.T) {
	store := NewStore()
	event := AuditEvent{ID: "relay-event-1", Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: "true"}
	for range 2 {
		if err := store.AppendAuditOnceContext(context.Background(), event); err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	for _, stored := range store.AuditEvents() {
		if stored.ID == event.ID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("event ID persisted %d times, want once", count)
	}
}

func TestClaimTaskIsExclusiveAndAllowsStaleRecovery(t *testing.T) {
	store := NewStore()
	task := store.CreateTask(Task{Objective: "one claim"})
	if !store.ClaimTask(task.ID, time.Now().UTC().Add(-time.Minute)) {
		t.Fatal("first claim failed")
	}
	if store.ClaimTask(task.ID, time.Now().UTC().Add(-time.Minute)) {
		t.Fatal("concurrent claim succeeded")
	}
	if !store.ClaimTask(task.ID, time.Now().UTC().Add(time.Second)) {
		t.Fatal("stale running task could not be recovered")
	}
}

func TestCompleteTaskWithMemoryIsAtomicAndRequiresRunningTask(t *testing.T) {
	store := NewStore()
	task := store.CreateTask(Task{Objective: "persist output", AgentID: "parent-orchestrator"})
	output := MemoryRecord{ID: "result-1", Scope: "task-private", SourceTask: task.ID, Content: "result"}
	if err := store.CompleteTaskWithMemory(task.ID, output); err != ErrConflict {
		t.Fatalf("unclaimed task completion error = %v, want conflict", err)
	}
	if len(store.Memory()) != 0 {
		t.Fatal("result memory was written for a task that was not running")
	}
	if !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("could not claim task")
	}
	event := AuditEvent{Actor: "worker", TaskID: task.ID, Action: "task.agent_output", Decision: "allow", Result: "stored"}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), task.ID, output, event); err != nil {
		t.Fatal(err)
	}
	updated, _ := store.GetTask(task.ID)
	if updated.Status != "awaiting_verification" || len(store.Memory()) != 1 {
		t.Fatalf("task/result not committed together: %#v %#v", updated, store.Memory())
	}
	foundAudit := false
	for _, audit := range store.AuditEvents() {
		if audit.Action == event.Action && audit.TaskID == task.ID {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatal("task result audit event was not committed with result")
	}
	if store.RequeueRunningTask(task.ID) {
		t.Fatal("requeue overwrote a completed task state")
	}
}
