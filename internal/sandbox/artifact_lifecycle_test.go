package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

func TestArtifactLifecycleDeletesVerifiedObjectAndCompletesAudit(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	worker := store.CreateAgent(platform.Agent{Name: "artifact worker", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "export artifact", AgentID: worker.ID})
	if !store.ClaimTask(task.ID, time.Now()) {
		t.Fatal("claim task")
	}
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	artifactID := putTestArtifact(t, artifactRoot, "owner approved output")
	merger, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	digest := artifactID[len("sha256:"):]
	artifact := platform.SandboxArtifact{ID: "lifecycle-artifact", TaskID: task.ID, AgentID: worker.ID, ArtifactID: artifactID, Name: "out.txt", SHA256: digest, Size: int64(len("owner approved output")), Status: "active"}
	if err := store.RegisterSandboxArtifactsWithAudit(ctx, []platform.SandboxArtifact{artifact}, platform.AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatal(err)
	}
	lifecycle := ArtifactLifecycle{Repository: store, Merger: merger}
	if err := lifecycle.Delete(ctx, artifact.ID, "owner"); err != nil {
		t.Fatalf("delete artifact: %v", err)
	}
	if _, found, err := store.GetSandboxArtifact(ctx, artifact.ID); err != nil || found {
		t.Fatalf("deleted artifact remained accessible: found=%v err=%v", found, err)
	}
	if _, err := os.Stat(filepath.Join(artifactRoot, "objects", digest[:2], digest)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("artifact object still exists or stat failed unexpectedly: %v", err)
	}
	if err := lifecycle.Delete(ctx, artifact.ID, "owner"); err != nil {
		t.Fatalf("idempotent deletion did not reconcile a previously deleted record: %v", err)
	}
	var started, completed int
	for _, event := range store.AuditEvents() {
		switch event.Action {
		case "sandbox.artifact.deletion_started":
			started++
		case "sandbox.artifact.deleted":
			completed++
		}
	}
	if started != 1 || completed != 1 {
		t.Fatalf("deletion audit counts started=%d completed=%d", started, completed)
	}
}

func TestArtifactLifecycleFailsClosedWithoutRepositoryOrMerger(t *testing.T) {
	var lifecycle *ArtifactLifecycle
	if err := lifecycle.Delete(context.Background(), "artifact", "owner"); err == nil {
		t.Fatal("unconfigured deletion lifecycle succeeded")
	}
}

func TestArtifactReconciliationRemovesOnlyOldUnreferencedObjectsAndRecovers(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	merger, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	oldID := putTestArtifact(t, artifactRoot, "old legacy object")
	newID := putTestArtifact(t, artifactRoot, "new legacy object")
	oldDigest := oldID[len("sha256:"):]
	newDigest := newID[len("sha256:"):]
	oldPath := filepath.Join(artifactRoot, "objects", oldDigest[:2], oldDigest)
	newPath := filepath.Join(artifactRoot, "objects", newDigest[:2], newDigest)
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	worker := store.CreateAgent(platform.Agent{Name: "artifact worker", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "keep legacy object", AgentID: worker.ID})
	if !store.ClaimTask(task.ID, time.Now()) {
		t.Fatal("claim fixture task")
	}
	content := []byte("referenced legacy object")
	refID := putTestArtifact(t, artifactRoot, string(content))
	refDigest := refID[len("sha256:"):]
	refPath := filepath.Join(artifactRoot, "objects", refDigest[:2], refDigest)
	if err := os.Chtimes(refPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterSandboxArtifactsWithAudit(ctx, []platform.SandboxArtifact{{ID: "legacy-now-registered", TaskID: task.ID, AgentID: worker.ID, ArtifactID: refID, Name: "out.txt", SHA256: refDigest, Size: int64(len(content)), Status: "active", CreatedAt: oldTime}}, platform.AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatal(err)
	}
	lifecycle := ArtifactLifecycle{Repository: store, Merger: merger}
	removed, err := lifecycle.ReconcileOrphanArtifacts(ctx, time.Now().Add(-24*time.Hour), 10)
	if err != nil || removed != 1 {
		t.Fatalf("reconciliation removed=%d err=%v", removed, err)
	}
	for _, item := range []struct {
		path string
		want bool
	}{{oldPath, false}, {newPath, true}, {refPath, true}} {
		_, err := os.Stat(item.path)
		if item.want && err != nil || !item.want && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("artifact %s exists=%v err=%v; want exists=%v", item.path, err == nil, err, item.want)
		}
	}
	pending, err := store.ListPendingOrphanArtifactDeletions(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending orphan tombstones=%+v err=%v", pending, err)
	}
}

