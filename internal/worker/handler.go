package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kavachflow/kavachflow/internal/agenttools"
	"github.com/kavachflow/kavachflow/internal/controlplane"
	"github.com/kavachflow/kavachflow/internal/platform"
	"github.com/kavachflow/kavachflow/internal/queue"
	"github.com/kavachflow/kavachflow/internal/webintel"
	"google.golang.org/genai"
)

var (
	ErrUnsupportedEvent    = errors.New("unsupported worker event")
	ErrTaskInProgress      = errors.New("task is already running")
	ErrDependenciesPending = errors.New("task dependencies are not completed")
)

type Handler struct {
	Store       platform.Repository
	Memory      *controlplane.MemoryService
	Gateway     *controlplane.ExecutionGateway
	Runtime     AgentRunner
	MaxLLMCalls int
	Close       func()
}

type AgentRunner interface {
	Run(context.Context, string, string, string, int) (string, error)
}

// Handle runs one task event. It persists the model result as task-private
// memory and leaves the task awaiting independent verification; it never
// treats a model response as proof that a side effect occurred.
func (h *Handler) Handle(ctx context.Context, event queue.Event) (resultErr error) {
	if event.Type != "task.created" {
		return fmt.Errorf("%w: %s", ErrUnsupportedEvent, event.Type)
	}
	if h.Store == nil || h.Memory == nil || h.Gateway == nil || h.Runtime == nil {
		return errors.New("worker handler is not fully configured")
	}
	task, ok := h.Store.GetTask(event.TaskID)
	if !ok {
		return platform.ErrNotFound
	}
	if task.Status == "awaiting_verification" || task.Status == "completed" || task.Status == "rejected" {
		return nil
	}
	dependenciesReady, err := h.Store.TaskDependenciesSatisfied(ctx, task.ID)
	if err != nil {
		return fmt.Errorf("check task dependencies: %w", err)
	}
	if !dependenciesReady {
		return ErrDependenciesPending
	}
	if !h.Store.ClaimTask(task.ID, time.Now().UTC().Add(-25*time.Minute)) {
		dependenciesReady, err = h.Store.TaskDependenciesSatisfied(ctx, task.ID)
		if err != nil {
			return fmt.Errorf("recheck task dependencies: %w", err)
		}
		if !dependenciesReady {
			return ErrDependenciesPending
		}
		return ErrTaskInProgress
	}
	defer func() {
		if resultErr != nil && !h.Store.RequeueRunningTask(task.ID) {
			resultErr = errors.Join(resultErr, errors.New("could not return failed task to the queue"))
		}
	}()
	agentID := task.AgentID
	if agentID == "" {
		agentID = "parent-orchestrator"
	}
	lease, err := h.Gateway.BeginContext(ctx, agentID, task.ID, 20*time.Minute)
	if err != nil {
		return fmt.Errorf("begin task lease: %w", err)
	}
	runCtx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	runCtx = agenttools.WithExecutionLease(runCtx, lease.ID)
	runCtx = agenttools.WithExecutionTask(runCtx, task.ID)
	output, err := h.Runtime.Run(runCtx, agentID, task.ID, task.Objective, h.MaxLLMCalls)
	if err != nil {
		auditErr := h.Store.AppendAuditContext(ctx, platform.AuditEvent{Actor: agentID, TaskID: task.ID, AgentID: agentID, Action: "task.agent_failed", Decision: "deny", Result: err.Error()})
		if auditErr != nil {
			return errors.Join(fmt.Errorf("run ADK agent: %w", err), fmt.Errorf("persist task failure audit: %w", auditErr))
		}
		return fmt.Errorf("run ADK agent: %w", err)
	}
	if _, err := h.Gateway.Check(lease.ID); err != nil {
		return fmt.Errorf("task lease expired before result persistence: %w", err)
	}
	digest := sha256.Sum256([]byte(output))
	_, err = h.Memory.PutTaskOutputAudited(ctx, platform.MemoryRecord{
		Scope:      "task-private",
		Category:   "agent-output",
		Content:    output,
		Creator:    agentID,
		SourceTask: task.ID,
		Confidence: 0.5,
		Provenance: "adk-run:" + lease.ID,
	}, platform.AuditEvent{Actor: agentID, TaskID: task.ID, AgentID: agentID, Action: "task.agent_output", Decision: "allow", Result: "sha256:" + hex.EncodeToString(digest[:])})
	if err != nil {
		return fmt.Errorf("persist task result: %w", err)
	}
	return nil
}

func (h *Handler) Validate() error {
	if h.Store == nil || h.Memory == nil || h.Gateway == nil || h.Runtime == nil {
		return errors.New("worker handler is not fully configured")
	}
	if h.MaxLLMCalls <= 0 {
		h.MaxLLMCalls = 8
	}
	return nil
}

func sanitizeUserID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "parent-orchestrator"
	}
	return value
}

// RetryAfter returns Gemini's structured google.rpc.RetryInfo delay, if the
// model error carries one. Queue recovery combines this minimum delay with its
// persisted exponential backoff.
func RetryAfter(err error) time.Duration {
	if delay := webintel.RetryDelay(err); delay > 0 {
		return delay
	}
	var value genai.APIError
	if errors.As(err, &value) {
		if delay := geminiRetryInfo(value.Details); delay > 0 {
			return delay
		}
	}
	var pointer *genai.APIError
	if errors.As(err, &pointer) && pointer != nil {
		return geminiRetryInfo(pointer.Details)
	}
	return 0
}

func geminiRetryInfo(details []map[string]any) time.Duration {
	for _, detail := range details {
		typeName, _ := detail["@type"].(string)
		if typeName != "type.googleapis.com/google.rpc.RetryInfo" {
			continue
		}
		raw, _ := detail["retryDelay"].(string)
		if raw == "" {
			raw, _ = detail["retry_delay"].(string)
		}
		if delay, err := time.ParseDuration(raw); err == nil && delay > 0 {
			return delay
		}
		if seconds, err := strconv.ParseFloat(strings.TrimSuffix(raw, "s"), 64); err == nil && seconds > 0 {
			return time.Duration(seconds * float64(time.Second))
		}
	}
	return 0
}
