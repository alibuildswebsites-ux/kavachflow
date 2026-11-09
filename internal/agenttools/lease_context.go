package agenttools

import "context"

type leaseContextKey struct{}
type taskContextKey struct{}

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
// sandbox tool checks it against the execution lease before using a workspace.
func WithExecutionTask(ctx context.Context, taskID string) context.Context {
	return context.WithValue(ctx, taskContextKey{}, taskID)
}

func executionTask(ctx context.Context) string {
	taskID, _ := ctx.Value(taskContextKey{}).(string)
	return taskID
}
