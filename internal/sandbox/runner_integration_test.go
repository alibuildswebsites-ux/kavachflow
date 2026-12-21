//go:build integration

package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRootlessDockerRunsWithEnforcedIsolationAndExportsArtifacts(t *testing.T) {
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
	workspaceRoot := filepath.Join(t.TempDir(), "workspaces")
	artifactRoot := filepath.Join(t.TempDir(), "artifacts")
	manager, err := NewWorkspaceManager(WorkspaceConfig{
		Root: workspaceRoot, ArtifactRoot: artifactRoot, MaxWorkspaceBytes: 16 * 1024 * 1024,
		MaxArtifactBytes: 4 * 1024 * 1024, MaxArtifactFiles: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := manager.CreateWorkspace("integration-task")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteWorkspaceFile(context.Background(), workspace, "input.txt", strings.NewReader("hello from host")); err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	policy.MemoryLimitMB = 128
	policy.CPULimitMilli = 500
	policy.ProcessLimit = 32
	runner := Runner{DockerBinary: "docker", DockerHost: dockerHost, AllowedImages: map[string]struct{}{image: {}}, WorkspaceRoot: workspaceRoot, Timeout: 30 * time.Second, Policy: policy}
	command := `set -eu
[ "$(cat /workspace/input.txt)" = "hello from host" ]
grep -q '^NoNewPrivs:[[:space:]]*1$' /proc/self/status
grep -Eq '^CapEff:[[:space:]]*0+$' /proc/self/status
grep -q '^Seccomp:[[:space:]]*2$' /proc/self/status
[ "$(cat /sys/fs/cgroup/memory.max)" -le 134217728 ]
[ "$(cat /sys/fs/cgroup/pids.max)" -le 32 ]
[ "$(awk '{print $1}' /sys/fs/cgroup/cpu.max)" -le 50000 ]
awk '$2 == "/" { found=1; if ($4 ~ /(^|,)ro(,|$)/) readonly=1 } END { exit !(found && readonly) }' /proc/mounts
[ -d /sys/class/net/lo ]
[ "$(ls /sys/class/net | wc -l | tr -d ' ')" -eq 1 ]
printf 'verified isolated result' > /workspace/result.txt
`
	result, err := runner.RunIsolated(context.Background(), image, workspace, manager, "/bin/sh", "-c", command)
	if err != nil {
		t.Fatalf("RunIsolated() error = %v (code=%d stdout=%q stderr=%q)", err, result.Code, result.Stdout, result.Stderr)
	}
	if result.Code != 0 {
		t.Fatalf("isolated result = %+v", result)
	}
	var artifact *ArtifactRef
	for i := range result.Artifacts {
		if result.Artifacts[i].Name == "result.txt" {
			artifact = &result.Artifacts[i]
		}
	}
	if artifact == nil {
		t.Fatalf("generated result artifact missing from %+v", result.Artifacts)
	}
	if artifact.Name != "result.txt" || artifact.Size != int64(len("verified isolated result")) {
		t.Fatalf("unexpected exported artifact: %+v", artifact)
	}
	data, err := os.ReadFile(artifact.Path)
	if err != nil || string(data) != "verified isolated result" {
		t.Fatalf("artifact data = %q, err=%v", data, err)
	}
}
