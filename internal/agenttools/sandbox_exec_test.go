package agenttools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/controlplane"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/alibuildswebsites-ux/kavachflow/internal/sandbox"
)

type sandboxRunnerFake struct {
	calls     int
	workspace sandbox.Workspace
	command   string
	args      []string
	files     map[string]string
	result    sandbox.Result
	err       error
}

func (f *sandboxRunnerFake) RunIsolated(_ context.Context, _ string, workspace sandbox.Workspace, _ *sandbox.WorkspaceManager, command string, args ...string) (sandbox.Result, error) {
	f.calls++
	f.workspace = workspace
	f.command = command
	f.args = append([]string(nil), args...)
	f.files = make(map[string]string)
	_ = filepathWalk(workspace.Path, func(name, content string) { f.files[name] = content })
	return f.result, f.err
}

func filepathWalk(root string, visit func(string, string)) error {
	return filepath.WalkDir(root, func(name string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(name)
		if err == nil {
			visit(filepath.ToSlash(rel), string(data))
		}
		return err
	})
}

func newSandboxExecTest(t *testing.T, allow bool) (*BoundSandboxExec, *sandboxRunnerFake, *sandbox.WorkspaceManager, *platform.Store, controlplane.Lease) {
	t.Helper()
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	task := store.CreateTask(platform.Task{Objective: "run isolated code", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent task claim failed")
	}
	lease, err := gateway.BeginContext(context.Background(), "parent-orchestrator", task.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if allow {
		if err := store.SetPermissionWithAudit(context.Background(), platform.ToolPermission{
			AgentID: "parent-orchestrator", Tool: "sandbox_exec", Resource: "task:" + task.ID,
			Operation: "execute", Effect: "allow",
		}, platform.AuditEvent{Actor: "owner", Action: "permission.changed", Decision: "allow"}); err != nil {
			t.Fatal(err)
		}
	}
	artifactRoot := t.TempDir()
	manager, err := sandbox.NewWorkspaceManager(sandbox.WorkspaceConfig{
		Root: t.TempDir(), ArtifactRoot: artifactRoot, MaxWorkspaceBytes: 1024, MaxArtifactBytes: 1024, MaxArtifactFiles: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	image := "registry.example/worker@sha256:" + strings.Repeat("a", 64)
	contentHash := sha256.Sum256([]byte("test"))
	digest := hex.EncodeToString(contentHash[:])
	objectDir := filepath.Join(artifactRoot, "objects", digest[:2])
	if err := os.MkdirAll(objectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(objectDir, digest), []byte("test"), 0o400); err != nil {
		t.Fatal(err)
	}
	fake := &sandboxRunnerFake{result: sandbox.Result{Code: 0, Stdout: "done", Artifacts: []sandbox.ArtifactRef{{ID: "sha256:" + digest, Name: "result.txt", SHA256: digest, Size: 4}}}}
	tool, err := NewBoundSandboxExec(fake, manager, gateway, image)
	if err != nil {
		t.Fatal(err)
	}
	return tool, fake, manager, store, lease
}

func TestSandboxExecIsDeniedWithoutOwnerPermission(t *testing.T) {
	tool, runner, _, _, lease := newSandboxExecTest(t, false)
	_, err := tool.execute(context.Background(), lease.ID, lease.TaskID, SandboxExecArgs{Command: "/bin/true"})
	if !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("sandbox execution error = %v, want policy denial", err)
	}
	if runner.calls != 0 {
		t.Fatalf("sandbox runner executed %d times without permission", runner.calls)
	}
}

func TestSandboxExecRequiresTaskBoundLease(t *testing.T) {
	tool, runner, _, _, lease := newSandboxExecTest(t, true)
	for _, test := range []struct {
		name    string
		leaseID string
		taskID  string
	}{
		{name: "missing lease", taskID: lease.TaskID},
		{name: "missing task", leaseID: lease.ID},
		{name: "wrong task", leaseID: lease.ID, taskID: "other-task"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := tool.execute(context.Background(), test.leaseID, test.taskID, SandboxExecArgs{Command: "/bin/true"})
			if err == nil {
				t.Fatal("sandbox execution accepted incomplete or mismatched lease context")
			}
		})
	}
	if runner.calls != 0 {
		t.Fatalf("sandbox runner executed %d times without valid task lease", runner.calls)
	}
}

func TestSandboxExecRunsWithExplicitPermissionAndCleansWorkspace(t *testing.T) {
	tool, runner, manager, store, lease := newSandboxExecTest(t, true)
	digestBytes := sha256.Sum256([]byte("test"))
	digest := hex.EncodeToString(digestBytes[:])
	result, err := tool.execute(context.Background(), lease.ID, lease.TaskID, SandboxExecArgs{
		Command: "/bin/sh", Args: []string{"-c", "cat src/main.txt"},
		Files: []SandboxFile{{Path: "src/main.txt", Content: "hello from task"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if runner.calls != 1 || runner.command != "/bin/sh" || len(runner.args) != 2 || runner.args[1] != "cat src/main.txt" {
		t.Fatalf("sandbox invocation = calls:%d command:%q args:%#v", runner.calls, runner.command, runner.args)
	}
	if runner.files["src/main.txt"] != "hello from task" {
		t.Fatalf("sandbox input files = %#v", runner.files)
	}
	if result.ExitCode != 0 || result.Stdout != "done" || len(result.Artifacts) != 1 {
		t.Fatalf("sandbox result = %+v", result)
	}
	artifacts, err := store.ListSandboxArtifacts(context.Background(), time.Time{}, "", 10)
	if err != nil || len(artifacts) != 1 || artifacts[0].TaskID != lease.TaskID || artifacts[0].AgentID != "parent-orchestrator" || artifacts[0].SHA256 != digest {
		t.Fatalf("durable artifact inventory=%+v err=%v", artifacts, err)
	}
	if _, err := os.Stat(runner.workspace.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("task workspace was not cleaned: %v", err)
	}
	if entries, err := os.ReadDir(manager.Root()); err != nil || len(entries) != 1 {
		t.Fatalf("workspace root state = %v, err=%v", entries, err)
	}
}

func TestSandboxExecRejectsUnsafeAndOverBudgetInputsBeforeExecution(t *testing.T) {
	tool, runner, _, _, lease := newSandboxExecTest(t, true)
	cases := []struct {
		name string
		args SandboxExecArgs
	}{
		{name: "path traversal", args: SandboxExecArgs{Command: "/bin/true", Files: []SandboxFile{{Path: "../escape", Content: "x"}}}},
		{name: "missing command", args: SandboxExecArgs{Files: []SandboxFile{{Path: "safe.txt", Content: "x"}}}},
		{name: "too many arguments", args: SandboxExecArgs{Command: "/bin/true", Args: make([]string, 33)}},
		{name: "too many files", args: SandboxExecArgs{Command: "/bin/true", Files: make([]SandboxFile, 11)}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, err := tool.execute(context.Background(), lease.ID, lease.TaskID, test.args); err == nil {
				t.Fatal("unsafe sandbox input accepted")
			}
		})
	}
	if runner.calls != 0 {
		t.Fatalf("sandbox runner executed %d times for invalid input", runner.calls)
	}
}

func TestSandboxExecConstructorRejectsMutableImageAndMissingDependencies(t *testing.T) {
	tool, runner, manager, store, _ := newSandboxExecTest(t, true)
	_ = tool
	_ = runner
	_ = store
	policy := controlplane.NewPolicyEngine(platform.NewStore())
	gateway := controlplane.NewExecutionGateway(platform.NewStore(), policy, controlplane.NewApprovalBroker(platform.NewStore(), policy), controlplane.NewQuotaManager())
	image := "registry.example/worker:latest"
	if _, err := NewBoundSandboxExec(runner, manager, gateway, image); err == nil {
		t.Fatal("mutable sandbox image accepted")
	}
	if _, err := NewBoundSandboxExec(nil, manager, gateway, "registry.example/worker@sha256:"+strings.Repeat("b", 64)); err == nil {
		t.Fatal("nil sandbox runner accepted")
	}
}

func TestSandboxExecReturnsNonzeroExitAsCompletedResult(t *testing.T) {
	tool, runner, _, _, lease := newSandboxExecTest(t, true)
	runner.result = sandbox.Result{Code: 12, Stdout: "partial output", Stderr: "compile failed"}
	result, err := tool.execute(context.Background(), lease.ID, lease.TaskID, SandboxExecArgs{Command: "/bin/compiler"})
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 12 || result.Stdout != "partial output" || result.Stderr != "compile failed" {
		t.Fatalf("non-zero command was not returned to the agent: %+v", result)
	}
}
