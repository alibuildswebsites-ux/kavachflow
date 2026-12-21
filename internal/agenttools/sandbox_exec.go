package agenttools

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"

	"github.com/alibuildswebsites-ux/kavachflow/internal/controlplane"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/alibuildswebsites-ux/kavachflow/internal/sandbox"
)

var sandboxImageDigest = regexp.MustCompile(`@sha256:[a-fA-F0-9]{64}$`)

type SandboxRunner interface {
	RunIsolated(context.Context, string, sandbox.Workspace, *sandbox.WorkspaceManager, string, ...string) (sandbox.Result, error)
}

type SandboxFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type SandboxExecArgs struct {
	Command string        `json:"command"`
	Args    []string      `json:"args,omitempty"`
	Files   []SandboxFile `json:"files,omitempty"`
}

type SandboxExecResult struct {
	ExitCode  int                   `json:"exit_code"`
	Stdout    string                `json:"stdout"`
	Stderr    string                `json:"stderr"`
	Artifacts []sandbox.ArtifactRef `json:"artifacts,omitempty"`
}

type BoundSandboxExec struct {
	runner  SandboxRunner
	manager *sandbox.WorkspaceManager
	gateway *controlplane.ExecutionGateway
	image   string
	tool    tool.Tool
}

func NewBoundSandboxExec(runner SandboxRunner, manager *sandbox.WorkspaceManager, gateway *controlplane.ExecutionGateway, image string) (*BoundSandboxExec, error) {
	if runner == nil || manager == nil || gateway == nil {
		return nil, errors.New("sandbox runner, workspace manager and execution gateway are required")
	}
	if strings.TrimSpace(image) == "" || !sandboxImageDigest.MatchString(image) {
		return nil, errors.New("sandbox image must be pinned by sha256 digest")
	}
	bound := &BoundSandboxExec{runner: runner, manager: manager, gateway: gateway, image: image}
	wrapped, err := functiontool.New(functiontool.Config{
		Name: "sandbox_exec",
		Description: "Execute a command in an owner-authorized, network-disabled, resource-limited sandbox. " +
			"Provide any input files explicitly. Only bounded immutable artifact references leave the sandbox.",
	}, bound.run)
	if err != nil {
		return nil, err
	}
	bound.tool = wrapped
	return bound, nil
}

func (b *BoundSandboxExec) Tool() tool.Tool { return b.tool }

func (b *BoundSandboxExec) run(ctx agent.Context, args SandboxExecArgs) (SandboxExecResult, error) {
	if err := executionAllowsTool(ctx, "sandbox_exec"); err != nil {
		return SandboxExecResult{}, controlplane.ErrDenied
	}
	return b.execute(ctx, executionLease(ctx), executionTask(ctx), args)
}

// execute is the policy-controlled boundary kept separate from the ADK adapter
// so denial, task binding and lifecycle behavior can be tested directly.
func (b *BoundSandboxExec) execute(ctx context.Context, leaseID, taskID string, args SandboxExecArgs) (result SandboxExecResult, returnErr error) {
	command := strings.TrimSpace(args.Command)
	if command == "" || len(command) > 256 {
		return SandboxExecResult{}, errors.New("sandbox command is required and must be at most 256 bytes")
	}
	if len(args.Args) > 32 || len(args.Files) > 50 {
		return SandboxExecResult{}, errors.New("sandbox input exceeds argument or file count limits")
	}
	argumentBytes := len(command)
	for _, value := range args.Args {
		if strings.IndexByte(value, 0) >= 0 || len(value) > 4096 {
			return SandboxExecResult{}, errors.New("sandbox argument is invalid or too large")
		}
		argumentBytes += len(value)
	}
	if argumentBytes > 16*1024 {
		return SandboxExecResult{}, errors.New("sandbox arguments exceed the total size limit")
	}
	if leaseID == "" || taskID == "" {
		return SandboxExecResult{}, controlplane.ErrDenied
	}
	lease, err := b.gateway.Check(leaseID)
	if err != nil || lease.TaskID != taskID {
		return SandboxExecResult{}, controlplane.ErrDenied
	}
	resource := "task:" + taskID
	if err := b.gateway.AuthorizeToolContext(ctx, leaseID, "sandbox_exec", "execute", resource, args, "", "", 0); err != nil {
		return SandboxExecResult{}, err
	}
	workspace, err := b.manager.CreateWorkspace(taskID)
	if err != nil {
		return SandboxExecResult{}, fmt.Errorf("create sandbox workspace: %w", err)
	}
	defer func() {
		if cleanupErr := b.manager.RemoveWorkspace(workspace); cleanupErr != nil && returnErr == nil {
			returnErr = fmt.Errorf("sandbox workspace cleanup failed: %w", cleanupErr)
		}
	}()
	for _, file := range args.Files {
		if err := b.manager.WriteWorkspaceFile(ctx, workspace, file.Path, strings.NewReader(file.Content)); err != nil {
			return SandboxExecResult{}, fmt.Errorf("write sandbox input %q: %w", file.Path, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return SandboxExecResult{}, err
	}
	runResult, err := b.runner.RunIsolated(ctx, b.image, workspace, b.manager, command, args.Args...)
	if err != nil {
		return SandboxExecResult{}, err
	}
	if len(runResult.Artifacts) > 0 {
		releaseArtifactLock, err := b.manager.AcquireArtifactStoreLock(ctx)
		if err != nil {
			return SandboxExecResult{}, fmt.Errorf("lock sandbox artifact store for ownership registration: %w", err)
		}
		defer releaseArtifactLock()
		records := make([]platform.SandboxArtifact, 0, len(runResult.Artifacts))
		for _, artifact := range runResult.Artifacts {
			if err := b.manager.VerifyArtifact(ctx, artifact); err != nil {
				return SandboxExecResult{}, fmt.Errorf("verify sandbox artifact before ownership registration: %w", err)
			}
			records = append(records, platform.SandboxArtifact{
				ID: platform.NewTaskID(), TaskID: taskID, AgentID: lease.AgentID,
				ArtifactID: artifact.ID, Name: artifact.Name, SHA256: artifact.SHA256,
				Size: artifact.Size, Status: "active", CreatedAt: time.Now().UTC(),
			})
		}
		if err := b.gateway.RegisterSandboxArtifactsContext(ctx, leaseID, records); err != nil {
			return SandboxExecResult{}, fmt.Errorf("persist sandbox artifact ownership: %w", err)
		}
	}
	return SandboxExecResult{ExitCode: runResult.Code, Stdout: runResult.Stdout, Stderr: runResult.Stderr, Artifacts: runResult.Artifacts}, nil
}
