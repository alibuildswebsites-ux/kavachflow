package agenttools

import (
	"context"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

func TestExecutionLeaseAndTaskAreBoundToInvocationContext(t *testing.T) {
	ctx := WithExecutionLease(context.Background(), "lease-1")
	ctx = WithExecutionTask(ctx, "task-1")
	if got := executionLease(ctx); got != "lease-1" {
		t.Fatalf("execution lease = %q", got)
	}
	if got := executionTask(ctx); got != "task-1" {
		t.Fatalf("execution task = %q", got)
	}
	if got := executionTask(context.Background()); got != "" {
		t.Fatalf("execution task leaked into unrelated invocation: %q", got)
	}
}

func TestExecutionManifestNarrowsToolsAndMemoryScopesPerInvocation(t *testing.T) {
	tools := []string{"search_web"}
	scopes := []string{"task-private"}
	ctx := WithExecutionManifest(context.Background(), platform.AgentManifest{
		AllowedTools: tools, MemoryScopes: scopes, ExpiresAt: time.Now().UTC().Add(time.Minute),
	})
	tools[0] = "sandbox_exec"
	scopes[0] = "owner-global"
	if err := executionAllowsTool(ctx, "search_web"); err != nil {
		t.Fatalf("allowed search tool denied: %v", err)
	}
	if err := executionAllowsTool(ctx, "sandbox_exec"); err == nil {
		t.Fatal("tool outside the signed manifest was allowed")
	}
	if err := executionAllowsMemoryScope(ctx, "task-private"); err != nil {
		t.Fatalf("allowed task-private scope denied: %v", err)
	}
	if err := executionAllowsMemoryScope(ctx, "owner-global"); err == nil {
		t.Fatal("memory scope outside the signed manifest was allowed")
	}
}

func TestExecutionManifestExpiryDeniesToolAndMemoryAccess(t *testing.T) {
	ctx := WithExecutionManifest(context.Background(), platform.AgentManifest{
		AllowedTools: []string{"search_web"}, MemoryScopes: []string{"task-private"}, ExpiresAt: time.Now().UTC().Add(-time.Second),
	})
	if err := executionAllowsTool(ctx, "search_web"); err == nil {
		t.Fatal("expired manifest still allowed tool execution")
	}
	if err := executionAllowsMemoryScope(ctx, "task-private"); err == nil {
		t.Fatal("expired manifest still allowed memory scope")
	}
}

func TestOwnerWorkerCapabilitiesRestrictDirectTaskToolsAndMemoryScopes(t *testing.T) {
	allowedTools := []string{"search_web"}
	allowedScopes := []string{"task-private"}
	ctx := WithExecutionCapabilities(context.Background(), allowedTools, allowedScopes)
	allowedTools[0] = "sandbox_exec"
	allowedScopes[0] = "owner-global"
	if err := executionAllowsTool(ctx, "search_web"); err != nil {
		t.Fatalf("owner-allowed tool denied: %v", err)
	}
	if err := executionAllowsTool(ctx, "sandbox_exec"); err == nil {
		t.Fatal("tool outside the owner-configured worker allowlist was allowed")
	}
	if err := executionAllowsMemoryScope(ctx, "task-private"); err != nil {
		t.Fatalf("owner-allowed memory scope denied: %v", err)
	}
	if err := executionAllowsMemoryScope(ctx, "owner-global"); err == nil {
		t.Fatal("memory scope outside the owner-configured worker allowlist was allowed")
	}
}
