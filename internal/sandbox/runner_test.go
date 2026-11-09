package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunnerRejectsUnallowlistedImage(t *testing.T) {
	dir := t.TempDir()
	trusted := "registry.example/worker@sha256:" + strings.Repeat("a", 64)
	runner := Runner{Policy: DefaultPolicy(), AllowedImages: map[string]struct{}{trusted: {}}, WorkspaceRoot: dir}
	if _, err := runner.Run(context.Background(), "registry.example/other@sha256:"+strings.Repeat("b", 64), dir, "echo", "ok"); err == nil {
		t.Fatal("unallowlisted image was accepted")
	}
	if _, err := runner.Run(context.Background(), "registry.example/worker:latest", dir, "echo", "ok"); err == nil {
		t.Fatal("mutable image tag was accepted")
	}
	emptyAllowlist := Runner{Policy: DefaultPolicy(), WorkspaceRoot: dir}
	if _, err := emptyAllowlist.Run(context.Background(), trusted, dir, "echo", "ok"); err == nil {
		t.Fatal("image was accepted when no images were allowlisted")
	}
}

func TestRunnerRejectsRootWorkspace(t *testing.T) {
	image := "registry.example/worker@sha256:" + strings.Repeat("a", 64)
	runner := Runner{Policy: DefaultPolicy(), AllowedImages: map[string]struct{}{image: {}}, WorkspaceRoot: string(os.PathSeparator)}
	if _, err := runner.Run(context.Background(), image, string(os.PathSeparator), "echo", "ok"); err == nil {
		t.Fatal("root workspace was accepted")
	}
}

func TestRunnerCapsConfiguredRuntime(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "task")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	image := "registry.example/worker@sha256:" + strings.Repeat("d", 64)
	runner := Runner{Timeout: 31 * time.Minute, WorkspaceRoot: root, AllowedImages: map[string]struct{}{image: {}}, Policy: DefaultPolicy()}
	if _, err := runner.Run(context.Background(), image, workspace, "/usr/bin/worker"); err == nil || !strings.Contains(err.Error(), "cannot exceed 30 minutes") {
		t.Fatalf("overlong runtime error = %v", err)
	}
}

func TestRunnerRequiresRootlessDaemonAndWorkspaceConfinement(t *testing.T) {
	root := t.TempDir()
	manager, err := NewWorkspaceManager(WorkspaceConfig{Root: root, ArtifactRoot: t.TempDir(), MaxWorkspaceBytes: 1024, MaxArtifactBytes: 1024, MaxArtifactFiles: 5})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := manager.CreateWorkspace("task-1")
	if err != nil {
		t.Fatal(err)
	}
	docker := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(docker, []byte(`#!/bin/sh
case "$1" in
 info) printf '["name=rootless","name=seccomp,profile=builtin"]|2|systemd' ;;
 create) printf 'test-container-id' ;;
 start) exit 0 ;;
 exec)
   if [ "$2" = "-i" ]; then cat >/dev/null;
   elif [ "$2" = "--workdir" ]; then printf ran;
   else exit 0; fi ;;
 rm) exit 0 ;;
 *) exit 99 ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	image := "registry.example/worker@sha256:" + strings.Repeat("a", 64)
	runner := Runner{DockerBinary: docker, AllowedImages: map[string]struct{}{image: {}}, WorkspaceRoot: root, Policy: DefaultPolicy()}
	result, err := runner.RunIsolated(context.Background(), image, workspace, manager, "/usr/bin/worker")
	if err != nil || result.Stdout != "ran" {
		t.Fatalf("rootless sandbox run = (%+v, %v)", result, err)
	}

	outside := t.TempDir()
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	foreignWorkspace := Workspace{TaskID: workspace.TaskID, RunID: workspace.RunID, Path: link}
	if _, err := runner.RunIsolated(context.Background(), image, foreignWorkspace, manager, "/usr/bin/worker"); err == nil {
		t.Fatal("symlink workspace outside workspace root was accepted")
	}

	rootful := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(rootful, []byte(`#!/bin/sh
printf '["name=seccomp,profile=default"]|2|systemd'
`), 0o700); err != nil {
		t.Fatal(err)
	}
	runner.DockerBinary = rootful
	if _, err := runner.RunIsolated(context.Background(), image, workspace, manager, "/usr/bin/worker"); err == nil {
		t.Fatal("rootful Docker daemon was accepted")
	}
}

func TestRunnerRejectsRootlessDockerWithoutEnforceableCgroups(t *testing.T) {
	root := t.TempDir()
	manager, err := NewWorkspaceManager(WorkspaceConfig{Root: root, ArtifactRoot: t.TempDir(), MaxWorkspaceBytes: 1024, MaxArtifactBytes: 1024, MaxArtifactFiles: 5})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := manager.CreateWorkspace("task-cgroups")
	if err != nil {
		t.Fatal(err)
	}
	image := "registry.example/worker@sha256:" + strings.Repeat("e", 64)
	for _, config := range []string{
		`["name=rootless","name=seccomp,profile=builtin"]|1|systemd`,
		`["name=rootless","name=seccomp,profile=builtin"]|2|cgroupfs`,
	} {
		docker := filepath.Join(t.TempDir(), "docker")
		if err := os.WriteFile(docker, []byte("#!/bin/sh\nprintf '"+config+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		runner := Runner{DockerBinary: docker, AllowedImages: map[string]struct{}{image: {}}, WorkspaceRoot: root, Policy: DefaultPolicy()}
		if _, err := runner.RunIsolated(context.Background(), image, workspace, manager, "/usr/bin/worker"); err == nil || !strings.Contains(err.Error(), "cgroup v2") {
			t.Fatalf("Docker configuration %q error=%v, want cgroup enforcement rejection", config, err)
		}
	}
}

func TestRunnerCleansContainerAfterCancellation(t *testing.T) {
	root := t.TempDir()
	manager, err := NewWorkspaceManager(WorkspaceConfig{Root: root, ArtifactRoot: t.TempDir(), MaxWorkspaceBytes: 1024, MaxArtifactBytes: 1024, MaxArtifactFiles: 5})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := manager.CreateWorkspace("task-cancel")
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "cleaned")
	docker := filepath.Join(t.TempDir(), "docker")
	script := `#!/bin/sh
case "$1" in
  info) printf '["name=rootless","name=seccomp,profile=builtin"]|2|systemd' ;;
  create) printf 'cancel-container-id' ;;
  start) exit 0 ;;
  exec)
    if [ "$2" = "-i" ]; then cat >/dev/null;
    elif [ "$2" = "--workdir" ]; then exec sleep 10;
    else exit 0; fi ;;
  rm) printf cleaned > ` + marker + ` ;;
