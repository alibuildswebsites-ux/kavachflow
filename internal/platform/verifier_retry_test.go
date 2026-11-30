package platform

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestVerifierRetryIsOwnerQueuedBoundedAndIdempotentlyClaimed(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	task := store.CreateTask(Task{Objective: "Build and test", AgentID: "parent-orchestrator", Acceptance: []string{"Build succeeds"}})
	if !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("task claim failed")
	}
	if err := store.CompleteTaskWithMemoryAndAudit(ctx, task.ID, MemoryRecord{ID: "first-output", Scope: "task-private", Category: "agent-output", Content: "Build succeeded", Creator: "parent-orchestrator", SourceTask: task.ID, Version: 1, Status: "active"}, AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	if err := store.QueueVerifierRetry(ctx, task.ID, AuditEvent{Actor: "worker"}); err == nil {
		t.Fatal("non-owner queued verifier retry")
	}
	for retry := 0; retry < MaxVerifierRetryRequests; retry++ {
		if err := store.QueueVerifierRetry(ctx, task.ID, AuditEvent{Actor: "owner"}); err != nil {
			t.Fatalf("queue verifier retry %d: %v", retry+1, err)
		}
		current, _ := store.GetTask(task.ID)
		if current.Status != "verifier_queued" {
			t.Fatalf("queued task status=%s", current.Status)
		}
		if !store.ClaimVerifierRetry(ctx, task.ID, time.Now().Add(-time.Minute)) {
			t.Fatal("first retry claim failed")
		}
		if store.ClaimVerifierRetry(ctx, task.ID, time.Now().Add(-time.Minute)) {
			t.Fatal("duplicate retry event claimed a running verifier")
		}
		if err := store.AbortVerifierRetry(ctx, task.ID, AuditEvent{Actor: "system"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.QueueVerifierRetry(ctx, task.ID, AuditEvent{Actor: "owner"}); err == nil {
		t.Fatal("retry request limit was not enforced")
	}
	current, _ := store.GetTask(task.ID)
	if current.Status != "awaiting_verification" {
		t.Fatalf("failed verifier retry did not restore owner-review state: %s", current.Status)
	}
	events, err := store.PendingOutbox(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	queued := 0
	for _, event := range events {
		if event.Type == "task.verify" && event.TaskID == task.ID {
			queued++
		}
	}
	if queued != MaxVerifierRetryRequests {
		t.Fatalf("durable verifier retry outbox entries=%d", queued)
	}
}

func TestGetTaskOutputReturnsNewestActiveVersion(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	task := store.CreateTask(Task{Objective: "verify", AgentID: "parent-orchestrator"})
	for index, content := range []string{"worker output", "worker output\n\n--- Independent verification (advisory; owner decision required) ---\nreport"} {
		store.PutMemory(MemoryRecord{ID: strings.Repeat(string(rune('a'+index)), 24), Scope: "task-private", Category: "agent-output", Content: content, SourceTask: task.ID, Status: "active", Version: index + 1, UpdatedAt: time.Now().Add(time.Duration(index) * time.Second)})
	}
	got, found, err := store.GetTaskOutput(ctx, task.ID)
	if err != nil || !found || got.Version != 2 {
		t.Fatalf("latest output=%+v found=%v err=%v", got, found, err)
	}
}

func TestOwnerCanRecoverStaleVerifierExecution(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	task := store.CreateTask(Task{Objective: "verify", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("task claim failed")
	}
	if err := store.CompleteTaskWithMemoryAndAudit(ctx, task.ID, MemoryRecord{ID: "stale-output", Scope: "task-private", Category: "agent-output", Content: "evidence", Creator: "parent-orchestrator", SourceTask: task.ID, Version: 1, Status: "active"}, AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	if err := store.QueueVerifierRetry(ctx, task.ID, AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	if !store.ClaimVerifierRetry(ctx, task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("first claim failed")
	}
	store.mu.Lock()
	stale := store.tasks[task.ID]
	stale.UpdatedAt = time.Now().Add(-VerifierRetryStaleAfter - time.Second)
	store.tasks[task.ID] = stale
	store.mu.Unlock()
	if err := store.QueueVerifierRetry(ctx, task.ID, AuditEvent{Actor: "owner"}); err != nil {
		t.Fatalf("owner could not recover stale verifier: %v", err)
	}
	if current, _ := store.GetTask(task.ID); current.Status != "verifier_queued" {
		t.Fatalf("recovered verifier state=%s", current.Status)
	}
}
