package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Runner is the narrow process boundary for untrusted tool workloads. It
// deliberately invokes Docker with argv (never a shell) and applies the
// validated policy to every container.
type Runner struct {
	DockerBinary  string
	DockerHost    string
	AllowedImages map[string]struct{}
	WorkspaceRoot string
	Timeout       time.Duration
	Policy        Policy
}

type Result struct {
	Stdout    string
	Stderr    string
	Code      int
	Artifacts []ArtifactRef
}

// Run is retained only as a source-compatibility guard for older callers. Its
// former host bind-mount implementation had no enforceable workspace disk
// quota, so executing it would bypass the bounded WorkspaceManager boundary.
// New callers must use RunIsolated.
func (r Runner) Run(_ context.Context, image, workspace, command string, _ ...string) (Result, error) {
	if err := r.Policy.Validate(); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(image) == "" || strings.TrimSpace(command) == "" {
		return Result{}, errors.New("sandbox image and command are required")
	}
	if _, ok := r.AllowedImages[image]; !ok || !pinnedImage.MatchString(image) {
		return Result{}, errors.New("sandbox image must be allowlisted and pinned by sha256 digest")
	}
	root, err := canonicalDirectory(r.WorkspaceRoot)
	if err != nil || root == string(filepath.Separator) {
		return Result{}, errors.New("sandbox workspace root must be an existing non-root directory")
	}
	workspace, err = canonicalDirectory(workspace)
	if err != nil || workspace == root || !withinRoot(root, workspace) {
		return Result{}, errors.New("sandbox workspace must be a child of the configured workspace root")
	}
	if r.Timeout > 30*time.Minute {
		return Result{}, errors.New("sandbox runtime limit cannot exceed 30 minutes")
	}
	return Result{}, errors.New("unbounded host bind-mount execution is disabled; use RunIsolated with a WorkspaceManager")
}

func newContainerName() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("create sandbox container identifier: %w", err)
	}
	return "kavachflow-sandbox-" + hex.EncodeToString(value[:]), nil
}

var pinnedImage = regexp.MustCompile(`@sha256:[a-fA-F0-9]{64}$`)

func canonicalDirectory(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("directory path is required")
	}
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("path must be a directory")
	}
	return resolved, nil
}

func withinRoot(root, candidate string) bool {
	relative, err := filepath.Rel(root, candidate)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func (r Runner) dockerCommand(ctx context.Context, binary string, args ...string) *exec.Cmd {
	process := exec.CommandContext(ctx, binary, args...)
	if r.DockerHost == "" {
		return process
	}
	environment := make([]string, 0, len(os.Environ())+1)
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "DOCKER_HOST=") {
			environment = append(environment, value)
		}
	}
	process.Env = append(environment, "DOCKER_HOST="+r.DockerHost)
	return process
}

// ValidateReady performs the same rootless/cgroup/seccomp preflight used by
// each execution. Call it during worker startup before registering sandbox_exec.
func (r Runner) ValidateReady(ctx context.Context) error {
	binary := r.DockerBinary
	if binary == "" {
		binary = "docker"
	}
	return r.requireRootlessDocker(ctx, binary)
}

func (r Runner) requireRootlessDocker(ctx context.Context, binary string) error {
	process := r.dockerCommand(ctx, binary, "info", "--format", "{{json .SecurityOptions}}|{{.CgroupVersion}}|{{.CgroupDriver}}")
	var stdout, stderr cappedBuffer
	process.Stdout = &stdout
	process.Stderr = &stderr
	if err := process.Run(); err != nil {
		return errors.New("sandbox requires an available rootless Docker daemon")
	}
	parts := strings.SplitN(strings.TrimSpace(stdout.String()), "|", 3)
	if len(parts) != 3 {
		return errors.New("sandbox could not verify Docker security options")
	}
	var options []string
	if err := json.Unmarshal([]byte(parts[0]), &options); err != nil {
		return errors.New("sandbox could not verify Docker security options")
	}
	rootless, seccomp := false, false
	for _, option := range options {
		if option == "name=rootless" || option == "rootless" {
			rootless = true
		}
		if option == "name=seccomp,profile=builtin" || option == "name=seccomp,profile=default" {
			seccomp = true
		}
	}
	if !rootless {
		return errors.New("sandbox refuses to run with a rootful Docker daemon")
	}
	if !seccomp {
		return errors.New("sandbox requires Docker built-in seccomp support")
	}
	if strings.TrimSpace(parts[1]) != "2" || strings.TrimSpace(parts[2]) != "systemd" {
		return errors.New("sandbox requires rootless Docker with cgroup v2 and the systemd cgroup driver to enforce resource limits")
	}
	return nil
}

