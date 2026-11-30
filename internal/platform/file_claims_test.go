package platform

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func fileClaimFixture(t *testing.T) (*Store, Task, Task, Agent, Agent) {
	t.Helper()
	ctx := context.Background()
	store := NewStore()
	parent := store.CreateTask(Task{Objective: "coordinate file work", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim parent failed")
	}
	first := store.CreateAgent(Agent{Name: "file worker one", Role: "worker", Model: "model", MemoryScopes: []string{"task-private"}})
	second := store.CreateAgent(Agent{Name: "file worker two", Role: "worker", Model: "model", MemoryScopes: []string{"task-private"}})
	for _, agent := range []Agent{first, second} {
		if err := store.SetAgentStatusWithAudit(ctx, agent.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
			t.Fatal(err)
		}
	}
	firstTask := store.CreateTask(Task{Objective: "update file one", AgentID: first.ID, ParentTaskID: parent.ID, Depth: 1})
	secondTask := store.CreateTask(Task{Objective: "update file two", AgentID: second.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(firstTask.ID, time.Now().Add(-time.Minute)) || !store.ClaimTask(secondTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim worker tasks failed")
	}
	return store, parent, firstTask, first, second
}

func TestFileClaimsRejectOverlappingPathsAcrossTaskTree(t *testing.T) {
	ctx := context.Background()
	store, parent, firstTask, firstAgent, secondAgent := fileClaimFixture(t)
	secondTask := Task{}
	for _, task := range store.Tasks() {
		if task.AgentID == secondAgent.ID {
			secondTask = task
		}
	}
	claim := FileClaim{ID: "claim-one", RootTaskID: parent.ID, TaskID: firstTask.ID, AgentID: firstAgent.ID, Path: "internal/agent.go", ExpiresAt: time.Now().Add(5 * time.Minute)}
	created, err := store.CreateFileClaimWithAudit(ctx, claim, AuditEvent{Actor: firstAgent.ID})
	if err != nil || created.Status != "active" || created.ID != claim.ID {
		t.Fatalf("create claim=%+v err=%v", created, err)
	}
	for _, overlapping := range []string{"internal/agent.go", "internal", "internal/agent.go/test.go"} {
		candidate := FileClaim{ID: "claim-conflict-" + strings.ReplaceAll(overlapping, "/", "-"), RootTaskID: parent.ID, TaskID: secondTask.ID, AgentID: secondAgent.ID, Path: overlapping, ExpiresAt: time.Now().Add(time.Minute)}
		if _, err := store.CreateFileClaimWithAudit(ctx, candidate, AuditEvent{Actor: secondAgent.ID}); !errors.Is(err, ErrConflict) {
			t.Errorf("overlapping path %q error=%v want ErrConflict", overlapping, err)
		}
	}
	independent := FileClaim{ID: "claim-independent", RootTaskID: parent.ID, TaskID: secondTask.ID, AgentID: secondAgent.ID, Path: "internal/other.go", ExpiresAt: time.Now().Add(time.Minute)}
	if _, err := store.CreateFileClaimWithAudit(ctx, independent, AuditEvent{Actor: secondAgent.ID}); err != nil {
		t.Fatalf("independent path claim failed: %v", err)
	}
	claims, err := store.FileClaimsForTaskTree(ctx, secondTask.ID)
	if err != nil || len(claims) != 2 {
		t.Fatalf("task-tree claims=%+v err=%v want both active claims", claims, err)
	}
}

func TestFileClaimExpiryReleaseAndTaskOwnership(t *testing.T) {
	ctx := context.Background()
	store, parent, firstTask, firstAgent, secondAgent := fileClaimFixture(t)
	secondTask := Task{}
	for _, task := range store.Tasks() {
		if task.AgentID == secondAgent.ID {
			secondTask = task
		}
	}
	if _, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "invalid", RootTaskID: parent.ID, TaskID: firstTask.ID, AgentID: firstAgent.ID, Path: "../secrets.txt", ExpiresAt: time.Now().Add(time.Minute)}, AuditEvent{}); err == nil {
		t.Fatal("path traversal claim was accepted")
	}
	if _, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "absolute", RootTaskID: parent.ID, TaskID: firstTask.ID, AgentID: firstAgent.ID, Path: "/etc/passwd", ExpiresAt: time.Now().Add(time.Minute)}, AuditEvent{}); err == nil {
		t.Fatal("absolute path claim was accepted")
	}
	if _, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "long", RootTaskID: parent.ID, TaskID: firstTask.ID, AgentID: firstAgent.ID, Path: strings.Repeat("a", 600), ExpiresAt: time.Now().Add(time.Minute)}, AuditEvent{}); err == nil {
		t.Fatal("oversized path claim was accepted")
	}
	if _, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "too-long", RootTaskID: parent.ID, TaskID: firstTask.ID, AgentID: firstAgent.ID, Path: "safe.go", ExpiresAt: time.Now().Add(time.Hour)}, AuditEvent{}); err == nil {
		t.Fatal("claim exceeding maximum TTL was accepted")
	}
	claim, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "claim-release", RootTaskID: parent.ID, TaskID: firstTask.ID, AgentID: firstAgent.ID, Path: "safe.go", ExpiresAt: time.Now().Add(40 * time.Millisecond)}, AuditEvent{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseFileClaimWithAudit(ctx, claim.ID, secondAgent.ID, AuditEvent{Actor: secondAgent.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("other agent released claim: %v", err)
	}
	if err := store.ReleaseFileClaimWithAudit(ctx, claim.ID, firstAgent.ID, AuditEvent{Actor: firstAgent.ID}); err != nil {
		t.Fatalf("owner agent release failed: %v", err)
	}
	if err := store.ReleaseFileClaimWithAudit(ctx, claim.ID, firstAgent.ID, AuditEvent{Actor: firstAgent.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate release error=%v want ErrConflict", err)
	}
	claim, err = store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "claim-expiry", RootTaskID: parent.ID, TaskID: firstTask.ID, AgentID: firstAgent.ID, Path: "safe.go", ExpiresAt: time.Now().Add(40 * time.Millisecond)}, AuditEvent{})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	if _, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "claim-after-expiry", RootTaskID: parent.ID, TaskID: secondTask.ID, AgentID: secondAgent.ID, Path: "safe.go", ExpiresAt: time.Now().Add(time.Minute)}, AuditEvent{}); err != nil {
		t.Fatalf("expired claim blocked a new worker: %v", err)
	}
	ctxCanceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.CreateFileClaimWithAudit(ctxCanceled, FileClaim{ID: "claim-cancelled", RootTaskID: parent.ID, TaskID: secondTask.ID, AgentID: secondAgent.ID, Path: "cancelled.go", ExpiresAt: time.Now().Add(time.Minute)}, AuditEvent{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled claim error=%v want context.Canceled", err)
	}
}

