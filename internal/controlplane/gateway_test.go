package controlplane

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

func claimGatewayTask(t *testing.T, store *platform.Store, task platform.Task) {
	t.Helper()
	if !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("could not claim task %s for gateway test", task.ID)
	}
}

type auditFailRepository struct {
	platform.Repository
	err error
}

func (r *auditFailRepository) AppendAuditContext(context.Context, platform.AuditEvent) error {
	return r.err
}

func (r *auditFailRepository) SetGlobalPolicyStateWithAudit(ctx context.Context, enabled bool, event platform.AuditEvent) (uint64, error) {
	if r.err != nil {
		return 0, r.err
	}
	return r.Repository.SetGlobalPolicyStateWithAudit(ctx, enabled, event)
}

func TestExecutionGatewayFailsClosedWhenAuditPersistenceFails(t *testing.T) {
	store := platform.NewStore()
	agent := store.CreateAgent(platform.Agent{Name: "audit-worker", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "audit gate", AgentID: agent.ID})
	claimGatewayTask(t, store, task)
	store.SetPermission(platform.ToolPermission{AgentID: agent.ID, Tool: "read", Resource: "public", Operation: "read", Effect: "allow"})
	repository := &auditFailRepository{Repository: store, err: errors.New("audit unavailable")}
	policy := NewPolicyEngine(repository)
	gateway := NewExecutionGateway(repository, policy, NewApprovalBroker(repository, policy), NewQuotaManager())
	if _, err := gateway.Begin(agent.ID, task.ID, time.Minute); err == nil {
		t.Fatal("lease was created when its audit record could not be persisted")
	}
	repository.err = nil
	lease, err := gateway.Begin(agent.ID, task.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	repository.err = errors.New("audit unavailable")
	if err := gateway.AuthorizeTool(lease.ID, "read", "read", "public", nil, "", "", 0); err == nil {
		t.Fatal("tool was authorized when its audit record could not be persisted")
	}
}

func TestKillSwitchDoesNotChangeWithoutAuditPersistence(t *testing.T) {
	store := platform.NewStore()
	repository := &auditFailRepository{Repository: store, err: errors.New("audit unavailable")}
	policy := NewPolicyEngine(repository)
	if err := policy.SetGlobalKillContext(context.Background(), true, platform.AuditEvent{Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: "true"}); err == nil {
		t.Fatal("kill-switch update succeeded without an audit write")
	}
	if policy.GlobalKill() {
		t.Fatal("kill-switch changed despite failed audit persistence")
	}
}

type memoryRevocations struct {
	mu      sync.Mutex
	revoked map[string]bool
	fail    bool
	audit   []platform.AuditEvent
}

func (m *memoryRevocations) AgentRevoked(id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return true, errors.New("state unavailable")
	}
	return m.revoked[id], nil
}
func (m *memoryRevocations) SetAgentRevoked(id string, value bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("state unavailable")
	}
	m.revoked[id] = value
	return nil
}
func (m *memoryRevocations) SetAgentRevokedWithAudit(_ context.Context, id string, value bool, event platform.AuditEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("state unavailable")
	}
	m.revoked[id] = value
	m.audit = append(m.audit, event)
	return nil
}