esac
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	image := "registry.example/worker@sha256:" + strings.Repeat("c", 64)
	runner := Runner{DockerBinary: docker, AllowedImages: map[string]struct{}{image: {}}, WorkspaceRoot: root, Policy: DefaultPolicy(), Timeout: 2 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = runner.RunIsolated(ctx, image, workspace, manager, "/usr/bin/worker")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled run error = %v, want context deadline exceeded", err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "cleaned" {
		t.Fatalf("cleanup marker = %q, %v", data, err)
	}
}

func TestRunnerRunIsolatedUsesBoundedTmpfsAndExportsArtifacts(t *testing.T) {
	root := t.TempDir()
	artifactRoot := t.TempDir()
	manager, err := NewWorkspaceManager(WorkspaceConfig{Root: root, ArtifactRoot: artifactRoot, MaxWorkspaceBytes: 1024 * 1024, MaxArtifactBytes: 1024 * 1024, MaxArtifactFiles: 5})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := manager.CreateWorkspace("task-123")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteWorkspaceFile(context.Background(), workspace, "input.txt", strings.NewReader("input")); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "artifacts.tar")
	if err := os.WriteFile(archive, tarFixture(t, struct {
		name, data string
		typeflag   byte
	}{name: "result.txt", data: "from sandbox"}), 0o600); err != nil {
		t.Fatal(err)
	}
	argsLog := filepath.Join(t.TempDir(), "args.log")
	cleanupMarker := filepath.Join(t.TempDir(), "cleanup.marker")
	docker := filepath.Join(t.TempDir(), "docker")
	script := `#!/bin/sh
printf '<%s>\n' "$@" >> ` + argsLog + `
case "$1" in
  info) printf '["name=rootless","name=seccomp,profile=builtin"]|2|systemd' ;;
  create) printf 'test-container-id' ;;
  cp) exit 0 ;;
  start) exit 0 ;;
  exec)
    if [ "$2" = "-i" ]; then cat >/dev/null;
    elif [ "$3" = "/bin/sh" ]; then cat ` + archive + `;
    else printf 'sandbox stdout'; printf 'sandbox stderr' >&2; fi ;;
  rm) printf cleaned > ` + cleanupMarker + ` ;;
  *) exit 99 ;;
esac
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	image := "registry.example/worker@sha256:" + strings.Repeat("a", 64)
	runner := Runner{DockerBinary: docker, AllowedImages: map[string]struct{}{image: {}}, WorkspaceRoot: root, Policy: DefaultPolicy()}
	result, err := runner.RunIsolated(context.Background(), image, workspace, manager, "/bin/sh", "-c", "printf generated > result.txt")
	if err != nil {
		t.Fatal(err)
	}
	if result.Code != 0 || result.Stdout != "sandbox stdout" || result.Stderr != "sandbox stderr" {
		t.Fatalf("sandbox process result = %+v", result)
	}
	if len(result.Artifacts) != 1 {
		logged, _ := os.ReadFile(argsLog)
		t.Fatalf("sandbox exported %d artifacts, want 1; Docker args: %s", len(result.Artifacts), logged)
	}
	content, err := os.ReadFile(result.Artifacts[0].Path)
	if err != nil || string(content) != "from sandbox" {
		t.Fatalf("artifact = %q, err=%v", content, err)
	}
	if data, err := os.ReadFile(cleanupMarker); err != nil || string(data) != "cleaned" {
		t.Fatalf("container cleanup marker = %q, err=%v", data, err)
	}
	logged, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"<--network=none>", "<--read-only>", "<--cap-drop=ALL>", "<--security-opt=seccomp=builtin>", "<--tmpfs>", "</workspace:rw,noexec,nosuid,nodev,size=1048576", "<tar -cf - -C /workspace .>"} {
		if !strings.Contains(string(logged), expected) {
			t.Errorf("Docker invocation omitted %q:\n%s", expected, logged)
		}
	}
	if strings.Contains(string(logged), "type=bind") {
		t.Fatalf("isolated execution used an unbounded host bind mount:\n%s", logged)
	}
}

func TestRunnerRunIsolatedRejectsUnownedWorkspaceAndCleansOnCancellation(t *testing.T) {
	root := t.TempDir()
	manager, err := NewWorkspaceManager(WorkspaceConfig{Root: root, ArtifactRoot: t.TempDir(), MaxWorkspaceBytes: 1024, MaxArtifactBytes: 1024, MaxArtifactFiles: 5})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := manager.CreateWorkspace("task-123")
	if err != nil {
		t.Fatal(err)
	}
	image := "registry.example/worker@sha256:" + strings.Repeat("b", 64)
	runner := Runner{AllowedImages: map[string]struct{}{image: {}}, WorkspaceRoot: root, Policy: DefaultPolicy()}
	outside, err := NewWorkspaceManager(WorkspaceConfig{Root: t.TempDir(), ArtifactRoot: t.TempDir(), MaxWorkspaceBytes: 1024, MaxArtifactBytes: 1024, MaxArtifactFiles: 5})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := outside.CreateWorkspace("task-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.RunIsolated(context.Background(), image, foreign, manager, "/bin/true"); err == nil {
		t.Fatal("workspace owned by another manager was accepted")
	}

	marker := filepath.Join(t.TempDir(), "cleanup.marker")
	docker := filepath.Join(t.TempDir(), "docker")
	script := `#!/bin/sh
