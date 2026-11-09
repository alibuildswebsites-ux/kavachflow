package agenttools

import (
	"context"
	"testing"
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
