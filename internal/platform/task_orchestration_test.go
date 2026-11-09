package platform

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTaskDependenciesBlockClaimsUntilOwnerVerification(t *testing.T) {
	store := NewStore()
	parent := store.CreateTask(Task{Objective: "parent", AgentID: "parent-orchestrator"})
	child := store.CreateTask(Task{Objective: "child", AgentID: "parent-orchestrator", Dependencies: []string{parent.ID}})

	ready, err := store.TaskDependenciesSatisfied(context.Background(), child.ID)
	if err != nil || ready {
		t.Fatalf("child dependencies before parent result = %v, err=%v; want blocked", ready, err)
	}
	if store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("child was claimed before its dependency completed")
	}
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent task could not be claimed")
	}
	output := MemoryRecord{ID: "parent-output", Scope: "task-private", Category: "agent-output", Content: "parent output", Creator: "parent-orchestrator", SourceTask: parent.ID, Confidence: 0.5, Version: 1, Status: "active"}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), parent.ID, output, AuditEvent{Actor: "parent-orchestrator", Action: "task.agent_output", Decision: "allow"}); err != nil {
		t.Fatal(err)
	}
	ready, err = store.TaskDependenciesSatisfied(context.Background(), child.ID)
	if err != nil || ready {
		t.Fatalf("awaiting-verification parent unblocked child = %v, err=%v", ready, err)
	}
	if err := store.VerifyTaskWithAudit(context.Background(), parent.ID, "accept", "reviewed output", AuditEvent{Actor: "owner", Action: "task.verified"}); err != nil {
		t.Fatal(err)
	}
	ready, err = store.TaskDependenciesSatisfied(context.Background(), child.ID)
	if err != nil || !ready {
		t.Fatalf("verified parent did not unblock child = %v, err=%v", ready, err)
	}
	if !store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("child could not be claimed after dependency completion")
	}
}

func TestVerifyTaskWithAuditIsExactAndAtomic(t *testing.T) {
	store := NewStore()
	task := store.CreateTask(Task{Objective: "verify me", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim failed")
	}
	output := MemoryRecord{ID: "verification-output", Scope: "task-private", Category: "agent-output", Content: "output", Creator: "parent-orchestrator", SourceTask: task.ID, Confidence: 0.5, Version: 1, Status: "active"}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), task.ID, output, AuditEvent{Actor: "parent-orchestrator", TaskID: task.ID, Action: "task.agent_output", Decision: "allow"}); err != nil {
		t.Fatal(err)
	}
	beforeAudit := len(store.AuditEvents())
	if err := store.VerifyTaskWithAudit(context.Background(), task.ID, "maybe", "", AuditEvent{Actor: "owner", Action: "task.verified"}); err == nil {
		t.Fatal("unsupported verification decision accepted")
	}
	if current, ok := store.GetTask(task.ID); !ok || current.Status != "awaiting_verification" {
		t.Fatalf("invalid decision changed task: %+v, found=%v", current, ok)
	}
	if len(store.AuditEvents()) != beforeAudit {
		t.Fatal("invalid verification decision wrote an audit event")
	}
	if err := store.VerifyTaskWithAudit(context.Background(), task.ID, "reject", "acceptance criteria not met", AuditEvent{Actor: "owner", Action: "task.verified"}); err != nil {
		t.Fatal(err)
	}
	if current, ok := store.GetTask(task.ID); !ok || current.Status != "rejected" {
		t.Fatalf("rejected task state = %+v, found=%v", current, ok)
	}
	last := store.AuditEvents()[len(store.AuditEvents())-1]
	if last.Actor != "owner" || last.Decision != "reject" || last.Result != "acceptance criteria not met" || last.TaskID != task.ID {
		t.Fatalf("verification audit = %+v", last)
	}
	if err := store.VerifyTaskWithAudit(context.Background(), task.ID, "accept", "late approval", AuditEvent{Actor: "owner", Action: "task.verified"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second verification error = %v, want conflict", err)
	}
	if err := store.VerifyTaskWithAudit(context.Background(), "missing-task", "accept", "", AuditEvent{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing task verification error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.VerifyTaskWithAudit(ctx, task.ID, "accept", "", AuditEvent{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled verification error = %v", err)
	}
}

func TestRejectedDependencyNeverUnblocksChild(t *testing.T) {
	store := NewStore()
	parent := store.CreateTask(Task{Objective: "parent", AgentID: "parent-orchestrator"})
	child := store.CreateTask(Task{Objective: "child", AgentID: "parent-orchestrator", Dependencies: []string{parent.ID}})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	output := MemoryRecord{ID: "rejected-parent-output", Scope: "task-private", Category: "agent-output", Content: "unaccepted output", Creator: "parent-orchestrator", SourceTask: parent.ID, Confidence: 0.5, Version: 1, Status: "active"}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), parent.ID, output, AuditEvent{Actor: "parent-orchestrator", TaskID: parent.ID, Action: "task.agent_output", Decision: "allow"}); err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyTaskWithAudit(context.Background(), parent.ID, "reject", "not acceptable", AuditEvent{Actor: "owner", Action: "task.verified"}); err != nil {
		t.Fatal(err)
	}
	ready, err := store.TaskDependenciesSatisfied(context.Background(), child.ID)
	if err != nil || ready {
		t.Fatalf("rejected dependency unblocked child = %v err=%v", ready, err)
	}
	if store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("child was claimed after its dependency was rejected")
	}
}

func TestTaskDependenciesSatisfiedReportsMissingAndCanceledRequests(t *testing.T) {
	store := NewStore()
	if _, err := store.TaskDependenciesSatisfied(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing task dependency lookup error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.TaskDependenciesSatisfied(ctx, "anything"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled dependency lookup error = %v", err)
	}
}
