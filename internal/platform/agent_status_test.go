package platform

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestWorkerActivationIsOwnerAuditedAndRevocable(t *testing.T) {
	store := NewStore()
	agent := store.CreateAgent(Agent{Name: "reviewer", Role: "worker", Model: "gemini-3.5-flash-lite"})
	if agent.Status != "paused" {
		t.Fatalf("new worker status = %q, want paused", agent.Status)
	}
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "active", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	active, ok := store.GetAgent(agent.ID)
	if !ok || active.Status != "active" {
		t.Fatalf("activated agent = %+v, found=%v", active, ok)
	}
	event := store.AuditEvents()[len(store.AuditEvents())-1]
	if event.Actor != "owner" || event.Action != "agent.activated" || event.AgentID != agent.ID || event.Result != "active" {
		t.Fatalf("activation audit event = %+v", event)
	}
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "paused", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	paused, ok := store.GetAgent(agent.ID)
	if !ok || paused.Status != "paused" {
		t.Fatalf("paused agent = %+v, found=%v", paused, ok)
	}
}

func TestWorkerActivationRejectsReservedAgentsInvalidStateAndCanceledContext(t *testing.T) {
	store := NewStore()
	for _, id := range []string{"owner", "parent-orchestrator"} {
		if err := store.SetAgentStatusWithAudit(context.Background(), id, "active", AuditEvent{Actor: "owner"}); !errors.Is(err, ErrConflict) {
			t.Errorf("reserved agent %s status error = %v, want conflict", id, err)
		}
	}
	agent := store.CreateAgent(Agent{Name: "worker", Role: "worker"})
	for _, status := range []string{"", "running", "revoked", "deleted"} {
		if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, status, AuditEvent{}); err == nil {
			t.Errorf("unsupported agent status %q accepted", status)
		}
	}
	if err := store.SetAgentStatusWithAudit(context.Background(), "missing", "active", AuditEvent{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing agent status error = %v, want not found", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.SetAgentStatusWithAudit(ctx, agent.ID, "active", AuditEvent{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled activation error = %v", err)
	}
	current, _ := store.GetAgent(agent.ID)
	if current.Status != "paused" {
		t.Fatalf("canceled activation changed status: %q", current.Status)
	}
}

func TestWorkerProfileUpdateUsesCASRequiresPausedAndAuditsWithoutLeakingInstructions(t *testing.T) {
	store := NewStore()
	agent := store.CreateAgent(Agent{Name: "worker", Role: "worker", Model: "gemini-3.5-flash-lite"})
	updated, err := store.UpdateAgentProfileWithAudit(context.Background(), agent.ID, agent.ProfileVersion, "gemini-3.5-flash-lite", "Use concise structured reports", 12, AuditEvent{Actor: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if updated.ProfileVersion != agent.ProfileVersion+1 || updated.Instructions != "Use concise structured reports" || updated.MaxLLMCalls != 12 {
		t.Fatalf("updated profile = %+v", updated)
	}
	if _, err := store.UpdateAgentProfileWithAudit(context.Background(), agent.ID, agent.ProfileVersion, "gemini-3.5-flash-lite", "stale", 8, AuditEvent{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale CAS error = %v, want conflict", err)
	}
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "active", AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateAgentProfileWithAudit(context.Background(), agent.ID, updated.ProfileVersion, "gemini-3.5-flash-lite", "active edit", 8, AuditEvent{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("active profile update error = %v, want conflict", err)
	}
	last := store.AuditEvents()[len(store.AuditEvents())-1]
	if last.Action != "agent.activated" && last.Action != "agent.profile.updated" {
		t.Fatalf("unexpected latest audit event: %+v", last)
	}
	for _, event := range store.AuditEvents() {
		if strings.Contains(event.Result, "Use concise structured reports") {
			t.Fatalf("audit leaked profile instructions: %+v", event)
		}
	}
}

func TestWorkerProfileUpdateRejectsPendingAssignedTask(t *testing.T) {
	store := NewStore()
	agent := store.CreateAgent(Agent{Name: "worker", Role: "worker", Model: "gemini-3.5-flash-lite"})
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "active", AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTaskWithOutbox(context.Background(), Task{Objective: "queued", AgentID: agent.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "paused", AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateAgentProfileWithAudit(context.Background(), agent.ID, agent.ProfileVersion, "gemini-3.5-flash-lite", "change", 8, AuditEvent{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending-task profile update error = %v, want conflict", err)
	}
}