func TestArtifactReconciliationRecoversPendingTombstoneAndPreservesNewReference(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	worker := store.CreateAgent(platform.Agent{Name: "artifact worker", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "reference orphan", AgentID: worker.ID})
	if !store.ClaimTask(task.ID, time.Now()) {
		t.Fatal("claim fixture task")
	}
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	merger, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	artifactID := putTestArtifact(t, artifactRoot, "recovery object")
	digest := artifactID[len("sha256:"):]
	path := filepath.Join(artifactRoot, "objects", digest[:2], digest)
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if _, remove, err := store.BeginOrphanArtifactDeletionWithAudit(ctx, artifactID, int64(len("recovery object")), platform.AuditEvent{Actor: "system"}); err != nil || !remove {
		t.Fatalf("reserve pending deletion remove=%v err=%v", remove, err)
	}
	content := []byte("recovery object")
	if err := store.RegisterSandboxArtifactsWithAudit(ctx, []platform.SandboxArtifact{{ID: "new-reference", TaskID: task.ID, AgentID: worker.ID, ArtifactID: artifactID, Name: "recovered.txt", SHA256: digest, Size: int64(len(content)), Status: "active"}}, platform.AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatal(err)
	}
	lifecycle := ArtifactLifecycle{Repository: store, Merger: merger}
	if _, err := lifecycle.ReconcileOrphanArtifacts(ctx, time.Now().Add(-24*time.Hour), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("newly referenced artifact was removed: %v", err)
	}
	pending, err := store.ListPendingOrphanArtifactDeletions(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("preserved tombstone should no longer be pending: %+v err=%v", pending, err)
	}
}

func TestArtifactRetentionPrunesBoundedEligibleArtifacts(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	worker := store.CreateAgent(platform.Agent{Name: "retention worker", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "export artifacts", AgentID: worker.ID})
	if !store.ClaimTask(task.ID, time.Now()) {
		t.Fatal("claim task")
	}
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	merger, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	var artifacts []platform.SandboxArtifact
	for _, content := range []string{"expired one", "expired two"} {
		artifactID := putTestArtifact(t, artifactRoot, content)
		digest := artifactID[len("sha256:"):]
		artifacts = append(artifacts, platform.SandboxArtifact{ID: "retention-" + digest[:8], TaskID: task.ID, AgentID: worker.ID, ArtifactID: artifactID, Name: "out.txt", SHA256: digest, Size: int64(len(content)), Status: "active", CreatedAt: time.Now().Add(-48 * time.Hour)})
	}
	if err := store.RegisterSandboxArtifactsWithAudit(ctx, artifacts, platform.AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatal(err)
	}
	lifecycle := ArtifactLifecycle{Repository: store, Merger: merger}
	deleted, err := lifecycle.PruneBefore(ctx, time.Now().Add(-24*time.Hour), 1)
	if err != nil || deleted != 1 {
		t.Fatalf("bounded retention deleted=%d err=%v", deleted, err)
	}
	remaining, err := store.ListExpiredSandboxArtifacts(ctx, time.Now().Add(-24*time.Hour), 10)
	if err != nil || len(remaining) != 1 {
		t.Fatalf("retention remaining=%+v err=%v", remaining, err)
	}
	if err := RunArtifactRetention(ctx, &lifecycle, 24*time.Hour, time.Hour, 10, nil); err == nil {
		t.Fatal("retention without error reporter was accepted")
	}
}