type cappedBuffer struct{ bytes.Buffer }

func (b *cappedBuffer) Write(p []byte) (int, error) {
	const maxOutput = 1 << 20
	remaining := maxOutput - b.Len()
	if remaining <= 0 {
		return len(p), nil
	}
	if len(p) > remaining {
		_, _ = b.Buffer.Write(p[:remaining])
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

// RunIsolated executes a command in a bounded tmpfs workspace. Host input is
// copied into the container; output is returned as a streamed tar archive and
// promoted into the immutable artifact store. No host workspace bind mount is
// exposed to the container.
func (r Runner) RunIsolated(ctx context.Context, image string, workspace Workspace, manager *WorkspaceManager, command string, args ...string) (result Result, returnErr error) {
	if manager == nil {
		return Result{}, errors.New("sandbox workspace manager is required")
	}
	if err := r.Policy.Validate(); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(image) == "" || strings.TrimSpace(command) == "" {
		return Result{}, errors.New("sandbox image and command are required")
	}
	if _, ok := r.AllowedImages[image]; !ok || !pinnedImage.MatchString(image) {
		return Result{}, errors.New("sandbox image must be allowlisted and pinned by sha256 digest")
	}
	root, err := canonicalDirectory(r.WorkspaceRoot)
	if err != nil || root != manager.Root() {
		return Result{}, errors.New("sandbox workspace root must match the workspace manager root")
	}
	workspacePath, err := manager.validateWorkspace(workspace)
	if err != nil {
		return Result{}, err
	}
	if !withinRoot(root, workspacePath) {
		return Result{}, errors.New("sandbox workspace must be below the configured root")
	}
	workspaceLimit := manager.maxWorkspaceBytes
	memoryLimit := r.Policy.MemoryLimitMB * 1024 * 1024
	if workspaceLimit > memoryLimit {
		return Result{}, errors.New("sandbox tmpfs workspace limit cannot exceed the container memory limit")
	}
	binary := r.DockerBinary
	if binary == "" {
		binary = "docker"
	}
	maxRuntime := r.Timeout
	if maxRuntime <= 0 {
		maxRuntime = 5 * time.Minute
	}
	if maxRuntime > 30*time.Minute {
		return Result{}, errors.New("sandbox runtime limit cannot exceed 30 minutes")
	}
	runCtx, cancel := context.WithTimeout(ctx, maxRuntime)
	defer cancel()
	if err := r.requireRootlessDocker(runCtx, binary); err != nil {
		return Result{}, err
	}
	containerName, err := newContainerName()
	if err != nil {
		return Result{}, err
	}
	created := false
	defer func() {
		if !created {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cleanupCancel()
		cleanupErr := r.dockerCommand(cleanupCtx, binary, "rm", "-f", containerName).Run()
		if cleanupErr != nil && returnErr == nil {
			returnErr = errors.New("sandbox container cleanup failed")
		}
	}()

	argv := []string{
		"create", "--pull=never", "--name", containerName,
		"--label", "kavachflow.managed=true", "--log-driver=json-file",
		"--log-opt", "max-size=1m", "--log-opt", "max-file=1",
		"--user", "65532:65532", "--workdir", "/workspace", "--entrypoint", "/bin/sh",
		"--tmpfs", fmt.Sprintf("/workspace:rw,noexec,nosuid,nodev,size=%d,mode=1777", workspaceLimit),
	}
	argv = append(argv, r.Policy.DockerArgs()...)
	// Start a harmless PID 1 first so the tmpfs mount is active before input
	// files are copied. The requested command is executed separately below.
	argv = append(argv, image, "-c", "while :; do sleep 3600; done")
	create := r.dockerCommand(runCtx, binary, argv...)
	var createStdout, createStderr cappedBuffer
	create.Stdout, create.Stderr = &createStdout, &createStderr
	if err := create.Run(); err != nil {
		if runCtx.Err() != nil {
			return Result{}, fmt.Errorf("create sandbox container: %w", runCtx.Err())
		}
		return Result{}, errors.New("create sandbox container failed")
	}
	created = true

	start := r.dockerCommand(runCtx, binary, "start", containerName)
	var startStdout, startStderr cappedBuffer
	start.Stdout, start.Stderr = &startStdout, &startStderr
	if err := start.Run(); err != nil {
		if runCtx.Err() != nil {
			return Result{}, fmt.Errorf("start sandbox container: %w", runCtx.Err())
		}
		return Result{}, errors.New("start sandbox container failed")
	}

	inputReader, inputWriter := io.Pipe()
	copyIn := r.dockerCommand(runCtx, binary, "exec", "-i", containerName, "/bin/sh", "-c", "tar -xf - -C /workspace")
	copyIn.Stdin = inputReader
	var copyStdout, copyStderr cappedBuffer
	copyIn.Stdout, copyIn.Stderr = &copyStdout, &copyStderr
	if err := copyIn.Start(); err != nil {
		_ = inputReader.Close()
		_ = inputWriter.Close()
		if runCtx.Err() != nil {
			return Result{}, fmt.Errorf("start sandbox input import: %w", runCtx.Err())
		}
		return Result{}, errors.New("start sandbox input import failed")
	}
	inputWrite := make(chan error, 1)
	go func() {
		writeErr := manager.WriteWorkspaceTar(runCtx, workspace, inputWriter)
		_ = inputWriter.CloseWithError(writeErr)
		inputWrite <- writeErr
	}()
	copyErr := copyIn.Wait()
	inputErr := <-inputWrite
	_ = inputReader.Close()
	if inputErr != nil {
		if runCtx.Err() != nil {
			return Result{}, fmt.Errorf("stream sandbox inputs: %w", runCtx.Err())
		}
		return Result{}, fmt.Errorf("stream sandbox inputs: %w", inputErr)
	}
	if copyErr != nil {
		if runCtx.Err() != nil {
			return Result{}, fmt.Errorf("import sandbox inputs: %w", runCtx.Err())
		}
		return Result{}, fmt.Errorf("import sandbox inputs failed: %w: %s", copyErr, strings.TrimSpace(copyStderr.String()))
	}

	executeArgs := []string{"exec", "--workdir", "/workspace", containerName, command}
	executeArgs = append(executeArgs, args...)
	process := r.dockerCommand(runCtx, binary, executeArgs...)
	var stdout, stderr cappedBuffer
	process.Stdout, process.Stderr = &stdout, &stderr
	processErr := process.Run()
	result = Result{Stdout: stdout.String(), Stderr: stderr.String()}
	if process.ProcessState != nil {
		result.Code = process.ProcessState.ExitCode()
	}
	if processErr != nil {
		if runCtx.Err() != nil {
			return result, fmt.Errorf("sandbox process: %w", runCtx.Err())
		}
		var exitErr *exec.ExitError
		if !errors.As(processErr, &exitErr) {
			return result, fmt.Errorf("sandbox process invocation failed: %w", processErr)
		}
		// A non-zero program exit is a completed execution, not an infrastructure
		// failure. Preserve its code/stdout/stderr and still export any outputs.
	}

	// A tar process inside the container emits a stream. Consume it
	// directly so an untrusted workload cannot fill the host filesystem before
	// artifact byte/file limits are applied.
	reader, writer := io.Pipe()
	copyOut := r.dockerCommand(runCtx, binary, "exec", containerName, "/bin/sh", "-c", "tar -cf - -C /workspace .")
	copyOut.Stdout = writer
	var exportStderr cappedBuffer
	copyOut.Stderr = &exportStderr
	if err := copyOut.Start(); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		if runCtx.Err() != nil {
			return result, fmt.Errorf("start sandbox artifact export: %w", runCtx.Err())
		}
		return result, errors.New("start sandbox artifact export failed")
	}
	wait := make(chan error, 1)
	go func() {
		waitErr := copyOut.Wait()
		_ = writer.CloseWithError(waitErr)
		wait <- waitErr
	}()
	artifacts, exportErr := manager.ExportTar(runCtx, workspace.TaskID, reader)
	_ = reader.CloseWithError(exportErr)
	if exportErr != nil {
		_ = copyOut.Process.Kill()
	}
	exportCopyErr := <-wait
	if exportErr != nil {
		if runCtx.Err() != nil {
			return result, fmt.Errorf("export sandbox artifacts: %w", runCtx.Err())
		}
		return result, fmt.Errorf("export sandbox artifacts: %w", exportErr)
	}
	if exportCopyErr != nil {
		if runCtx.Err() != nil {
			return result, fmt.Errorf("export sandbox artifacts: %w", runCtx.Err())
		}
		return result, errors.New("sandbox artifact export command failed")
	}
	result.Artifacts = artifacts
	return result, nil
}
