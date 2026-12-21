package agenttools

import (
	"context"
	"errors"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

type leaseContextKey struct{}
type taskContextKey struct{}
type manifestContextKey struct{}
type capabilitiesContextKey struct{}

type executionCapabilities struct {
	allowedTools        map[string]struct{}
	allowedMemoryScopes map[string]struct{}
}

// WithExecutionLease binds a lease to one ADK invocation. Tool instances stay
// immutable and parallel invocations cannot overwrite each other's authority.
func WithExecutionLease(ctx context.Context, leaseID string) context.Context {
	return context.WithValue(ctx, leaseContextKey{}, leaseID)
}

func executionLease(ctx context.Context) string {
	leaseID, _ := ctx.Value(leaseContextKey{}).(string)
	return leaseID
}

// WithExecutionTask binds the task identifier to one ADK invocation. The
// sandbox and delegation tools check it against the execution lease.
func WithExecutionTask(ctx context.Context, taskID string) context.Context {
	return context.WithValue(ctx, taskContextKey{}, taskID)
}

func executionTask(ctx context.Context) string {
	taskID, _ := ctx.Value(taskContextKey{}).(string)
	return taskID
}

// WithExecutionManifest binds a previously verified child capability envelope
// to exactly one invocation. The envelope narrows existing owner permissions;
// it never creates a permission grant.
func WithExecutionManifest(ctx context.Context, manifest platform.AgentManifest) context.Context {
	manifest.AllowedTools = append([]string(nil), manifest.AllowedTools...)
	manifest.MemoryScopes = append([]string(nil), manifest.MemoryScopes...)
	return context.WithValue(ctx, manifestContextKey{}, manifest)
}

func executionManifest(ctx context.Context) (platform.AgentManifest, bool) {
	manifest, ok := ctx.Value(manifestContextKey{}).(platform.AgentManifest)
	return manifest, ok
}

// WithExecutionCapabilities binds the owner's current worker profile to one
// task invocation. Delegated manifests may narrow these capabilities further;
// this context never creates an owner permission.
func WithExecutionCapabilities(ctx context.Context, allowedTools, memoryScopes []string) context.Context {
	capabilities := executionCapabilities{
		allowedTools:        make(map[string]struct{}, len(allowedTools)),
		allowedMemoryScopes: make(map[string]struct{}, len(memoryScopes)),
	}
	for _, name := range allowedTools {
		if name != "" {
			capabilities.allowedTools[name] = struct{}{}
		}
	}
	for _, scope := range memoryScopes {
		if scope != "" {
			capabilities.allowedMemoryScopes[scope] = struct{}{}
		}
	}
	return context.WithValue(ctx, capabilitiesContextKey{}, capabilities)
}

func executionCapabilitiesFromContext(ctx context.Context) (executionCapabilities, bool) {
	capabilities, ok := ctx.Value(capabilitiesContextKey{}).(executionCapabilities)
	return capabilities, ok
}

// executionAllowsTool applies the signed child manifest before the central
// ExecutionGateway applies the owner's live permission, lease and kill switch.
func executionAllowsTool(ctx context.Context, toolName string) error {
	if manifest, scoped := executionManifest(ctx); scoped {
		if !manifest.ExpiresAt.After(time.Now().UTC()) {
			return errors.New("delegated agent manifest has expired")
		}
		if !containsCapability(manifest.AllowedTools, toolName) {
			return errors.New("tool is outside the delegated agent manifest")
		}
	}
	if capabilities, scoped := executionCapabilitiesFromContext(ctx); scoped {
		if _, allowed := capabilities.allowedTools[toolName]; !allowed {
			return errors.New("tool is outside the owner-configured worker allowlist")
		}
	}
	return nil
}

func executionAllowsMemoryScope(ctx context.Context, scope string) error {
	if manifest, scoped := executionManifest(ctx); scoped {
		if !manifest.ExpiresAt.After(time.Now().UTC()) {
			return errors.New("delegated agent manifest has expired")
		}
		if !containsCapability(manifest.MemoryScopes, scope) {
			return errors.New("memory scope is outside the delegated agent manifest")
		}
	}
	if capabilities, scoped := executionCapabilitiesFromContext(ctx); scoped {
		if _, allowed := capabilities.allowedMemoryScopes[scope]; !allowed {
			return errors.New("memory scope is outside the owner-configured worker allowlist")
		}
	}
	return nil
}

// ExecutionAllowsTool and ExecutionAllowsMemoryScope expose read-only checks
// for integrations that need to inspect the immutable task capability context.
func ExecutionAllowsTool(ctx context.Context, toolName string) error {
	return executionAllowsTool(ctx, toolName)
}

func ExecutionAllowsMemoryScope(ctx context.Context, scope string) error {
	return executionAllowsMemoryScope(ctx, scope)
}
