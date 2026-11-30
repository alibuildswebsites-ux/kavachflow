//go:build integration

package platform

import (
	"context"
	"testing"
	"time"
)

func testPostgresVerifierRetry(t *testing.T, ctx context.Context, admin, runtime *PostgresStore, suffix string) {
	t.Helper()
	task, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "verify saved result", AgentID: "parent-orchestrator", Acceptance: []string{"build passes"}})
	if err != nil {
		t.Fatalf("create verifier retry task: %v", err)
	}
	if !runtime.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim verifier retry fixture task")
	}
	first := MemoryRecord{ID: "verify-output-" + suffix, Scope: "task-private", Category: "agent-output", Content: "build passes", Creator: "parent-orchestrator", SourceTask: task.ID, Version: 1, Status: "active", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := runtime.CompleteTaskWithMemoryAndAudit(ctx, task.ID, first, AuditEvent{Actor: "parent-orchestrator", TaskID: task.ID, Action: "task.agent_output"}); err != nil {
		t.Fatalf("save verifier retry fixture output: %v", err)
	}
	if err := runtime.QueueVerifierRetry(ctx, task.ID, AuditEvent{Actor: "owner"}); err != nil {
		t.Fatalf("queue PostgreSQL verifier retry: %v", err)
	}
	current, found := runtime.GetTask(task.ID)
	if !found || current.Status != "verifier_queued" {
		t.Fatalf("verifier task status=%+v found=%t", current, found)
	}
	if !runtime.ClaimVerifierRetry(ctx, task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim PostgreSQL verifier retry")
	}
	if runtime.ClaimVerifierRetry(ctx, task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("duplicate PostgreSQL verifier event claimed a live retry")
	}
	second := first
	second.ID, second.Content, second.Version, second.Provenance = "verify-output-retry-"+suffix, "build passes\nverified", 2, "verifier-retry"
	if err := runtime.CompleteVerifierRetry(ctx, task.ID, second, AuditEvent{Actor: "system"}); err != nil {
		t.Fatalf("persist PostgreSQL verifier retry: %v", err)
	}
	current, found = runtime.GetTask(task.ID)
	output, outputFound, err := runtime.GetTaskOutput(ctx, task.ID)
	if err != nil || !found || current.Status != "awaiting_verification" || !outputFound || output.Version != 2 || output.Content != second.Content {
		t.Fatalf("reloaded retry state task=%+v found=%t output=%+v outputFound=%t err=%v", current, found, output, outputFound, err)
	}
	if err := runtime.QueueVerifierRetry(ctx, task.ID, AuditEvent{Actor: "attacker"}); err == nil {
		t.Fatal("non-owner PostgreSQL verifier retry was allowed")
	}
	var outboxCount int
	if err := admin.pool.QueryRow(ctx, `select count(*) from task_outbox where task_id=$1 and event_type='task.verify'`, task.ID).Scan(&outboxCount); err != nil || outboxCount != 1 {
		t.Fatalf("durable task.verify outbox count=%d err=%v", outboxCount, err)
	}
}
