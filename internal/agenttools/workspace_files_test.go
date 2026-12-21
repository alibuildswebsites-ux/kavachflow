package agenttools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/controlplane"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/alibuildswebsites-ux/kavachflow/internal/sandbox"
)

func workspaceFilesFixture(t *testing.T) (*platform.Store, *controlplane.ExecutionGateway, platform.Task, platform.Agent, platform.Task, platform.Agent) {
	t.Helper()
	ctx := context.Background()
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "coordinate", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	first := store.CreateAgent(platform.Agent{Name: "workspace worker one", Role: "worker", Model: "model", Tools: []string{"claim_workspace_file", "release_workspace_file", "propose_artifact_merge", "read_project_file"}})
	second := store.CreateAgent(platform.Agent{Name: "workspace worker two", Role: "worker", Model: "model", Tools: []string{"claim_workspace_file", "release_workspace_file", "propose_artifact_merge", "read_project_file"}})
	for _, agent := range []platform.Agent{first, second} {
		if err := store.SetAgentStatusWithAudit(ctx, agent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
			t.Fatal(err)
		}
	}
	firstTask := store.CreateTask(platform.Task{Objective: "first", AgentID: first.ID, ParentTaskID: parent.ID, Depth: 1})
	secondTask := store.CreateTask(platform.Task{Objective: "second", AgentID: second.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(firstTask.ID, time.Now().Add(-time.Minute)) || !store.ClaimTask(secondTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("worker claims failed")
	}
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	return store, gateway, firstTask, first, secondTask, second
}

func TestBoundGitWorktreeToolsRequireOwnerPermissions(t *testing.T) {
	ctx := context.Background()
	store, gateway, task, agent, _, _ := workspaceFilesFixture(t)
	repository, worktreeRoot := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(repository, "file.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init"}, {"add", "file.txt"}, {"commit", "-m", "initial"}} {
		command := exec.Command("git", append([]string{"-C", repository}, args...)...)
		command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	manager, err := sandbox.NewGitWorktreeManager(repository, worktreeRoot, 64*1024)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := NewBoundGitWorktrees(manager, store, gateway)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := gateway.BeginContext(ctx, agent.ID, task.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bound.create(ctx, lease.ID, task.ID, CreateTaskWorktreeArgs{}); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("create without owner grant error=%v", err)
	}
	store.SetPermission(platform.ToolPermission{AgentID: agent.ID, Tool: "create_task_worktree", Resource: "task:" + task.ID, Operation: "create", Effect: "allow"})
	worktree, err := bound.create(ctx, lease.ID, task.ID, CreateTaskWorktreeArgs{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree.Path, "file.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := bound.inspect(ctx, lease.ID, task.ID, InspectTaskWorktreeArgs{}); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("inspect without owner grant error=%v", err)
	}
	store.SetPermission(platform.ToolPermission{AgentID: agent.ID, Tool: "inspect_task_worktree_diff", Resource: "task:" + task.ID, Operation: "read", Effect: "allow"})
	diff, err := bound.inspect(ctx, lease.ID, task.ID, InspectTaskWorktreeArgs{})
	if err != nil || !strings.Contains(diff.Patch, "changed") {
		t.Fatalf("authorized diff=%+v err=%v", diff, err)
	}
	if err := manager.Remove(ctx, worktree); err != nil {
		t.Fatal(err)
	}
}

func TestBoundProjectReaderRequiresPerPathOwnerGrantAndAudits(t *testing.T) {
	ctx := context.Background()
	store, gateway, task, agent, _, _ := workspaceFilesFixture(t)
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(projectRoot, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectRoot, "src", "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectRoot, "src", "other.go"), []byte("package other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectRoot, "src", "binary.dat"), []byte{0xff, 0x00, 0x80}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectRoot, "src", "settings.txt"), []byte("API_KEY=do-not-expose"), 0o600); err != nil {
		t.Fatal(err)
	}
	merger, err := sandbox.NewProjectMerger(projectRoot, artifactRoot, sandbox.DefaultMaxMergeBytes)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := NewBoundWorkspaceFilesWithProjectReader(store, gateway, merger)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := gateway.BeginContext(ctx, agent.ID, task.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	args := ReadProjectFileArgs{Path: "src/main.go"}
	if _, err := bound.readProjectFile(ctx, lease.ID, task.ID, args); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("read without owner grant error=%v want denied", err)
	}
	store.SetPermission(platform.ToolPermission{AgentID: agent.ID, Tool: "read_project_file", Resource: "project:src/main.go", Operation: "read", Effect: "allow"})
	got, err := bound.readProjectFile(ctx, lease.ID, task.ID, args)
	if err != nil || got.Content != "package main\n" || len(got.ContentHash) != 64 {
		t.Fatalf("authorized read=%+v err=%v", got, err)
	}
	if _, err := bound.readProjectFile(ctx, lease.ID, task.ID, ReadProjectFileArgs{Path: "src/other.go"}); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("ungranted neighboring path error=%v want denied", err)
	}
	store.SetPermission(platform.ToolPermission{AgentID: agent.ID, Tool: "read_project_file", Resource: "project:src/binary.dat", Operation: "read", Effect: "allow"})
	if _, err := bound.readProjectFile(ctx, lease.ID, task.ID, ReadProjectFileArgs{Path: "src/binary.dat"}); err == nil {
		t.Fatal("binary project file was returned as text")
	}
	store.SetPermission(platform.ToolPermission{AgentID: agent.ID, Tool: "read_project_file", Resource: "project:src/settings.txt", Operation: "read", Effect: "allow"})
	if _, err := bound.readProjectFile(ctx, lease.ID, task.ID, ReadProjectFileArgs{Path: "src/settings.txt"}); err == nil {
		t.Fatal("credential-like project content was returned to the agent")
	}
	if _, err := bound.readProjectFile(ctx, lease.ID, task.ID, ReadProjectFileArgs{Path: "src/main.go", MaxBytes: 1<<20 + 1}); err == nil {
		t.Fatal("oversized read request was accepted")
	}
	foundAudit := false
	for _, event := range store.AuditEvents() {
		if event.Action == "tool.authorized" && event.Resource == "project:src/main.go" {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatal("project file read authorization was not audited")
	}
}

func TestBoundWorkspaceToolsRequireOwnerGrantsAndBindClaimsToCurrentLease(t *testing.T) {
	ctx := context.Background()
	store, gateway, firstTask, first, secondTask, second := workspaceFilesFixture(t)
	bound, err := NewBoundWorkspaceFiles(store, gateway)
	if err != nil {
		t.Fatal(err)
	}
	firstLease, err := gateway.BeginContext(ctx, first.ID, firstTask.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	secondLease, err := gateway.BeginContext(ctx, second.ID, secondTask.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bound.claim(ctx, firstLease.ID, firstTask.ID, ClaimWorkspaceFileArgs{Path: "src/main.go"}); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("claim without owner permission error=%v want ErrDenied", err)
	}
	store.SetPermission(platform.ToolPermission{AgentID: first.ID, Tool: "claim_workspace_file", Resource: "task:" + firstTask.ID, Operation: "claim", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: first.ID, Tool: "release_workspace_file", Resource: "task:" + firstTask.ID, Operation: "release", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: first.ID, Tool: "propose_artifact_merge", Resource: "task:" + firstTask.ID, Operation: "propose", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: second.ID, Tool: "claim_workspace_file", Resource: "task:" + secondTask.ID, Operation: "claim", Effect: "allow"})
	claim, err := bound.claim(ctx, firstLease.ID, firstTask.ID, ClaimWorkspaceFileArgs{Path: "src/main.go", ExpiresInSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bound.claim(ctx, secondLease.ID, secondTask.ID, ClaimWorkspaceFileArgs{Path: "src/main.go"}); !errors.Is(err, platform.ErrConflict) {
		t.Fatalf("overlapping sibling claim error=%v want conflict", err)
	}
	if _, err := bound.claim(ctx, secondLease.ID, firstTask.ID, ClaimWorkspaceFileArgs{Path: "src/other.go"}); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("spoofed task argument error=%v want ErrDenied", err)
	}
	proposal, err := bound.propose(ctx, firstLease.ID, firstTask.ID, ProposeArtifactMergeArgs{
		ClaimID: claim.ID, ArtifactID: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		BaseSHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	if err != nil || proposal.Status != "pending" || proposal.TargetPath != "src/main.go" {
		t.Fatalf("propose artifact=%+v err=%v", proposal, err)
	}
	if _, err := bound.propose(ctx, secondLease.ID, secondTask.ID, ProposeArtifactMergeArgs{ClaimID: claim.ID, ArtifactID: proposal.ArtifactID}); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("other worker proposed through another claim error=%v want ErrDenied", err)
	}
	if _, err := bound.release(ctx, firstLease.ID, firstTask.ID, ReleaseWorkspaceFileArgs{ClaimID: claim.ID}); err != nil {
		t.Fatal(err)
	}
}

func TestBoundWorkspaceToolsRejectInvalidPathTTLAndExpiredClaims(t *testing.T) {
	ctx := context.Background()
	store, gateway, task, agent, _, _ := workspaceFilesFixture(t)
	store.SetPermission(platform.ToolPermission{AgentID: agent.ID, Tool: "claim_workspace_file", Resource: "task:" + task.ID, Operation: "claim", Effect: "allow"})
	bound, err := NewBoundWorkspaceFiles(store, gateway)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := gateway.BeginContext(ctx, agent.ID, task.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"../secret", "/etc/passwd", "a\\b", "a//b", "."} {
		if _, err := bound.claim(ctx, lease.ID, task.ID, ClaimWorkspaceFileArgs{Path: value}); err == nil {
			t.Errorf("unsafe path %q was accepted", value)
		}
	}
	if _, err := bound.claim(ctx, lease.ID, task.ID, ClaimWorkspaceFileArgs{Path: "valid.go", ExpiresInSeconds: 10}); err == nil {
		t.Fatal("too-short claim TTL was accepted")
	}
	if _, err := bound.claim(ctx, lease.ID, task.ID, ClaimWorkspaceFileArgs{Path: "valid.go", ExpiresInSeconds: 901}); err == nil {
		t.Fatal("too-long claim TTL was accepted")
	}
}