func TestAgentRevocationIsSharedAndFailsClosed(t *testing.T) {
	store := platform.NewStore()
	policy := NewPolicyEngine(store)
	state := &memoryRevocations{revoked: map[string]bool{}}
	first := NewExecutionGatewayWithRevocations(store, policy, NewApprovalBroker(store, policy), NewQuotaManager(), state)
	second := NewExecutionGatewayWithRevocations(store, policy, NewApprovalBroker(store, policy), NewQuotaManager(), state)
	task := store.CreateTask(platform.Task{Objective: "research", AgentID: "parent-orchestrator"})
	claimGatewayTask(t, store, task)
	if _, err := first.Begin("parent-orchestrator", task.ID, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := first.SetAgentRevoked("parent-orchestrator", true); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Begin("parent-orchestrator", task.ID, time.Minute); !errors.Is(err, ErrLease) {
		t.Fatalf("revoked agent began a lease: %v", err)
	}
	state.mu.Lock()
	state.fail = true
	state.mu.Unlock()
	if _, err := second.Begin("parent-orchestrator", task.ID, time.Minute); !errors.Is(err, ErrLease) {
		t.Fatalf("state failure did not deny execution: %v", err)
	}
}

func TestExecutionGatewayHonorsKillSwitchAndRevocation(t *testing.T) {
	store := platform.NewStore()
	policy := NewPolicyEngine(store)
	quota := NewQuotaManager()
	quota.Configure("tool", 10, 1000, 10)
	gateway := NewExecutionGateway(store, policy, NewApprovalBroker(store, policy), quota)
	agent := store.CreateAgent(platform.Agent{Name: "worker", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "work", AgentID: agent.ID})
	claimGatewayTask(t, store, task)
	lease, err := gateway.Begin(agent.ID, task.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	store.SetPermission(platform.ToolPermission{AgentID: agent.ID, Tool: "read", Resource: "public", Operation: "read", Effect: "allow"})
	if err := gateway.AuthorizeTool(lease.ID, "read", "read", "public", nil, "", "tool", 1); err != nil {
		t.Fatal(err)
	}
	gateway.RevokeAgent(agent.ID)
	if _, err := gateway.Check(lease.ID); !errors.Is(err, ErrLease) {
		t.Fatalf("revoked lease error = %v", err)
	}
	policy.SetGlobalKill(true)
	if _, err := gateway.Begin(agent.ID, task.ID, 0); !errors.Is(err, ErrLease) {
		t.Fatalf("killed begin error = %v", err)
	}
}

func TestExecutionGatewayBindsApprovalToLease(t *testing.T) {
	store := platform.NewStore()
	policy := NewPolicyEngine(store)
	quota := NewQuotaManager()
	quota.Configure("deploy", 10, 1000, 10)
	agentA := store.CreateAgent(platform.Agent{Name: "a", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(context.Background(), agentA.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	agentB := store.CreateAgent(platform.Agent{Name: "b", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(context.Background(), agentB.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	taskA := store.CreateTask(platform.Task{Objective: "deploy", AgentID: agentA.ID})
	taskB := store.CreateTask(platform.Task{Objective: "deploy", AgentID: agentB.ID})
	claimGatewayTask(t, store, taskA)
	claimGatewayTask(t, store, taskB)
	permission := platform.ToolPermission{Tool: "deploy", Resource: "production", Operation: "execute", Effect: "allow", Approval: true}
	permission.AgentID = agentA.ID
	store.SetPermission(permission)
	permission.AgentID = agentB.ID
	store.SetPermission(permission)
	broker := NewApprovalBroker(store, policy)
	approval, err := broker.Request(agentA.ID, taskA.ID, "deploy", "execute", map[string]any{"version": "a"}, []string{"production"}, "high", "deploy", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Decide(approval.ID, "approved", ""); err != nil {
		t.Fatal(err)
	}
	gateway := NewExecutionGateway(store, policy, broker, quota)
	leaseB, err := gateway.Begin(agentB.ID, taskB.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := gateway.AuthorizeTool(leaseB.ID, "deploy", "execute", "production", map[string]any{"version": "a"}, approval.ID, "deploy", 1); !errors.Is(err, ErrDenied) {
		t.Fatalf("cross-lease approval use error = %v, want denial", err)
	}
}

func TestExecutionGatewayRequiresActiveWorkerAndStopsPausedLease(t *testing.T) {
	store := platform.NewStore()
	policy := NewPolicyEngine(store)
	gateway := NewExecutionGateway(store, policy, NewApprovalBroker(store, policy), NewQuotaManager())
	agent := store.CreateAgent(platform.Agent{Name: "delegated-worker", Role: "worker"})
	task := store.CreateTask(platform.Task{Objective: "delegated work", AgentID: agent.ID})
	claimGatewayTask(t, store, task)
	if _, err := gateway.Begin(agent.ID, task.ID, time.Minute); !errors.Is(err, ErrLease) {
		t.Fatalf("paused worker began a lease: %v", err)
	}
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	lease, err := gateway.Begin(agent.ID, task.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "paused", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := gateway.Check(lease.ID); !errors.Is(err, ErrLease) {
		t.Fatalf("paused worker retained active lease: %v", err)
	}
}

func TestExecutionGatewayEndReleasesFinishedLease(t *testing.T) {
	store := platform.NewStore()
	policy := NewPolicyEngine(store)
	gateway := NewExecutionGateway(store, policy, NewApprovalBroker(store, policy), NewQuotaManager())
	agent := store.CreateAgent(platform.Agent{Name: "worker", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "finished work", AgentID: agent.ID})
	claimGatewayTask(t, store, task)
	lease, err := gateway.Begin(agent.ID, task.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(gateway.leases) != 1 {
		t.Fatalf("active leases before end = %d, want 1", len(gateway.leases))
	}
	gateway.End(lease.ID)
	if len(gateway.leases) != 0 {
		t.Fatalf("active leases after end = %d, want 0", len(gateway.leases))
	}
	if _, err := gateway.Check(lease.ID); !errors.Is(err, ErrLease) {
		t.Fatalf("ended lease check error = %v, want ErrLease", err)
	}
}

func TestExecutionGatewayRequiresRunningTaskAndInvalidatesLeaseAfterTaskTransition(t *testing.T) {
	store := platform.NewStore()
	policy := NewPolicyEngine(store)
	agent := store.CreateAgent(platform.Agent{Name: "lease-scope-worker", Role: "worker"})
	if err := store.SetAgentStatusWithAudit(context.Background(), agent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	task := store.CreateTask(platform.Task{Objective: "lease scope", AgentID: agent.ID})
	gateway := NewExecutionGateway(store, policy, NewApprovalBroker(store, policy), NewQuotaManager())
	if _, err := gateway.Begin(agent.ID, task.ID, time.Minute); !errors.Is(err, ErrLease) {
		t.Fatalf("queued task began an execution lease: %v", err)
	}
	claimGatewayTask(t, store, task)
	lease, err := gateway.Begin(agent.ID, task.ID, time.Minute)
	if err != nil {
		t.Fatalf("running task could not begin an execution lease: %v", err)
	}
	if !store.UpdateTaskStatus(task.ID, "failed") {
		t.Fatal("could not transition task to failed for stale-lease regression")
	}
	if _, err := gateway.Check(lease.ID); !errors.Is(err, ErrLease) {
		t.Fatalf("lease remained valid after task left running state: %v", err)
	}
}

func TestExecutionGatewayFencesLeaseWhenTaskIsReclaimed(t *testing.T) {
	store := platform.NewStore()
	task := store.CreateTask(platform.Task{Objective: "yield and resume", AgentID: "parent-orchestrator"})
	claimGatewayTask(t, store, task)
	policy := NewPolicyEngine(store)
	gateway := NewExecutionGateway(store, policy, NewApprovalBroker(store, policy), NewQuotaManager())
	oldLease, err := gateway.Begin("parent-orchestrator", task.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if oldLease.ClaimGeneration == 0 {
		t.Fatal("execution lease was not bound to a claim generation")
	}
	if !store.RequeueRunningTask(task.ID) || !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("could not requeue and reclaim task")
	}
	current, _ := store.GetTask(task.ID)
	if current.ClaimGeneration != oldLease.ClaimGeneration+1 {
		t.Fatalf("claim generation=%d, old=%d", current.ClaimGeneration, oldLease.ClaimGeneration)
	}
	if _, err := gateway.Check(oldLease.ID); !errors.Is(err, ErrLease) {
		t.Fatalf("stale execution lease remained valid after reclaim: %v", err)
	}
	newLease, err := gateway.Begin("parent-orchestrator", task.ID, time.Minute)
	if err != nil {
		t.Fatalf("new task claim could not obtain a lease: %v", err)
	}
	if _, err := gateway.Check(newLease.ID); err != nil {
		t.Fatalf("new execution lease did not validate: %v", err)
	}
}

func TestExecutionGatewayRecordsBoundedResearchActivityForLiveLease(t *testing.T) {
	store := platform.NewStore()
	policy := NewPolicyEngine(store)
	gateway := NewExecutionGateway(store, policy, NewApprovalBroker(store, policy), NewQuotaManager())
	task := store.CreateTask(platform.Task{Objective: "research official documentation", AgentID: "parent-orchestrator"})
	claimGatewayTask(t, store, task)
	lease, err := gateway.Begin("parent-orchestrator", task.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := gateway.RecordToolActivityContext(context.Background(), lease.ID, "research.search.completed", "web-search", "provider=exa · results=3 · query=Agent Skills"); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range store.AuditEvents() {
		if event.Action == "research.search.completed" {
			found = true
			if event.TaskID != task.ID || event.AgentID != "parent-orchestrator" || event.Resource != "web-search" || !strings.Contains(event.Result, "provider=exa") {
				t.Fatalf("research activity audit = %+v", event)
			}
		}
	}
	if !found {
		t.Fatal("successful research activity was not persisted")
	}
	if err := gateway.RecordToolActivityContext(context.Background(), lease.ID, "research.search.failed", "web-search", "temporary provider outage"); err != nil {
		t.Fatalf("record failed research activity: %v", err)
	}
	failed := false
	for _, event := range store.AuditEvents() {
		if event.Action == "research.search.failed" {
			failed = true
			if event.Decision != "error" || event.TaskID != task.ID || !strings.Contains(event.Result, "temporary provider outage") {
				t.Fatalf("failed research activity audit = %+v", event)
			}
		}
	}
	if !failed {
		t.Fatal("failed research activity was not persisted")
	}
	if err := gateway.RecordToolActivityContext(context.Background(), lease.ID, "untrusted.action", "public-web", "summary"); err == nil {
		t.Fatal("unapproved activity type was accepted")
	}
	gateway.End(lease.ID)
	if err := gateway.RecordToolActivityContext(context.Background(), lease.ID, "research.page.opened", "example.com", "opened"); err == nil {
		t.Fatal("expired execution lease recorded activity")
	}
}
