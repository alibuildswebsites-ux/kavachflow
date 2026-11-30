package platform

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestStoreChildReportsReturnsLatestOutputAndOwnerRejectionNote(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	parent := store.CreateTask(Task{Objective: "parent"})
	accepted := store.CreateTask(Task{Objective: "accepted report", AgentID: "worker-a", ParentTaskID: parent.ID, Depth: 1})
	rejected := store.CreateTask(Task{Objective: "rejected report", AgentID: "worker-b", ParentTaskID: parent.ID, Depth: 1})
	missing := store.CreateTask(Task{Objective: "missing output", AgentID: "worker-c", ParentTaskID: parent.ID, Depth: 1})

	for _, child := range []Task{accepted, rejected, missing} {
		if !store.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
			t.Fatalf("claim child %s failed", child.ID)
		}
	}
	putOutput := func(id, content string, updated time.Time) {
		t.Helper()
		if err := store.CompleteTaskWithMemoryAndAudit(ctx, id, MemoryRecord{
			ID: "output-" + id, Scope: "task-private", Category: "agent-output", Content: content,
			Creator: "worker", SourceTask: id, Confidence: 0.5, Version: 1, Status: "active",
			CreatedAt: updated, UpdatedAt: updated,
		}, AuditEvent{Actor: "worker", TaskID: id, Action: "task.agent_output"}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	putOutput(accepted.ID, "accepted verified source report", now)
	putOutput(rejected.ID, "rejected unsupported claim", now)
	if err := store.VerifyTaskWithAudit(ctx, accepted.ID, "accept", "source checked", AuditEvent{Actor: "owner", Action: "task.verified"}); err != nil {
		t.Fatal(err)
	}
	const note = "This source is anonymous and cannot establish the claim."
	if err := store.VerifyTaskWithAudit(ctx, rejected.ID, "reject", note, AuditEvent{Actor: "owner", Action: "task.verified"}); err != nil {
		t.Fatal(err)
	}

	reports, err := store.ChildReports(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 3 {
		t.Fatalf("child report count=%d, want 3", len(reports))
	}
	byID := make(map[string]TaskChildReport, len(reports))
	for _, report := range reports {
		byID[report.Task.ID] = report
	}
	if byID[accepted.ID].Output == nil || byID[accepted.ID].Output.Content != "accepted verified source report" || byID[accepted.ID].VerificationNote != "" {
		t.Fatalf("accepted child report = %+v", byID[accepted.ID])
	}
	if byID[rejected.ID].Output == nil || byID[rejected.ID].Output.Content != "rejected unsupported claim" || byID[rejected.ID].VerificationNote != note {
		t.Fatalf("rejected child report = %+v", byID[rejected.ID])
	}
	if byID[missing.ID].Output != nil || byID[missing.ID].VerificationNote != "" {
		t.Fatalf("child without an output should be explicit: %+v", byID[missing.ID])
	}
}

func TestStoreChildReportsPropagatesCanceledAndMissingParent(t *testing.T) {
	store := NewStore()
	if _, err := store.ChildReports(context.Background(), "missing-parent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing parent error = %v, want ErrNotFound", err)
	}
	parent := store.CreateTask(Task{Objective: "parent"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.ChildReports(ctx, parent.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled child report error = %v, want context.Canceled", err)
	}
}

func TestStoreChildReportsChoosesLatestTaskPrivateOutput(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	parent := store.CreateTask(Task{Objective: "parent"})
	child := store.CreateTask(Task{Objective: "child", ParentTaskID: parent.ID, Depth: 1})
	earlier := time.Now().UTC().Add(-time.Minute)
	later := time.Now().UTC()
	store.PutMemory(MemoryRecord{ID: "child-output-old", Scope: "task-private", Category: "agent-output", Content: "old output", SourceTask: child.ID, UpdatedAt: earlier})
	store.PutMemory(MemoryRecord{ID: "child-output-new", Scope: "task-private", Category: "agent-output", Content: "latest output", SourceTask: child.ID, UpdatedAt: later})
	reports, err := store.ChildReports(ctx, parent.ID)
	if err != nil || len(reports) != 1 || reports[0].Output == nil || reports[0].Output.Content != "latest output" {
		t.Fatalf("latest child report = %+v err=%v", reports, err)
	}
}
