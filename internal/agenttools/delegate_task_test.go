package agenttools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/controlplane"
	"github.com/alibuildswebsites-ux/kavachflow/internal/orchestration"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

func newDelegateTaskFixture(t *testing.T, allow bool) (*BoundDelegateTask, *platform.Store, platform.Task, platform.Agent, controlplane.Lease, *orchestration.ManifestSigner) {
	t.Helper()
	store := platform.NewStore()
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	worker := store.CreateAgent(platform.Agent{Name: "researcher", Role: "worker", Status: "paused", Model: "gemini-3.5-flash-lite", Tools: []string{"search_web", "open_url"}, MemoryScopes: []string{"task-private", "workspace"}})
	if err := store.SetAgentStatusWithAudit(context.Background(), worker.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	parent := store.CreateTask(platform.Task{Objective: "coordinate", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	lease, err := gateway.BeginContext(context.Background(), "parent-orchestrator", parent.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if allow {
		if err := store.SetPermissionWithAudit(context.Background(), platform.ToolPermission{AgentID: "parent-orchestrator", Tool: "delegate_task", Resource: "task:" + parent.ID, Operation: "delegate", Effect: "allow"}, platform.AuditEvent{Actor: "owner", Action: "permission.changed", Decision: "allow"}); err != nil {
			t.Fatal(err)
		}
	}
	signer, err := orchestration.GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	bound, err := NewBoundDelegateTask(store, gateway, signer, "gemini-3.5-flash-lite")
	if err != nil {
		t.Fatal(err)
	}
	return bound, store, parent, worker, lease, signer
}

func validDelegateArgs(agentID string) DelegateTaskArgs {
	return DelegateTaskArgs{AgentID: agentID, Objective: "Research primary sources and cite them", Acceptance: []string{"include source URLs", "separate facts from inference"}, AllowedTools: []string{"search_web", "open_url"}, MemoryScopes: []string{"task-private"}, MaxLLMCalls: 4, ExpiresInMinutes: 30}
}

func TestDelegateTaskRequiresOwnerPermissionAndValidParentLease(t *testing.T) {
	bound, store, parent, worker, lease, _ := newDelegateTaskFixture(t, false)
	args := validDelegateArgs(worker.ID)
	if _, err := bound.execute(context.Background(), lease.ID, parent.ID, args); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("delegation without explicit owner permission = %v", err)
	}
	if tasks, err := store.ChildTasks(context.Background(), parent.ID); err != nil || len(tasks) != 0 {
		t.Fatalf("unauthorized delegation created tasks=%+v err=%v", tasks, err)
	}
	if _, err := bound.execute(context.Background(), "", parent.ID, args); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("delegation without lease = %v", err)
	}
}

func TestDelegateTaskRequiresSourceInspectionForWebResearch(t *testing.T) {
	bound, store, parent, worker, lease, _ := newDelegateTaskFixture(t, true)
	args := validDelegateArgs(worker.ID)
	args.AllowedTools = []string{"search_web"}
	if _, err := bound.execute(context.Background(), lease.ID, parent.ID, args); err == nil || !strings.Contains(err.Error(), "requires both search_web and open_url") {
		t.Fatalf("research delegation without open_url error=%v", err)
	}
	if children, err := store.ChildTasks(context.Background(), parent.ID); err != nil || len(children) != 0 {
		t.Fatalf("incomplete research delegation created children=%+v err=%v", children, err)
	}
}

func TestDelegateTaskCreatesSignedChildWithTransactionalOutbox(t *testing.T) {
	bound, store, parent, worker, lease, signer := newDelegateTaskFixture(t, true)
	result, err := bound.execute(context.Background(), lease.ID, parent.ID, validDelegateArgs(worker.ID))
	if err != nil {
		t.Fatal(err)
	}
	if result.TaskID == "" || result.AgentID != worker.ID || result.Status != "queued" || result.Depth != 1 || result.KeyID != signer.KeyID() {
		t.Fatalf("delegation result = %+v", result)
	}
	child, ok := store.GetTask(result.TaskID)
	if !ok || child.ParentTaskID != parent.ID || child.AgentID != worker.ID || child.Depth != 1 || child.Status != "queued" {
		t.Fatalf("delegated child = %+v found=%v", child, ok)
	}
	signed, found, err := store.GetAgentManifest(context.Background(), child.ID)
	if err != nil || !found {
		t.Fatalf("delegated manifest found=%v err=%v", found, err)
	}
	if err := signer.Verify(signed, time.Now()); err != nil {
		t.Fatalf("persisted manifest verification: %v", err)
	}
	if signed.Manifest.AgentID != worker.ID || signed.Manifest.IssuerAgentID != "parent-orchestrator" || signed.Manifest.TaskID != child.ID {
		t.Fatalf("manifest identity binding = %+v", signed.Manifest)
	}
	outbox, err := store.PendingOutbox(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var queued bool
	for _, event := range outbox {
		if event.ID == child.ID && event.Type == "task.created" && event.TaskID == child.ID {
			queued = true
		}
	}
	if !queued {
		t.Fatalf("child outbox dispatch missing: %+v", outbox)
	}
}

func TestDelegateTaskUsesPinnedGemini35ModelAndBoundedProfileBudget(t *testing.T) {
	bound, store, parent, _, lease, signer := newDelegateTaskFixture(t, true)
	worker := store.CreateAgent(platform.Agent{Name: "flash-lite-worker", Role: "worker", Model: "gemini-3.5-flash-lite", MaxLLMCalls: 2, Tools: []string{"search_web", "open_url"}, MemoryScopes: []string{"task-private"}})
	if err := store.SetAgentStatusWithAudit(context.Background(), worker.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	bound, err := NewBoundDelegateTaskWithModels(store, bound.gateway, signer, []string{"gemini-3.5-flash-lite"})
	if err != nil {
		t.Fatal(err)
	}
	args := validDelegateArgs(worker.ID)
	args.Model = ""
	args.MaxLLMCalls = 2
	result, err := bound.execute(context.Background(), lease.ID, parent.ID, args)
	if err != nil {
		t.Fatal(err)
	}
	signed, found, err := store.GetAgentManifest(context.Background(), result.TaskID)
	if err != nil || !found || signed.Manifest.Model != "gemini-3.5-flash-lite" || signed.Manifest.MaxLLMCalls != 2 {
		t.Fatalf("profile-bound manifest=%+v found=%v err=%v", signed, found, err)
	}
	args.MaxLLMCalls = 3
	if _, err := bound.execute(context.Background(), lease.ID, parent.ID, args); err == nil {
		t.Fatal("delegated call budget above the owner profile was accepted")
	}
}

func TestDelegateTaskRejectsAlternateModelForExistingWorker(t *testing.T) {
	bound, store, parent, _, lease, _ := newDelegateTaskFixture(t, true)
	worker := store.CreateAgent(platform.Agent{Name: "alternate-model-worker", Role: "worker", Model: "gemini-2.5-flash-lite", MaxLLMCalls: 2, Tools: []string{"search_web", "open_url"}, MemoryScopes: []string{"task-private"}})
	if err := store.SetAgentStatusWithAudit(context.Background(), worker.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	args := validDelegateArgs(worker.ID)
	args.Model = ""
	if _, err := bound.execute(context.Background(), lease.ID, parent.ID, args); err == nil || !strings.Contains(err.Error(), "pinned to gemini-3.5-flash-lite") {
		t.Fatalf("alternate specialist model error=%v", err)
	}
	if children, err := store.ChildTasks(context.Background(), parent.ID); err != nil || len(children) != 0 {
		t.Fatalf("alternate-model worker created child task(s): %+v err=%v", children, err)
	}
}

func TestDelegateTaskRejectsCapabilityEscalationAndInvalidBounds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*DelegateTaskArgs)
	}{
		{name: "unapproved tool", mutate: func(a *DelegateTaskArgs) { a.AllowedTools = []string{"sandbox_exec"} }},
		{name: "unsupported tool", mutate: func(a *DelegateTaskArgs) { a.AllowedTools = []string{"host_shell"} }},
		{name: "unapproved memory scope", mutate: func(a *DelegateTaskArgs) { a.MemoryScopes = []string{"owner-global"} }},
		{name: "task-private scope omitted", mutate: func(a *DelegateTaskArgs) { a.MemoryScopes = []string{"workspace"} }},
		{name: "too many model calls", mutate: func(a *DelegateTaskArgs) { a.MaxLLMCalls = orchestration.MaxManifestLLMCalls + 1 }},
		{name: "expired manifest", mutate: func(a *DelegateTaskArgs) { a.ExpiresInMinutes = 0 }},
		{name: "unsupported model", mutate: func(a *DelegateTaskArgs) { a.Model = "another-model" }},
		{name: "empty objective", mutate: func(a *DelegateTaskArgs) { a.Objective = " " }},
		{name: "oversized acceptance", mutate: func(a *DelegateTaskArgs) { a.Acceptance = []string{strings.Repeat("x", 501)} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bound, store, parent, worker, lease, _ := newDelegateTaskFixture(t, true)
			args := validDelegateArgs(worker.ID)
			tc.mutate(&args)
			if _, err := bound.execute(context.Background(), lease.ID, parent.ID, args); err == nil {
				t.Fatal("invalid delegation was accepted")
			}
			if children, err := store.ChildTasks(context.Background(), parent.ID); err != nil || len(children) != 0 {
				t.Fatalf("invalid delegation persisted children=%+v err=%v", children, err)
			}
		})
	}
}

func TestDelegateTaskCapsDepthAndActiveChildren(t *testing.T) {
	bound, store, parent, worker, lease, _ := newDelegateTaskFixture(t, true)
	// Active child limit is reached only after five distinct authorized children.
	for i := 0; i < MaxDelegatedChildren; i++ {
		args := validDelegateArgs(worker.ID)
		if _, err := bound.execute(context.Background(), lease.ID, parent.ID, args); err != nil {
			t.Fatalf("delegate child %d: %v", i, err)
		}
	}
	if _, err := bound.execute(context.Background(), lease.ID, parent.ID, validDelegateArgs(worker.ID)); err == nil {
		t.Fatal("sixth concurrent child accepted")
	}
	if children, err := store.ChildTasks(context.Background(), parent.ID); err != nil || len(children) != MaxDelegatedChildren {
		t.Fatalf("children=%d err=%v", len(children), err)
	}
	parentTask, _ := store.GetTask(parent.ID)
	if parentTask.Depth != 0 {
		t.Fatalf("root task depth unexpectedly changed: %+v", parentTask)
	}
}

func TestDelegateTaskReusesCapacityAfterFailedChild(t *testing.T) {
	bound, store, parent, worker, lease, _ := newDelegateTaskFixture(t, true)
	children := make([]DelegateTaskResult, MaxDelegatedChildren)
	for i := range children {
		result, err := bound.execute(context.Background(), lease.ID, parent.ID, validDelegateArgs(worker.ID))
		if err != nil {
			t.Fatalf("create child %d: %v", i, err)
		}
		children[i] = result
	}
	if err := store.MarkTaskFailedWithAudit(context.Background(), children[0].TaskID, "bounded execution attempts exhausted", platform.AuditEvent{Actor: "system", TaskID: children[0].TaskID, Action: "task.failed"}); err != nil {
		t.Fatalf("mark child failed: %v", err)
	}
	second, err := bound.execute(context.Background(), lease.ID, parent.ID, validDelegateArgs(worker.ID))
	if err != nil {
		t.Fatalf("failed child incorrectly consumed active delegation capacity: %v", err)
	}
	if second.TaskID == children[0].TaskID || second.Status != "queued" {
		t.Fatalf("second delegated task = %+v", second)
	}
}

func TestDelegateTaskAutoProvisionsSpecialistWithInstalledSkills(t *testing.T) {
	bound, store, parent, _, lease, _ := newDelegateTaskFixture(t, true)
	skillID := "0123456789abcdef0123456789abcdef"
	if err := store.PutSkillWithAudit(context.Background(), platform.Skill{ID: skillID, Name: "frontend-design", SourceURL: "https://github.com/acme/skills/tree/0123456789abcdef0123456789abcdef01234567/skills/frontend-design", CommitSHA: "0123456789abcdef0123456789abcdef01234567", Version: "0123456789ab", ContentHash: "abcdef", SecurityStatus: "passed", Compatibility: "installed:" + skillID}, platform.AuditEvent{Actor: "owner", Action: "skill.installed", Decision: "allow"}); err != nil {
		t.Fatal(err)
	}
	args := validDelegateArgs("")
	args.AgentName = "Frontend specialist"
	args.SkillIDs = []string{skillID}
	args.Model = "gemini-3.5-flash-lite"
	result, err := bound.execute(context.Background(), lease.ID, parent.ID, args)
	if err != nil {
		t.Fatal(err)
	}
	worker, exists := store.GetAgent(result.AgentID)
	if !exists || worker.Status != "active" || worker.Role != "worker" || len(worker.SkillIDs) != 1 || worker.SkillIDs[0] != skillID || !worker.ManagedByParent {
		t.Fatalf("auto-provisioned worker=%+v exists=%v", worker, exists)
	}
	var inheritedSearch bool
	for _, permission := range store.Permissions() {
		if permission.AgentID == worker.ID && permission.Tool == "search_web" && permission.Resource == "public-web" && permission.Operation == "read" && permission.Effect == "allow" {
			inheritedSearch = true
		}
	}
	if !inheritedSearch {
		t.Fatal("specialist did not receive the exact parent-granted search capability")
	}
	child, exists := store.GetTask(result.TaskID)
	if !exists || child.AgentID != worker.ID || child.ParentTaskID != parent.ID {
		t.Fatalf("delegated child=%+v exists=%v", child, exists)
	}
}

func TestDelegateTaskAutoProvisionRejectsUninstalledSkill(t *testing.T) {
	bound, store, parent, _, lease, _ := newDelegateTaskFixture(t, true)
	args := validDelegateArgs("")
	args.SkillIDs = []string{"0123456789abcdef0123456789abcdef"}
	if _, err := bound.execute(context.Background(), lease.ID, parent.ID, args); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("uninstalled skill error=%v", err)
	}
	for _, agent := range store.Agents() {
		if agent.Name == "Specialist Research primary sources and cite them" {
			t.Fatal("created specialist despite rejecting its skill")
		}
	}
}

func TestAutoProvisionedSpecialistsCannotOverridePinnedGeminiModel(t *testing.T) {
	bound, store, parent, _, lease, _ := newDelegateTaskFixture(t, true)
	args := validDelegateArgs("")
	args.Model = "gemini-2.5-flash-lite"
	if _, err := bound.execute(context.Background(), lease.ID, parent.ID, args); err == nil || !strings.Contains(err.Error(), "pinned to gemini-3.5-flash-lite") {
		t.Fatalf("non-pinned specialist model error=%v", err)
	}
	if children, err := store.ChildTasks(context.Background(), parent.ID); err != nil || len(children) != 0 {
		t.Fatalf("non-pinned model persisted child tasks=%+v err=%v", children, err)
	}
}
