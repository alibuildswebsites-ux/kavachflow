package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func sandboxArtifactFixture(taskID, agentID, content string) SandboxArtifact {
	digest := sha256.Sum256([]byte(content))
	contentHash := hex.EncodeToString(digest[:])
	return SandboxArtifact{
		ID: NewTaskID(), TaskID: taskID, AgentID: agentID,
		ArtifactID: "sha256:" + contentHash, Name: "build/output.txt",
		SHA256: contentHash, Size: int64(len(content)), CreatedAt: time.Now().UTC(),
	}
}

func TestRegisterSandboxArtifactsRequiresRunningAssignedAgentAndAuditsAtomically(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	worker := store.CreateAgent(Agent{Name: "sandbox owner", Role: "worker", Status: "active"})
	if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(Task{Objective: "build", AgentID: worker.ID})
	artifact := sandboxArtifactFixture(task.ID, worker.ID, "artifact")
	if err := store.RegisterSandboxArtifactsWithAudit(context.Background(), []SandboxArtifact{artifact}, AuditEvent{Actor: worker.ID}); err == nil {
		t.Fatal("artifact registration for a non-running task was accepted")
	}
	if !store.ClaimTask(task.ID, time.Now()) {
		t.Fatal("claim fixture task")
	}
	if err := store.RegisterSandboxArtifactsWithAudit(context.Background(), []SandboxArtifact{artifact}, AuditEvent{Actor: "another-agent"}); err == nil {
		t.Fatal("artifact registration actor mismatch was accepted")
	}
	if got, _ := store.ListSandboxArtifacts(context.Background(), time.Time{}, "", 10); len(got) != 0 {
		t.Fatalf("denied registration persisted records: %+v", got)
	}
	if err := store.RegisterSandboxArtifactsWithAudit(context.Background(), []SandboxArtifact{artifact}, AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatalf("register assigned task artifact: %v", err)
	}
	items, err := store.ListSandboxArtifacts(context.Background(), time.Time{}, "", 10)
	if err != nil || len(items) != 1 || items[0].ID != artifact.ID || items[0].Status != "active" {
		t.Fatalf("artifact inventory=%+v err=%v", items, err)
	}
	events := store.AuditEvents()
	last := events[len(events)-1]
	if last.Action != "sandbox.artifacts_registered" || last.AgentID != worker.ID || last.TaskID != task.ID {
		t.Fatalf("registration audit=%+v", last)
	}
}

func TestRegisterSandboxArtifactsRejectsInvalidAndDuplicateRecordsAtomically(t *testing.T) {
	store := NewStore()
	worker := store.CreateAgent(Agent{Name: "sandbox owner", Role: "worker", Status: "active"})
	task := store.CreateTask(Task{Objective: "build", AgentID: worker.ID})
	store.ClaimTask(task.ID, time.Now())
	valid := sandboxArtifactFixture(task.ID, worker.ID, "artifact")
	for _, mutate := range []func(*SandboxArtifact){
		func(item *SandboxArtifact) { item.Name = "../secret" },
		func(item *SandboxArtifact) { item.ArtifactID = "sha256:" + strings.Repeat("a", 64) },
		func(item *SandboxArtifact) { item.Size = -1 },
		func(item *SandboxArtifact) { item.AgentID = "other" },
	} {
		invalid := valid
		mutate(&invalid)
		if err := store.RegisterSandboxArtifactsWithAudit(context.Background(), []SandboxArtifact{invalid}, AuditEvent{Actor: worker.ID}); err == nil {
			t.Fatalf("invalid artifact accepted: %+v", invalid)
		}
	}
	if err := store.RegisterSandboxArtifactsWithAudit(context.Background(), []SandboxArtifact{valid, valid}, AuditEvent{Actor: worker.ID}); err == nil {
		t.Fatal("duplicate artifact IDs in one registration accepted")
	}
	items, err := store.ListSandboxArtifacts(context.Background(), time.Time{}, "", 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("failed registration partially persisted: %+v err=%v", items, err)
	}
}

