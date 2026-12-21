package controlplane

import (
	"errors"
	"testing"

	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

func TestPolicyDefaultsToDenyAndAllowsExplicitGrant(t *testing.T) {
	store := platform.NewStore()
	policy := NewPolicyEngine(store)
	if got := policy.Evaluate("parent-orchestrator", "terminal", "workspace", "execute", false); got.Effect != "deny" {
		t.Fatalf("default policy = %#v", got)
	}
	store.SetPermission(platform.ToolPermission{AgentID: "parent-orchestrator", Tool: "terminal", Resource: "workspace", Operation: "execute", Effect: "allow"})
	if got := policy.Evaluate("parent-orchestrator", "terminal", "workspace", "execute", false); got.Effect != "allow" {
		t.Fatalf("explicit policy = %#v", got)
	}
}

func TestRepositoryPolicyStateIsDurableAndFailClosed(t *testing.T) {
	store := platform.NewStore()
	state, err := NewRepositoryPolicyState(store)
	if err != nil {
		t.Fatal(err)
	}
	policy := NewPolicyEngineWithState(store, state)
	agent := store.CreateAgent(platform.Agent{Name: "revocation-check", Role: "worker"})
	if revoked, err := state.AgentRevoked(agent.ID); err != nil || revoked {
		t.Fatalf("new agent state revoked=%v err=%v", revoked, err)
	}
	if err := state.SetAgentRevokedWithAudit(t.Context(), agent.ID, true, platform.AuditEvent{Actor: "owner", Action: "execution.agent.revoked", Decision: "allow", Result: "stopped"}); err != nil {
		t.Fatal(err)
	}
	if revoked, err := state.AgentRevoked(agent.ID); err != nil || !revoked {
		t.Fatalf("revoked agent state revoked=%v err=%v", revoked, err)
	}
	if err := policy.SetGlobalKill(true); err != nil {
		t.Fatal(err)
	}
	if !policy.GlobalKill() {
		t.Fatal("transactional global kill state was not observed by the policy engine")
	}
	if version := policy.Version(); version != 2 {
		t.Fatalf("policy version=%d, want 2", version)
	}
	if err := state.SetAgentRevokedWithAudit(t.Context(), "missing-agent", false, platform.AuditEvent{Actor: "owner", Action: "execution.agent.restored", Decision: "allow"}); !errors.Is(err, platform.ErrNotFound) {
		t.Fatalf("unknown agent revocation error=%v, want fail-closed not found", err)
	}
}

func TestApprovalFingerprintCannotBeChangedOrReplayed(t *testing.T) {
	store := platform.NewStore()
	policy := NewPolicyEngine(store)
	broker := NewApprovalBroker(store, policy)
	agent := store.CreateAgent(platform.Agent{Name: "Developer", Role: "worker"})
	task := store.CreateTask(platform.Task{Objective: "deploy", AgentID: agent.ID})
	store.SetPermission(platform.ToolPermission{AgentID: agent.ID, Tool: "deploy", Resource: "production", Operation: "execute", Effect: "allow", Approval: true})
	request, err := broker.Request(agent.ID, task.ID, "deploy", "execute", map[string]any{"commit": "abc"}, []string{"production"}, "high", "deploy abc", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = broker.Decide(request.ID, "approved", "looks good"); err != nil {
		t.Fatal(err)
	}
	approved, _ := store.GetApproval(request.ID)
	if err = broker.ValidateExecution(approved, "deploy", "execute", map[string]any{"commit": "different"}, []string{"production"}); !errors.Is(err, ErrReplay) {
		t.Fatalf("changed action error = %v", err)
	}
	if err = broker.ValidateExecution(approved, "deploy", "execute", map[string]any{"commit": "abc"}, []string{"production"}); err != nil {
		t.Fatalf("exact action rejected: %v", err)
	}
	if err = broker.ConsumeExecution(request.ID, "deploy", "execute", map[string]any{"commit": "abc"}, []string{"production"}); err != nil {
		t.Fatalf("first consumption failed: %v", err)
	}
	if err = broker.ConsumeExecution(request.ID, "deploy", "execute", map[string]any{"commit": "abc"}, []string{"production"}); !errors.Is(err, ErrDenied) && !errors.Is(err, ErrReplay) {
		t.Fatalf("consumed approval error = %v", err)
	}
	consumedAudit := false
	for _, event := range store.AuditEvents() {
		if event.Action == "approval.consumed" && event.ApprovalID == request.ID {
			consumedAudit = true
		}
	}
	if !consumedAudit {
		t.Fatal("approval consumption was not durably audited")
	}
	if _, err = broker.Decide(request.ID, "approved", "replay"); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay decision error = %v", err)
	}
}

func TestMemoryRejectsSecrets(t *testing.T) {
	memory := NewMemoryService(platform.NewStore())
	if _, err := memory.Put(platform.MemoryRecord{Content: "API_KEY=do-not-store"}); !errors.Is(err, ErrSecret) {
		t.Fatalf("secret error = %v", err)
	}
}

func TestQuotaUsesProjectLimits(t *testing.T) {
	quota := NewQuotaManager()
	quota.Configure("p", 1, 10, 2)
	if !quota.Allow("p", 5) || quota.Allow("p", 5) {
		t.Fatal("quota did not enforce rpm")
	}
	if quota.Allow("missing", 1) {
		t.Fatal("unknown project was allowed")
	}
}

func TestQuotaDayKeyUsesPacificMidnight(t *testing.T) {
	before := time.Date(2026, 11, 8, 7, 59, 0, 0, time.UTC)
	after := before.Add(2 * time.Minute)
	if quotaDayKey(before) == quotaDayKey(after) {
		t.Fatal("daily quota key did not roll at midnight Pacific")
	}
}

func TestPublicURLBlocksPrivateTargets(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1/x", "http://localhost/x", "http://169.254.169.254/latest/meta-data"} {
		if err := ValidatePublicURL(raw); !errors.Is(err, ErrPrivateURL) {
			t.Fatalf("%s was not blocked: %v", raw, err)
		}
	}
	if err := ValidatePublicURL("https://example.com"); err != nil {
		t.Fatalf("public URL rejected: %v", err)
	}
}

