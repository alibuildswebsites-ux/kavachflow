//go:build integration

package agenttools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/controlplane"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/alibuildswebsites-ux/kavachflow/internal/sandbox"
)

func TestOwnerAuthorizedSandboxToolExecutesInRootlessContainer(t *testing.T) {
	dockerHost := os.Getenv("KAVACHFLOW_SANDBOX_DOCKER_HOST")
	image := os.Getenv("KAVACHFLOW_SANDBOX_TEST_IMAGE")
	if dockerHost == "" && image == "" {
		if os.Getenv("KAVACHFLOW_REQUIRE_ROOTLESS_SANDBOX") == "1" {
			t.Fatal("rootless Docker integration environment is required")
		}
		t.Skip("rootless Docker integration environment not configured; set KAVACHFLOW_SANDBOX_DOCKER_HOST and KAVACHFLOW_SANDBOX_TEST_IMAGE to enable")
	}
	if dockerHost == "" || image == "" {
		t.Fatal("KAVACHFLOW_SANDBOX_DOCKER_HOST and KAVACHFLOW_SANDBOX_TEST_IMAGE must be configured together")
	}
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	task := store.CreateTask(platform.Task{Objective: "run owner-authorized isolated command", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent task claim failed")
	}
	lease, err := gateway.BeginContext(context.Background(), "parent-orchestrator", task.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// No permission is installed before this point; the owner grants one exact
	// task resource and operation for this test only.
	if err := store.SetPermissionWithAudit(context.Background(), platform.ToolPermission{
		AgentID: "parent-orchestrator", Tool: "sandbox_exec", Resource: "task:" + task.ID,
		Operation: "execute", Effect: "allow",
	}, platform.AuditEvent{Actor: "owner", TaskID: task.ID, Action: "permission.changed", Decision: "allow", Resource: "task:" + task.ID}); err != nil {
		t.Fatal(err)
	}
	workspaceRoot := filepath.Join(t.TempDir(), "workspaces")
	artifactRoot := filepath.Join(t.TempDir(), "artifacts")
	manager, err := sandbox.NewWorkspaceManager(sandbox.WorkspaceConfig{
		Root: workspaceRoot, ArtifactRoot: artifactRoot, MaxWorkspaceBytes: 16 * 1024 * 1024,
		MaxArtifactBytes: 4 * 1024 * 1024, MaxArtifactFiles: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	imagePolicy := sandbox.DefaultPolicy()
	imagePolicy.MemoryLimitMB = 128
	imagePolicy.CPULimitMilli = 500
	imagePolicy.ProcessLimit = 32
	runner := sandbox.Runner{
		DockerHost: dockerHost, DockerBinary: "docker", AllowedImages: map[string]struct{}{image: {}},
		WorkspaceRoot: workspaceRoot, Timeout: 30 * time.Second, Policy: imagePolicy,
	}
	if err := runner.ValidateReady(context.Background()); err != nil {
		t.Fatalf("rootless sandbox preflight: %v", err)
	}
	tool, err := NewBoundSandboxExec(runner, manager, gateway, image)
	if err != nil {
		t.Fatal(err)
	}
	result, err := tool.execute(context.Background(), lease.ID, task.ID, SandboxExecArgs{
		Command: "/bin/sh",
		Args: []string{"-c", `set -eu
[ "$(cat /workspace/input.txt)" = "owner task input" ]
grep -q '^NoNewPrivs:[[:space:]]*1$' /proc/self/status
grep -Eq '^CapEff:[[:space:]]*0+$' /proc/self/status
grep -q '^Seccomp:[[:space:]]*2$' /proc/self/status
[ "$(cat /sys/fs/cgroup/memory.max)" -le 134217728 ]
[ "$(cat /sys/fs/cgroup/pids.max)" -le 32 ]
[ "$(awk '{print $1}' /sys/fs/cgroup/cpu.max)" -le 50000 ]
awk '$2 == "/" { found=1; if ($4 ~ /(^|,)ro(,|$)/) readonly=1 } END { exit !(found && readonly) }' /proc/mounts
[ -d /sys/class/net/lo ]
[ "$(ls /sys/class/net | wc -l | tr -d ' ')" -eq 1 ]
printf 'verified owner-authorized result' > /workspace/result.txt
`},
		Files: []SandboxFile{{Path: "input.txt", Content: "owner task input"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("sandbox tool exited %d: stderr=%q", result.ExitCode, result.Stderr)
	}
	var found bool
	for _, artifact := range result.Artifacts {
		if artifact.Name != "result.txt" {
			continue
		}
		found = true
		data, err := os.ReadFile(artifact.Path)
		if err != nil || string(data) != "verified owner-authorized result" {
			t.Fatalf("verified artifact = %q err=%v", data, err)
		}
	}
	if !found {
		t.Fatalf("generated result not exported: %+v", result.Artifacts)
	}
	if _, err := os.Stat(filepath.Join(workspaceRoot, task.ID)); err != nil {
		t.Fatalf("workspace task directory missing: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(workspaceRoot, task.ID))
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary run workspace was not removed: %v err=%v", entries, err)
	}
	if len(result.Artifacts) > 10 || strings.TrimSpace(result.Stdout) != "" {
		// The command writes its result as an artifact; no unbounded stdout is
		// required to hand the result back to the owner.
		t.Fatalf("unexpected sandbox output shape: %+v", result)
	}
}
