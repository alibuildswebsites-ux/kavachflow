package controlplane

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

// RepositoryPolicyState keeps emergency execution controls in the same
// durable repository as their audit events. Redis remains useful for queues
// and quota coordination, but its restart or failover cannot clear a kill.
type RepositoryPolicyState struct {
	store platform.Repository
}

func NewRepositoryPolicyState(store platform.Repository) (*RepositoryPolicyState, error) {
	if store == nil {
		return nil, errors.New("policy state repository is required")
	}
	return &RepositoryPolicyState{store: store}, nil
}

func (s *RepositoryPolicyState) GlobalKill() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	enabled, _, err := s.store.GlobalPolicyState(ctx)
	if err != nil {
		return true, err
	}
	return enabled, nil
}

func (s *RepositoryPolicyState) Version() (uint64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, version, err := s.store.GlobalPolicyState(ctx)
	return version, err
}

func (s *RepositoryPolicyState) SetGlobalKill(enabled bool) (uint64, error) {
	return s.SetGlobalKillWithAudit(context.Background(), enabled, platform.AuditEvent{
		Actor: "system", Action: "control.global_kill_switch", Decision: "allow", Result: strconv.FormatBool(enabled), CreatedAt: time.Now().UTC()})
}

func (s *RepositoryPolicyState) SetGlobalKillWithAudit(ctx context.Context, enabled bool, event platform.AuditEvent) (uint64, error) {
	return s.store.SetGlobalPolicyStateWithAudit(ctx, enabled, event)
}

func (s *RepositoryPolicyState) AgentRevoked(agentID string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.store.AgentRevocationState(ctx, agentID)
}

func (s *RepositoryPolicyState) SetAgentRevoked(agentID string, revoked bool) error {
	return s.SetAgentRevokedWithAudit(context.Background(), agentID, revoked, platform.AuditEvent{
		Actor: "system", AgentID: agentID, Action: agentRevocationAction(revoked), Decision: "allow", Result: agentRevocationResult(revoked), CreatedAt: time.Now().UTC()})
}

func (s *RepositoryPolicyState) SetAgentRevokedWithAudit(ctx context.Context, agentID string, revoked bool, event platform.AuditEvent) error {
	event.AgentID = agentID
	return s.store.SetAgentRevocationStateWithAudit(ctx, agentID, revoked, event)
}