func TestPolicyDenyOverridesAllowRegardlessOfInsertionOrder(t *testing.T) {
	for _, rules := range [][]platform.ToolPermission{
		{
			{AgentID: "parent-orchestrator", Tool: "search_web", Resource: "public-web", Operation: "read", Effect: "allow"},
			{AgentID: "parent-orchestrator", Tool: "search_web", Resource: "public-web/private", Operation: "read", Effect: "deny"},
		},
		{
			{AgentID: "parent-orchestrator", Tool: "search_web", Resource: "public-web/private", Operation: "read", Effect: "deny"},
			{AgentID: "parent-orchestrator", Tool: "search_web", Resource: "public-web", Operation: "read", Effect: "allow"},
		},
	} {
		store := platform.NewStore()
		for _, rule := range rules {
			store.SetPermission(rule)
		}
		policy := NewPolicyEngine(store)
		got := policy.Evaluate("parent-orchestrator", "search_web", "public-web/private", "read", false)
		if got.Effect != "deny" {
			t.Fatalf("explicit deny was shadowed by allow: %+v", got)
		}
	}
}

func TestPolicyMatchingApprovalRuleCannotBeBypassedByUnapprovedAllow(t *testing.T) {
	store := platform.NewStore()
	store.SetPermission(platform.ToolPermission{AgentID: "parent-orchestrator", Tool: "open_url", Resource: "public-web", Operation: "read", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: "parent-orchestrator", Tool: "open_url", Resource: "public-web", Operation: "read", Effect: "allow", Approval: true})
	policy := NewPolicyEngine(store)
	got := policy.Evaluate("parent-orchestrator", "open_url", "public-web", "read", false)
	if got.Effect != "approval_required" {
		t.Fatalf("approval rule was shadowed by unapproved allow: %+v", got)
	}
}
