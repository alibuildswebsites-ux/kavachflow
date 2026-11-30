package platform

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTaskWorktreeOwnershipIsAuditedAndRecoverable(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	worker := store.CreateAgent(Agent{Name: "worktree worker", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(Task{Objective: "worktree task", AgentID: worker.ID})
	if !store.ClaimTask(task.ID, time.Now()) {
		t.Fatal("claim task")
	}
	item := TaskWorktree{TaskID: task.ID, AgentID: worker.ID, Path: "/private/worktrees/" + task.ID, RepositoryRoot: "/private/project", BaseCommit: strings.Repeat("a", 40)}
	if err := store.CreateTaskWorktreeWithAudit(ctx, item, AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTaskWorktreeWithAudit(ctx, item, AuditEvent{Actor: worker.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate active worktree error=%v", err)
	}
	got, found, err := store.GetTaskWorktree(ctx, task.ID)
	if err != nil || !found || got.BaseCommit != item.BaseCommit {
		t.Fatalf("worktree=%+v found=%v err=%v", got, found, err)
	}
	if err := store.MarkTaskWorktreeRemovedWithAudit(ctx, task.ID, worker.ID, AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.GetTaskWorktree(ctx, task.ID); err != nil || found {
		t.Fatalf("removed worktree found=%v err=%v", found, err)
	}
	if err := store.MarkTaskWorktreeRemovedWithAudit(ctx, task.ID, worker.ID, AuditEvent{Actor: worker.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second removal error=%v", err)
	}
}