func TestMergeProposalRequiresClaimAndOwnerReviewIsOneTime(t *testing.T) {
	ctx := context.Background()
	store, parent, task, agent, _ := fileClaimFixture(t)
	claim, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "merge-claim", RootTaskID: parent.ID, TaskID: task.ID, AgentID: agent.ID, Path: "internal/file.go", ExpiresAt: time.Now().Add(5 * time.Minute)}, AuditEvent{Actor: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	proposal := MergeProposal{ID: "proposal-invalid", RootTaskID: parent.ID, TaskID: task.ID, AgentID: agent.ID, ClaimID: "missing-claim", ArtifactID: "sha256:" + strings.Repeat("a", 64), ContentSHA256: strings.Repeat("a", 64), BaseSHA256: strings.Repeat("b", 64)}
	if _, err := store.CreateMergeProposalWithAudit(ctx, proposal, AuditEvent{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("proposal without claim error=%v want ErrNotFound", err)
	}
	proposal.ID, proposal.ClaimID = "proposal-valid", claim.ID
	created, err := store.CreateMergeProposalWithAudit(ctx, proposal, AuditEvent{Actor: agent.ID})
	if err != nil || created.Status != "pending" || created.TargetPath != claim.Path {
		t.Fatalf("created merge proposal=%+v err=%v", created, err)
	}
	if err := store.ReviewMergeProposalWithAudit(ctx, created.ID, "approve", "owner reviewed this exact artifact", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	if err := store.ReviewMergeProposalWithAudit(ctx, created.ID, "reject", "duplicate review", AuditEvent{Actor: "owner"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second review error=%v want ErrConflict", err)
	}
	proposals, err := store.MergeProposalsForTaskTree(ctx, task.ID)
	if err != nil || len(proposals) != 1 || proposals[0].Status != "approved" || proposals[0].ReviewNote != "owner reviewed this exact artifact" {
		t.Fatalf("task-tree merge proposals=%+v err=%v", proposals, err)
	}
	if err := store.MarkMergeProposalAppliedWithAudit(ctx, created.ID, AuditEvent{Actor: "owner"}); err != nil {
		t.Fatalf("mark approved proposal applied: %v", err)
	}
	if err := store.MarkMergeProposalAppliedWithAudit(ctx, created.ID, AuditEvent{Actor: "owner"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate applied transition error=%v want ErrConflict", err)
	}
}

func TestMergeProposalRejectsUnsafeArtifactAndHashValues(t *testing.T) {
	ctx := context.Background()
	store, parent, task, agent, _ := fileClaimFixture(t)
	claim, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "claim-validation", RootTaskID: parent.ID, TaskID: task.ID, AgentID: agent.ID, Path: "file.txt", ExpiresAt: time.Now().Add(time.Minute)}, AuditEvent{})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		edit func(*MergeProposal)
	}{
		{name: "artifact reference mismatch", edit: func(p *MergeProposal) {
			p.ArtifactID = "sha256:" + strings.Repeat("a", 64)
			p.ContentSHA256 = strings.Repeat("b", 64)
		}},
		{name: "invalid artifact reference", edit: func(p *MergeProposal) { p.ArtifactID = "../../etc/passwd" }},
		{name: "invalid base digest", edit: func(p *MergeProposal) { p.BaseSHA256 = "not-a-digest" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			proposal := MergeProposal{ID: "invalid-" + strings.ReplaceAll(test.name, " ", "-"), RootTaskID: parent.ID, TaskID: task.ID, AgentID: agent.ID, ClaimID: claim.ID, ArtifactID: "sha256:" + strings.Repeat("a", 64), ContentSHA256: strings.Repeat("a", 64)}
			test.edit(&proposal)
			if _, err := store.CreateMergeProposalWithAudit(ctx, proposal, AuditEvent{}); err == nil {
				t.Fatal("invalid merge proposal was accepted")
			}
		})
	}
}

func TestListMergeProposalsUsesStableBoundedCursor(t *testing.T) {
	ctx := context.Background()
	store, parent, task, agent, _ := fileClaimFixture(t)
	createdAt := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	ids := []string{NewTaskID(), NewTaskID(), NewTaskID()}
	for i, id := range ids {
		digest := strings.Repeat(string(rune('a'+i)), 64)
		claim, err := store.CreateFileClaimWithAudit(ctx, FileClaim{ID: "inventory-claim-" + id, TaskID: task.ID, AgentID: agent.ID, Path: fmt.Sprintf("src/%d.go", i), ExpiresAt: time.Now().Add(time.Minute)}, AuditEvent{})
		if err != nil {
			t.Fatal(err)
		}
		proposal, err := store.CreateMergeProposalWithAudit(ctx, MergeProposal{ID: id, TaskID: task.ID, AgentID: agent.ID, ClaimID: claim.ID, ArtifactID: "sha256:" + digest, ContentSHA256: digest}, AuditEvent{})
		if err != nil {
			t.Fatal(err)
		}
		store.mu.Lock()
		proposal.CreatedAt = createdAt
		store.mergeProposals[id] = proposal
		store.mu.Unlock()
	}
	first, err := store.ListMergeProposals(ctx, time.Time{}, "", 2)
	if err != nil || len(first) != 2 || first[0].ID <= first[1].ID {
		t.Fatalf("first inventory page=%+v err=%v", first, err)
	}
	second, err := store.ListMergeProposals(ctx, first[1].CreatedAt, first[1].ID, 2)
	if err != nil || len(second) != 1 || second[0].ID >= first[1].ID || second[0].RootTaskID != parent.ID {
		t.Fatalf("second inventory page=%+v err=%v", second, err)
	}
	if _, err := store.ListMergeProposals(ctx, time.Time{}, "not-empty", 2); err == nil {
		t.Fatal("incomplete inventory cursor was accepted")
	}
	if _, err := store.ListMergeProposals(ctx, time.Time{}, "", 102); err == nil {
		t.Fatal("oversized inventory page was accepted")
	}
}