case "$1" in
  info) printf '["name=rootless","name=seccomp,profile=builtin"]|2|systemd' ;;
  create) printf 'cancel-container-id' ;;
  cp) exit 0 ;;
  start) exit 0 ;;
  exec)
    if [ "$2" = "-i" ]; then cat >/dev/null;
    elif [ "$2" = "--workdir" ]; then exec sleep 10;
    else exit 0; fi ;;
  rm) printf cleaned > ` + marker + ` ;;
esac
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	runner.DockerBinary = docker
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := runner.RunIsolated(ctx, image, workspace, manager, "/bin/sleep", "10"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled isolated run error = %v", err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "cleaned" {
		t.Fatalf("canceled container cleanup marker = %q, err=%v", data, err)
	}
}

func TestRunnerPassesDedicatedDockerHostWithoutMutatingGlobalEnvironment(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "task")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(t.TempDir(), "docker-host")
	docker := filepath.Join(t.TempDir(), "docker")
	script := `#!/bin/sh
printf '%s' "$DOCKER_HOST" > ` + seen + `
case "$1" in
  info) printf '["name=rootless","name=seccomp,profile=builtin"]|2|systemd' ;;
  create) printf 'test-container-id' ;;
  start) exit 0 ;;
  exec)
    if [ "$2" = "-i" ]; then cat >/dev/null;
    elif [ "$2" = "--workdir" ]; then printf done;
    else exit 0; fi ;;
  rm) exit 0 ;;
  *) exit 99 ;;
esac
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	image := "registry.example/worker@sha256:" + strings.Repeat("a", 64)
	manager, err := NewWorkspaceManager(WorkspaceConfig{Root: root, ArtifactRoot: t.TempDir(), MaxWorkspaceBytes: 1024, MaxArtifactBytes: 1024, MaxArtifactFiles: 5})
	if err != nil {
		t.Fatal(err)
	}
	work, err := manager.CreateWorkspace("task-123")
	if err != nil {
		t.Fatal(err)
	}
	host := "unix:///run/user/1000/docker.sock"
	runner := Runner{DockerBinary: docker, DockerHost: host, AllowedImages: map[string]struct{}{image: {}}, WorkspaceRoot: root, Policy: DefaultPolicy()}
	if err := os.Setenv("DOCKER_HOST", "unix:///global/should-not-change.sock"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Unsetenv("DOCKER_HOST") })
	if _, err := runner.RunIsolated(context.Background(), image, work, manager, "/bin/true"); err != nil {
		t.Fatal(err)
	}
	seenValue, err := os.ReadFile(seen)
	if err != nil || string(seenValue) != host {
		t.Fatalf("Docker host observed by subprocess = %q, err=%v", seenValue, err)
	}
	if got := os.Getenv("DOCKER_HOST"); got != "unix:///global/should-not-change.sock" {
		t.Fatalf("global DOCKER_HOST mutated: %q", got)
	}
}

func TestRunnerValidateReadyUsesConfiguredDockerHost(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "docker-host")
	docker := filepath.Join(t.TempDir(), "docker")
	script := `#!/bin/sh
