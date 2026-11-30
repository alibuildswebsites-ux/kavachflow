//go:build integration

package platform

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func testPostgresSandboxArtifactInventory(t *testing.T, ctx context.Context, admin, runtime *PostgresStore, suffix string) {
	t.Helper()
	task, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "export sandbox artifact", AgentID: "parent-orchestrator"})
	if err != nil || !runtime.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("prepare sandbox artifact task: task=%+v err=%v", task, err)
	}
	artifact := sandboxArtifactFixture(task.ID, "parent-orchestrator", "postgres sandbox artifact")
	artifact.ID += suffix
	functionName := "ci_reject_sandbox_artifact_audit_" + strings.ReplaceAll(suffix, "-", "_")
	triggerName := functionName + "_trigger"
	createFunction := fmt.Sprintf(`create function %s() returns trigger language plpgsql as $$ begin if new.action='sandbox.artifacts_registered' then raise exception 'injected sandbox artifact audit failure'; end if; return new; end $$`, functionName)
	if _, err := admin.pool.Exec(ctx, createFunction); err != nil {
		t.Fatalf("create artifact audit rollback trigger function: %v", err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf(`create trigger %s before insert on audit_events for each row execute function %s()`, triggerName, functionName)); err != nil {
		t.Fatalf("create artifact audit rollback trigger: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = admin.pool.Exec(cleanupCtx, fmt.Sprintf(`drop trigger if exists %s on audit_events`, triggerName))
		_, _ = admin.pool.Exec(cleanupCtx, fmt.Sprintf(`drop function if exists %s()`, functionName))
	})
	if err := runtime.RegisterSandboxArtifactsWithAudit(ctx, []SandboxArtifact{artifact}, AuditEvent{Actor: "parent-orchestrator"}); err == nil {
		t.Fatal("artifact registration succeeded despite injected audit failure")
	}
	var persisted int
	if err := admin.pool.QueryRow(ctx, `select count(*) from sandbox_artifacts where id=$1`, artifact.ID).Scan(&persisted); err != nil || persisted != 0 {
		t.Fatalf("artifact survived failed atomic audit: count=%d err=%v", persisted, err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf(`drop trigger %s on audit_events`, triggerName)); err != nil {
		t.Fatal(err)
	}
	if err := runtime.RegisterSandboxArtifactsWithAudit(ctx, []SandboxArtifact{artifact}, AuditEvent{Actor: "parent-orchestrator"}); err != nil {
		t.Fatalf("register PostgreSQL sandbox artifact: %v", err)
	}
	items, err := runtime.ListSandboxArtifacts(ctx, time.Time{}, "", 10)
	if err != nil {
		t.Fatalf("list PostgreSQL sandbox artifacts: %v", err)
	}
	found := false
	for _, item := range items {
		if item.ID == artifact.ID && item.TaskID == task.ID && item.ArtifactID == artifact.ArtifactID && item.Status == "active" {
			found = true
		}
	}
	if !found {
		t.Fatalf("registered sandbox artifact absent from inventory: %+v", items)
	}
	if _, found, err := runtime.GetSandboxArtifact(ctx, artifact.ID); err != nil || !found {
		t.Fatalf("sandbox artifact lookup found=%t err=%v", found, err)
	}
	if err := runtime.RegisterSandboxArtifactsWithAudit(ctx, []SandboxArtifact{artifact}, AuditEvent{Actor: "intruder"}); err == nil {
		t.Fatal("non-assigned audit actor accepted")
	}
	deleteFunction := "ci_reject_sandbox_artifact_deletion_audit_" + strings.ReplaceAll(suffix, "-", "_")
	deleteTrigger := deleteFunction + "_trigger"
	createDeleteFunction := fmt.Sprintf(`create function %s() returns trigger language plpgsql as $$ begin if new.action in ('sandbox.artifact.deletion_started','sandbox.artifact.deleted') then raise exception 'injected sandbox artifact deletion audit failure'; end if; return new; end $$`, deleteFunction)
	if _, err := admin.pool.Exec(ctx, createDeleteFunction); err != nil {
		t.Fatalf("create artifact deletion audit trigger function: %v", err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf(`create trigger %s before insert on audit_events for each row execute function %s()`, deleteTrigger, deleteFunction)); err != nil {
		t.Fatalf("create artifact deletion audit trigger: %v", err)
	}
	if _, err := runtime.BeginSandboxArtifactDeletionWithAudit(ctx, artifact.ID, AuditEvent{Actor: "owner"}); err == nil {
		t.Fatal("artifact deletion began despite injected audit failure")
	}
	var status string
	if err := admin.pool.QueryRow(ctx, `select status from sandbox_artifacts where id=$1`, artifact.ID).Scan(&status); err != nil || status != "active" {
		t.Fatalf("failed begin audit changed artifact status=%q err=%v", status, err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf(`drop trigger %s on audit_events`, deleteTrigger)); err != nil {
		t.Fatal(err)
	}
	deletion, err := runtime.BeginSandboxArtifactDeletionWithAudit(ctx, artifact.ID, AuditEvent{Actor: "owner"})
	if err != nil || !deletion.RemoveContent || deletion.Artifact.Status != "deleting" {
		t.Fatalf("begin artifact deletion=%+v err=%v", deletion, err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf(`create trigger %s before insert on audit_events for each row execute function %s()`, deleteTrigger, deleteFunction)); err != nil {
		t.Fatal(err)
	}
	if err := runtime.CompleteSandboxArtifactDeletionWithAudit(ctx, artifact.ID, AuditEvent{Actor: "owner"}); err == nil {
		t.Fatal("artifact deletion finalized despite injected audit failure")
	}
	if err := admin.pool.QueryRow(ctx, `select status from sandbox_artifacts where id=$1`, artifact.ID).Scan(&status); err != nil || status != "deleting" {
		t.Fatalf("failed completion audit lost deletion tombstone status=%q err=%v", status, err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf(`drop trigger %s on audit_events`, deleteTrigger)); err != nil {
		t.Fatal(err)
	}
	if err := runtime.CompleteSandboxArtifactDeletionWithAudit(ctx, artifact.ID, AuditEvent{Actor: "owner"}); err != nil {
		t.Fatalf("complete artifact deletion after audit recovery: %v", err)
	}
	if _, found, err := runtime.GetSandboxArtifact(ctx, artifact.ID); err != nil || found {
		t.Fatalf("deleted artifact lookup found=%v err=%v", found, err)
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = admin.pool.Exec(cleanupCtx, fmt.Sprintf(`drop trigger if exists %s on audit_events`, deleteTrigger))
	_, _ = admin.pool.Exec(cleanupCtx, fmt.Sprintf(`drop function if exists %s()`, deleteFunction))
}

func testPostgresOrphanArtifactReconciliation(t *testing.T, ctx context.Context, admin, runtime *PostgresStore, suffix string) {
	t.Helper()
	artifactID := "sha256:" + strings.Repeat("a", 64)
	functionName := "ci_reject_orphan_artifact_audit_" + strings.ReplaceAll(suffix, "-", "_")
	triggerName := functionName + "_trigger"
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf(`create function %s() returns trigger language plpgsql as $$ begin if new.action='sandbox.orphan_artifact.deletion_started' then raise exception 'injected orphan audit failure'; end if; return new; end $$`, functionName)); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf(`create trigger %s before insert on audit_events for each row execute function %s()`, triggerName, functionName)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runtime.BeginOrphanArtifactDeletionWithAudit(ctx, artifactID, 7, AuditEvent{Actor: "system"}); err == nil {
		t.Fatal("orphan tombstone succeeded despite injected audit failure")
	}
	var count int
	if err := admin.pool.QueryRow(ctx, `select count(*) from sandbox_orphan_artifact_deletions where artifact_id=$1`, artifactID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed audit left tombstone count=%d err=%v", count, err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf(`drop trigger %s on audit_events`, triggerName)); err != nil {
		t.Fatal(err)
	}
	deletion, remove, err := runtime.BeginOrphanArtifactDeletionWithAudit(ctx, artifactID, 7, AuditEvent{Actor: "system"})
	if err != nil || !remove || deletion.Status != "deleting" {
		t.Fatalf("begin orphan deletion=%+v remove=%v err=%v", deletion, remove, err)
	}
	pending, err := runtime.ListPendingOrphanArtifactDeletions(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].ArtifactID != artifactID {
		t.Fatalf("pending orphan tombstones=%+v err=%v", pending, err)
	}
	if err := runtime.CompleteOrphanArtifactDeletionWithAudit(ctx, artifactID, AuditEvent{Actor: "system"}); err != nil {
		t.Fatal(err)
	}
	if pending, err = runtime.ListPendingOrphanArtifactDeletions(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("completed orphan tombstone remained pending=%+v err=%v", pending, err)
	}
	if _, remove, err := runtime.BeginOrphanArtifactDeletionWithAudit(ctx, artifactID, 7, AuditEvent{Actor: "system"}); err != nil || !remove {
		t.Fatalf("orphan file retry after previous delete remove=%v err=%v", remove, err)
	}
	if err := runtime.CompleteOrphanArtifactDeletionWithAudit(ctx, artifactID, AuditEvent{Actor: "system"}); err != nil {
		t.Fatal(err)
	}
	if err := admin.pool.QueryRow(ctx, `select status from sandbox_orphan_artifact_deletions where artifact_id=$1`, artifactID).Scan(&deletion.Status); err != nil || deletion.Status != "deleted" {
		t.Fatalf("orphan tombstone final status=%q err=%v", deletion.Status, err)
	}
	if err := admin.pool.QueryRow(ctx, `select count(*) from audit_events where resource=$1 and action in ('sandbox.orphan_artifact.deletion_started','sandbox.orphan_artifact.deleted')`, artifactID).Scan(&count); err != nil || count != 4 {
		t.Fatalf("orphan lifecycle audit count=%d err=%v", count, err)
	}
}

func testPostgresTaskWorktreeOwnership(t *testing.T, ctx context.Context, admin, runtime *PostgresStore, suffix string) {
	t.Helper()
	workerID := "worktree-worker-" + suffix
	createdAgent, err := runtime.CreateAgentWithAudit(ctx, Agent{ID: workerID, Name: workerID, Role: "worker", Status: "paused", Model: "test"}, AuditEvent{Actor: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	workerID = createdAgent.ID
	if err := runtime.SetAgentStatusWithAudit(ctx, workerID, "active", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "create task worktree", AgentID: workerID})
	if err != nil || !runtime.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("worktree task=%+v err=%v", task, err)
	}
	item := TaskWorktree{TaskID: task.ID, AgentID: workerID, Path: "/tmp/kavachflow-worktrees/" + task.ID, RepositoryRoot: "/tmp/kavachflow-project", BaseCommit: strings.Repeat("b", 40)}
	if err := runtime.CreateTaskWorktreeWithAudit(ctx, item, AuditEvent{Actor: workerID}); err != nil {
		t.Fatal(err)
	}
	got, found, err := runtime.GetTaskWorktree(ctx, task.ID)
	if err != nil || !found || got.Path != item.Path {
		t.Fatalf("worktree=%+v found=%v err=%v", got, found, err)
	}
	if err := runtime.CreateTaskWorktreeWithAudit(ctx, item, AuditEvent{Actor: workerID}); err == nil {
		t.Fatal("duplicate active task worktree accepted")
	}
	if err := runtime.MarkTaskWorktreeRemovedWithAudit(ctx, task.ID, workerID, AuditEvent{Actor: workerID}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := runtime.GetTaskWorktree(ctx, task.ID); err != nil || found {
		t.Fatalf("removed worktree found=%v err=%v", found, err)
	}
	var auditCount int
	if err := admin.pool.QueryRow(ctx, `select count(*) from audit_events where task_id=$1 and action in ('task.worktree_created','task.worktree_removed')`, task.ID).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("worktree audit count=%d err=%v", auditCount, err)
	}
}