func TestListSandboxArtifactsUsesStableBoundedCursor(t *testing.T) {
	store := NewStore()
	worker := store.CreateAgent(Agent{Name: "sandbox owner", Role: "worker", Status: "active"})
	task := store.CreateTask(Task{Objective: "build", AgentID: worker.ID})
	store.ClaimTask(task.ID, time.Now())
	for _, content := range []string{"one", "two", "three"} {
		item := sandboxArtifactFixture(task.ID, worker.ID, content)
		if err := store.RegisterSandboxArtifactsWithAudit(context.Background(), []SandboxArtifact{item}, AuditEvent{Actor: worker.ID}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := store.ListSandboxArtifacts(context.Background(), time.Time{}, "", 2)
	if err != nil || len(page) != 2 {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	second, err := store.ListSandboxArtifacts(context.Background(), page[1].CreatedAt, page[1].ID, 2)
	if err != nil || len(second) != 1 || second[0].ID == page[0].ID || second[0].ID == page[1].ID {
		t.Fatalf("second page=%+v err=%v", second, err)
	}
	if _, err := store.ListSandboxArtifacts(context.Background(), time.Time{}, "orphan-cursor", 2); err == nil {
		t.Fatal("invalid cursor accepted")
	}
}

func TestSandboxArtifactDeletionIsAuditedRecoverableAndReferenceSafe(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	worker := store.CreateAgent(Agent{Name: "sandbox owner", Role: "worker", Status: "active"})
	if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(Task{Objective: "build", AgentID: worker.ID})
	store.ClaimTask(task.ID, time.Now())
	artifact := sandboxArtifactFixture(task.ID, worker.ID, "artifact")
	if err := store.RegisterSandboxArtifactsWithAudit(ctx, []SandboxArtifact{artifact}, AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatal(err)
	}
	deletion, err := store.BeginSandboxArtifactDeletionWithAudit(ctx, artifact.ID, AuditEvent{Actor: "owner"})
	if err != nil || deletion.Artifact.Status != "deleting" || !deletion.RemoveContent {
		t.Fatalf("begin deletion=%+v err=%v", deletion, err)
	}
	if _, found, err := store.GetSandboxArtifact(ctx, artifact.ID); err != nil || found {
		t.Fatalf("deleting artifact remained visible: found=%v err=%v", found, err)
	}
	if items, err := store.ListSandboxArtifacts(ctx, time.Time{}, "", 10); err != nil || len(items) != 1 || items[0].Status != "deleting" {
		t.Fatalf("owner inventory omitted retryable tombstone: items=%+v err=%v", items, err)
	}
	if err := store.CompleteSandboxArtifactDeletionWithAudit(ctx, artifact.ID, AuditEvent{Actor: "owner"}); err != nil {
		t.Fatalf("complete deletion: %v", err)
	}
	deletion, err = store.BeginSandboxArtifactDeletionWithAudit(ctx, artifact.ID, AuditEvent{Actor: "owner"})
	if err != nil || !deletion.AlreadyDeleted || !deletion.RemoveContent {
		t.Fatalf("repeat deletion did not permit idempotent blob reconciliation: %+v err=%v", deletion, err)
	}
	claim, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "deleted-artifact-claim", TaskID: task.ID, AgentID: worker.ID, Path: "deleted.txt", ExpiresAt: time.Now().Add(time.Minute)}, AuditEvent{Actor: worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	proposal := MergeProposal{ID: "deleted-artifact-proposal", TaskID: task.ID, AgentID: worker.ID, ClaimID: claim.ID, ArtifactID: artifact.ArtifactID, ContentSHA256: artifact.SHA256}
	if _, err := store.CreateMergeProposalWithAudit(ctx, proposal, AuditEvent{Actor: worker.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("proposal against deleted artifact returned %v, want conflict", err)
	}
	recreated := artifact
	recreated.ID += "-recreated"
	recreated.Status = "active"
	if err := store.RegisterSandboxArtifactsWithAudit(ctx, []SandboxArtifact{recreated}, AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatalf("register regenerated content-addressed object: %v", err)
	}
	proposal.ID = "recreated-artifact-proposal"
	if _, err := store.CreateMergeProposalWithAudit(ctx, proposal, AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatalf("proposal against active regenerated artifact: %v", err)
	}
	actions := make([]string, 0)
	for _, event := range store.AuditEvents() {
		if event.Action == "sandbox.artifact.deletion_started" || event.Action == "sandbox.artifact.deleted" {
			actions = append(actions, event.Action)
		}
	}
	if len(actions) != 2 || actions[0] != "sandbox.artifact.deletion_started" || actions[1] != "sandbox.artifact.deleted" {
		t.Fatalf("deletion audit actions=%v", actions)
	}
}

func TestSandboxArtifactDeletionRejectsProposalReferencesAndListsOnlyExpired(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	worker := store.CreateAgent(Agent{Name: "sandbox owner", Role: "worker", Status: "active"})
	if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(Task{Objective: "build", AgentID: worker.ID})
	store.ClaimTask(task.ID, time.Now())
	artifact := sandboxArtifactFixture(task.ID, worker.ID, "artifact")
	artifact.CreatedAt = time.Now().Add(-48 * time.Hour)
	if err := store.RegisterSandboxArtifactsWithAudit(ctx, []SandboxArtifact{artifact}, AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatal(err)
	}
	claim, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "artifact-delete-claim", RootTaskID: task.ID, TaskID: task.ID, AgentID: worker.ID, Path: "out.txt", ExpiresAt: time.Now().Add(time.Minute)}, AuditEvent{Actor: worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.CreateMergeProposalWithAudit(ctx, MergeProposal{ID: "artifact-delete-proposal", TaskID: task.ID, AgentID: worker.ID, ClaimID: claim.ID, ArtifactID: artifact.ArtifactID, ContentSHA256: artifact.SHA256}, AuditEvent{Actor: worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginSandboxArtifactDeletionWithAudit(ctx, artifact.ID, AuditEvent{Actor: "owner"}); err == nil {
		t.Fatal("artifact referenced by a merge proposal was deletable")
	}
	unreferenced := sandboxArtifactFixture(task.ID, worker.ID, "unreferenced")
	unreferenced.CreatedAt = time.Now().Add(-48 * time.Hour)
	if err := store.RegisterSandboxArtifactsWithAudit(ctx, []SandboxArtifact{unreferenced}, AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatal(err)
	}
	if items, err := store.ListExpiredSandboxArtifacts(ctx, time.Now().Add(-24*time.Hour), 10); err != nil || len(items) != 1 || items[0].ID != unreferenced.ID {
		t.Fatalf("expired inventory=%+v err=%v", items, err)
	}
	if items, err := store.ListExpiredSandboxArtifacts(ctx, time.Now().Add(-72*time.Hour), 10); err != nil {
		t.Fatalf("old artifacts query: %v", err)
	} else if len(items) != 0 {
		t.Fatalf("artifact newer than cutoff selected: %+v", items)
	}
}
