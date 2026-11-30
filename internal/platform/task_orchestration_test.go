package platform

import (
	"context"
	"errors"
	"strings"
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
	if ready || !errors.Is(err, ErrDependencyFailed) {
		t.Fatalf("rejected dependency state = %v err=%v, want explicit terminal dependency error", ready, err)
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

func TestRejectedDependencyIsTerminalAndCanBeReportedToWorker(t *testing.T) {
	store := NewStore()
	dependency := store.CreateTask(Task{Objective: "dependency"})
	dependent := store.CreateTask(Task{Objective: "dependent", Dependencies: []string{dependency.ID}})
	if !store.ClaimTask(dependency.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("dependency claim failed")
	}
	output := MemoryRecord{ID: "dependency-output", Scope: "task-private", Category: "agent-output", Content: "unaccepted", Creator: "worker", SourceTask: dependency.ID, Confidence: 0.5, Version: 1, Status: "active"}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), dependency.ID, output, AuditEvent{Actor: "worker"}); err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyTaskWithAudit(context.Background(), dependency.ID, "reject", "owner rejected prerequisite", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	ready, err := store.TaskDependenciesSatisfied(context.Background(), dependent.ID)
	if ready || !errors.Is(err, ErrDependencyFailed) {
		t.Fatalf("rejected dependency state: ready=%v err=%v, want ErrDependencyFailed", ready, err)
	}
}

func TestMarkTaskFailedWithAuditResumesParentOnceAfterLastTerminalChild(t *testing.T) {
	store := NewStore()
	parent := store.CreateTask(Task{Objective: "parent", AgentID: "parent-orchestrator"})
	failedChild := store.CreateTask(Task{Objective: "child that will fail", AgentID: "worker", ParentTaskID: parent.ID, Depth: 1})
	otherChild := store.CreateTask(Task{Objective: "child already reviewed", AgentID: "worker", ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	parentOutput := MemoryRecord{ID: "parent-before-child", Scope: "task-private", Category: "agent-output", Content: "delegated", Creator: "parent-orchestrator", SourceTask: parent.ID, Confidence: 0.5, Version: 1, Status: "active"}
	if err := store.CompleteTaskWithMemoryAndAuditStatus(context.Background(), parent.ID, parentOutput, AuditEvent{Actor: "parent-orchestrator"}, "awaiting_children"); err != nil {
		t.Fatal(err)
	}
	if !store.ClaimTask(otherChild.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("other child claim failed")
	}
	otherOutput := MemoryRecord{ID: "other-child-output", Scope: "task-private", Category: "agent-output", Content: "report", Creator: "worker", SourceTask: otherChild.ID, Confidence: 0.5, Version: 1, Status: "active"}
	if err := store.CompleteTaskWithMemoryAndAudit(context.Background(), otherChild.ID, otherOutput, AuditEvent{Actor: "worker"}); err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyTaskWithAudit(context.Background(), otherChild.ID, "reject", "owner rejected it", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	parentState, _ := store.GetTask(parent.ID)
	if parentState.Status != "awaiting_children" {
		t.Fatalf("parent resumed while a sibling was pending: %s", parentState.Status)
	}
	const failure = "worker exhausted five bounded attempts"
	if err := store.MarkTaskFailedWithAudit(context.Background(), failedChild.ID, failure, AuditEvent{Actor: "system", Action: "task.failed"}); err != nil {
		t.Fatal(err)
	}
	failedState, _ := store.GetTask(failedChild.ID)
	if failedState.Status != "failed" {
		t.Fatalf("failed child status=%s", failedState.Status)
	}
	parentState, _ = store.GetTask(parent.ID)
	if parentState.Status != "queued" {
		t.Fatalf("parent status after all terminal children=%s, want queued", parentState.Status)
	}
	outbox, err := store.PendingOutbox(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	resumeCount := 0
	for _, event := range outbox {
		if event.Type == "task.resume" && event.TaskID == parent.ID {
			resumeCount++
		}
	}
	if resumeCount != 1 {
		t.Fatalf("parent resume events=%d, want exactly 1", resumeCount)
	}
	if err := store.MarkTaskFailedWithAudit(context.Background(), failedChild.ID, "duplicate failure", AuditEvent{Actor: "system"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate failure state change error=%v, want conflict", err)
	}
	outbox, err = store.PendingOutbox(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	resumeCount = 0
	for _, event := range outbox {
		if event.Type == "task.resume" && event.TaskID == parent.ID {
			resumeCount++
		}
	}
	if resumeCount != 1 {
		t.Fatalf("duplicate failure wrote %d parent resume events", resumeCount)
	}
	reports, err := store.ChildReports(context.Background(), parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	var failureReason string
	for _, report := range reports {
		if report.Task.ID == failedChild.ID {
			failureReason = report.FailureReason
		}
	}
	if failureReason != failure {
		t.Fatalf("child report failure reason=%q want %q", failureReason, failure)
	}
}

func TestMarkTaskFailedWithAuditRejectsInvalidNoteAndCanceledContext(t *testing.T) {
	store := NewStore()
	task := store.CreateTask(Task{Objective: "task"})
	if err := store.MarkTaskFailedWithAudit(context.Background(), task.ID, strings.Repeat("x", 1001), AuditEvent{}); err == nil {
		t.Fatal("oversized failure note accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.MarkTaskFailedWithAudit(ctx, task.ID, "failure", AuditEvent{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled failure update error=%v, want context.Canceled", err)
	}
	current, _ := store.GetTask(task.ID)
	if current.Status != "queued" {
		t.Fatalf("invalid failure update changed task to %s", current.Status)
	}
}