printf '%s' "$DOCKER_HOST" > ` + seen + `
if [ "$1" = info ]; then printf '["name=rootless","name=seccomp,profile=builtin"]|2|systemd'; fi
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := Runner{DockerBinary: docker, DockerHost: "unix:///run/user/1000/docker.sock"}
	if err := runner.ValidateReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	value, err := os.ReadFile(seen)
	if err != nil || string(value) != runner.DockerHost {
		t.Fatalf("rootless daemon probe DOCKER_HOST=%q err=%v", value, err)
	}
}

func TestRunnerRejectsLegacyUnboundedBindMountExecution(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "task")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "docker-called")
	docker := filepath.Join(t.TempDir(), "docker")
	script := `#!/bin/sh
if [ "$1" = info ]; then printf '["name=rootless","name=seccomp,profile=builtin"]|2|systemd'; else printf called > ` + marker + `; fi
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	image := "registry.example/worker@sha256:" + strings.Repeat("a", 64)
	runner := Runner{DockerBinary: docker, AllowedImages: map[string]struct{}{image: {}}, WorkspaceRoot: root, Policy: DefaultPolicy()}
	if _, err := runner.Run(context.Background(), image, workspace, "/bin/true"); err == nil || !strings.Contains(err.Error(), "unbounded host bind-mount execution is disabled") {
		t.Fatalf("legacy Runner.Run() error = %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy Runner.Run() invoked Docker before refusing: %v", err)
	}
}

func TestRunnerReturnsNonzeroCommandExitAndStillExportsArtifacts(t *testing.T) {
	root := t.TempDir()
	manager, err := NewWorkspaceManager(WorkspaceConfig{Root: root, ArtifactRoot: t.TempDir(), MaxWorkspaceBytes: 1024, MaxArtifactBytes: 1024, MaxArtifactFiles: 5})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := manager.CreateWorkspace("task-exit")
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "artifacts.tar")
	if err := os.WriteFile(archive, tarFixture(t, struct {
		name, data string
		typeflag   byte
	}{name: "partial.txt", data: "partial result"}), 0o600); err != nil {
		t.Fatal(err)
	}
	docker := filepath.Join(t.TempDir(), "docker")
	script := `#!/bin/sh
case "$1" in
  info) printf '["name=rootless","name=seccomp,profile=builtin"]|2|systemd' ;;
  create) printf 'test-container-id' ;;
  start) exit 0 ;;
  exec)
    if [ "$2" = "-i" ]; then cat >/dev/null;
    elif [ "$2" = "--workdir" ]; then printf 'expected failure'; printf 'compiler error' >&2; exit 7;
    else cat ` + archive + `; fi ;;
  rm) exit 0 ;;
esac
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	image := "registry.example/worker@sha256:" + strings.Repeat("a", 64)
	runner := Runner{DockerBinary: docker, AllowedImages: map[string]struct{}{image: {}}, WorkspaceRoot: root, Policy: DefaultPolicy()}
	result, err := runner.RunIsolated(context.Background(), image, workspace, manager, "/bin/compiler")
	if err != nil {
		t.Fatal(err)
	}
	if result.Code != 7 || result.Stdout != "expected failure" || result.Stderr != "compiler error" {
		t.Fatalf("non-zero command result = %+v", result)
	}
	if len(result.Artifacts) != 1 || result.Artifacts[0].Name != "partial.txt" {
		t.Fatalf("partial artifacts were not exported: %+v", result.Artifacts)
	}
}
