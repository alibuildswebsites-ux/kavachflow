package controlplane

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/kavachflow/kavachflow/internal/platform"
)

var ErrLease = errors.New("execution lease is invalid or revoked")

type Lease struct {
	ID        string
	AgentID   string
	TaskID    string
	ExpiresAt time.Time
}

// ExecutionGateway is the mandatory side-effect boundary for workers and
// tools. It centralizes kill-switch, lease, policy, approval, quota and audit
// checks so individual tools cannot accidentally bypass platform controls.
type ExecutionGateway struct {
	store       platform.Repository
	policy      *PolicyEngine
	approvals   *ApprovalBroker
	quota       *QuotaManager
	mu          sync.Mutex
	leases      map[string]Lease
	stopped     map[string]bool
	revocations interface {
		AgentRevoked(string) (bool, error)
		SetAgentRevoked(string, bool) error
	}
}

func NewExecutionGateway(store platform.Repository, policy *PolicyEngine, approvals *ApprovalBroker, quota *QuotaManager) *ExecutionGateway {
	return &ExecutionGateway{store: store, policy: policy, approvals: approvals, quota: quota, leases: make(map[string]Lease), stopped: make(map[string]bool)}
}

func NewExecutionGatewayWithRevocations(store platform.Repository, policy *PolicyEngine, approvals *ApprovalBroker, quota *QuotaManager, state interface {
	AgentRevoked(string) (bool, error)
	SetAgentRevoked(string, bool) error
}) *ExecutionGateway {
	gateway := NewExecutionGateway(store, policy, approvals, quota)
	gateway.revocations = state
	return gateway
}

func (g *ExecutionGateway) Begin(agentID, taskID string, ttl time.Duration) (Lease, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return g.BeginContext(ctx, agentID, taskID, ttl)
}

func (g *ExecutionGateway) BeginContext(ctx context.Context, agentID, taskID string, ttl time.Duration) (Lease, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	task, taskExists := g.store.GetTask(taskID)
	assignedAgent := task.AgentID
	if assignedAgent == "" {
		assignedAgent = "parent-orchestrator"
	}
	revoked := g.stopped[agentID]
	if g.revocations != nil {
		value, err := g.revocations.AgentRevoked(agentID)
		if err != nil || value {
			return Lease{}, ErrLease
		}
		revoked = revoked || value
	}
	if g.policy.GlobalKill() || !g.store.HasAgent(agentID) || !taskExists || assignedAgent != agentID || revoked {
		return Lease{}, ErrLease
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	lease := Lease{ID: newID(), AgentID: agentID, TaskID: taskID, ExpiresAt: time.Now().UTC().Add(ttl)}
	if err := g.store.AppendAuditContext(ctx, platform.AuditEvent{Actor: agentID, TaskID: taskID, AgentID: agentID, Action: "execution.lease.created", Decision: "allow", Result: lease.ID}); err != nil {
		return Lease{}, errors.New("execution lease audit is unavailable")
	}
	g.leases[lease.ID] = lease
	return lease, nil
}

func (g *ExecutionGateway) RevokeAgent(agentID string) { _ = g.SetAgentRevoked(agentID, true) }

func (g *ExecutionGateway) SetAgentRevoked(agentID string, revoked bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return g.SetAgentRevokedContext(ctx, agentID, revoked)
}

func (g *ExecutionGateway) SetAgentRevokedContext(ctx context.Context, agentID string, revoked bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	action, result := agentRevocationAction(revoked), agentRevocationResult(revoked)
	event := platform.AuditEvent{ID: newID(), Actor: "owner", AgentID: agentID, Action: action, Decision: "allow", Result: result, CreatedAt: time.Now().UTC()}
	if g.revocations != nil {
		if audited, ok := g.revocations.(interface {
			SetAgentRevokedWithAudit(context.Context, string, bool, platform.AuditEvent) error
		}); ok {
			if err := audited.SetAgentRevokedWithAudit(ctx, agentID, revoked, event); err != nil {
				return err
			}
		} else {
			return errors.New("shared revocation backend does not support atomic audited updates")
		}
	} else if err := g.store.AppendAuditContext(ctx, event); err != nil {
		return errors.New("agent revocation audit is unavailable")
	}
	if revoked {
		g.stopped[agentID] = true
		for id, lease := range g.leases {
			if lease.AgentID == agentID {
				delete(g.leases, id)
			}
		}
	} else {
		delete(g.stopped, agentID)
	}
	return nil
}

func (g *ExecutionGateway) Check(leaseID string) (Lease, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	lease, ok := g.leases[leaseID]
	revoked := g.stopped[lease.AgentID]
	if g.revocations != nil {
		value, err := g.revocations.AgentRevoked(lease.AgentID)
		if err != nil || value {
			revoked = true
		}
	}
	if !ok || g.policy.GlobalKill() || revoked || time.Now().UTC().After(lease.ExpiresAt) {
		if ok {
			delete(g.leases, leaseID)
		}
		return Lease{}, ErrLease
	}
	return lease, nil
}

func (g *ExecutionGateway) AuthorizeTool(leaseID, tool, operation, resource string, arguments any, approvalID, quotaProject string, estimatedTokens int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return g.AuthorizeToolContext(ctx, leaseID, tool, operation, resource, arguments, approvalID, quotaProject, estimatedTokens)
}

func (g *ExecutionGateway) AuthorizeToolContext(ctx context.Context, leaseID, tool, operation, resource string, arguments any, approvalID, quotaProject string, estimatedTokens int) error {
	lease, err := g.Check(leaseID)
	if err != nil {
		return err
	}
	decision := g.policy.Evaluate(lease.AgentID, tool, resource, operation, false)
	if decision.Effect == "deny" {
		g.auditDenied(ctx, lease, tool, resource, decision.Reason)
		return ErrDenied
	}
	if quotaProject != "" && !g.quota.Allow(quotaProject, estimatedTokens) {
		g.auditDenied(ctx, lease, tool, resource, "quota exhausted")
		return errors.New("quota exhausted")
	}
	if decision.Effect == "approval_required" {
		if approvalID == "" {
			g.auditDenied(ctx, lease, tool, resource, "approval required")
			return ErrApproval
		}
		if err := g.approvals.ConsumeExecutionForLease(approvalID, lease.AgentID, lease.TaskID, tool, operation, arguments, []string{resource}); err != nil {
			return err
		}
	}
	if err := g.store.AppendAuditContext(ctx, platform.AuditEvent{Actor: lease.AgentID, TaskID: lease.TaskID, AgentID: lease.AgentID, Action: "tool.authorized", Decision: decision.Effect, Resource: resource, Result: "authorized"}); err != nil {
		return errors.New("tool authorization audit is unavailable")
	}
	return nil
}

func (g *ExecutionGateway) auditDenied(ctx context.Context, lease Lease, tool, resource, reason string) {
	_ = g.store.AppendAuditContext(ctx, platform.AuditEvent{Actor: lease.AgentID, TaskID: lease.TaskID, AgentID: lease.AgentID, Action: "tool.denied", Decision: "deny", Resource: resource, Result: tool + ": " + reason})
}
