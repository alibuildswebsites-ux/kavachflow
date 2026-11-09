//go:build integration

package platform

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kavachflow/kavachflow/internal/evidence"
)

func TestPostgresMigrationsRLSAndAtomicCompletion(t *testing.T) {
	adminURL := os.Getenv("KAVACHFLOW_TEST_DATABASE_URL")
	if adminURL == "" {
		if os.Getenv("KAVACHFLOW_REQUIRE_INTEGRATION") == "1" {
			t.Fatal("KAVACHFLOW_TEST_DATABASE_URL is required for integration tests")
		}
		t.Skip("set KAVACHFLOW_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	admin, err := NewPostgresStore(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var databaseName string
	if err := admin.pool.QueryRow(ctx, "SELECT current_database()").Scan(&databaseName); err != nil {
		t.Fatal(err)
	}
	if name := strings.ToLower(databaseName); !strings.Contains(name, "test") && !strings.Contains(name, "ci") {
		t.Fatalf("refusing to mutate database %q: integration database name must contain 'test' or 'ci'", databaseName)
	}

	root := filepath.Join("..", "..", "infrastructure", "database")
	roles, err := os.ReadFile(filepath.Join(root, "roles.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.ApplySQL(ctx, string(roles)); err != nil {
		t.Fatalf("bootstrap group roles: %v", err)
	}
	if err := admin.ApplySQL(ctx, "CREATE EXTENSION IF NOT EXISTS pgcrypto"); err != nil {
		t.Fatalf("prepare pgcrypto for the restricted migrator: %v", err)
	}

	suffix := fmt.Sprint(os.Getpid())
	migratorName := "kavachflow_ci_mig_" + suffix
	runtimeName := "kavachflow_ci_run_" + suffix
	untrustedName := "kavachflow_ci_untrusted_" + suffix
	for _, name := range []string{migratorName, runtimeName, untrustedName} {
		statement := fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD 'ci-test-only' NOSUPERUSER NOBYPASSRLS", pgx.Identifier{name}.Sanitize())
		if _, err := admin.pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT kavachflow_migrator TO %s", pgx.Identifier{migratorName}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT kavachflow_runtime TO %s", pgx.Identifier{runtimeName}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT CREATE ON SCHEMA public TO %s", pgx.Identifier{migratorName}.Sanitize())); err != nil {
		t.Fatal(err)
	}

	migratorURL := withLogin(t, adminURL, migratorName, "ci-test-only")
	migrator, err := NewPostgresStore(ctx, migratorURL)
	if err != nil {
		t.Fatal(err)
	}
	defer migrator.Close()
	files := []string{filepath.Join(root, "schema.sql")}
	migrations, err := filepath.Glob(filepath.Join(root, "migrations", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(migrations)
	files = append(files, migrations...)
	for _, filename := range files {
		script, readErr := os.ReadFile(filename)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if applyErr := migrator.ApplySQL(ctx, string(script)); applyErr != nil {
			t.Fatalf("apply as non-superuser migration login (%s): %v", filename, applyErr)
		}
	}
	legacyPolicies := `
DROP POLICY IF EXISTS agents_runtime ON agents;
CREATE POLICY agents_control_plane ON agents USING (current_setting('kavachflow.role', true) = 'control_plane') WITH CHECK (current_setting('kavachflow.role', true) = 'control_plane');
DROP POLICY IF EXISTS tasks_runtime ON tasks;
CREATE POLICY tasks_control_plane ON tasks USING (current_setting('kavachflow.role', true) = 'control_plane') WITH CHECK (current_setting('kavachflow.role', true) = 'control_plane');
DROP POLICY IF EXISTS permissions_runtime ON permissions;
CREATE POLICY permissions_control_plane ON permissions USING (current_setting('kavachflow.role', true) = 'control_plane') WITH CHECK (current_setting('kavachflow.role', true) = 'control_plane');
DROP POLICY IF EXISTS approvals_runtime ON approvals;
CREATE POLICY approvals_control_plane ON approvals USING (current_setting('kavachflow.role', true) = 'control_plane') WITH CHECK (current_setting('kavachflow.role', true) = 'control_plane');
DROP POLICY IF EXISTS memory_runtime ON memory_records;
CREATE POLICY memory_control_plane ON memory_records USING (current_setting('kavachflow.role', true) = 'control_plane') WITH CHECK (current_setting('kavachflow.role', true) = 'control_plane');
DROP POLICY IF EXISTS skills_runtime ON skills;
CREATE POLICY skills_control_plane ON skills USING (current_setting('kavachflow.role', true) = 'control_plane') WITH CHECK (current_setting('kavachflow.role', true) = 'control_plane');
DROP POLICY IF EXISTS audit_runtime_read ON audit_events;
DROP POLICY IF EXISTS audit_runtime_append ON audit_events;
CREATE POLICY audit_read_insert ON audit_events FOR SELECT USING (current_setting('kavachflow.role', true) = 'control_plane');
CREATE POLICY audit_append ON audit_events FOR INSERT WITH CHECK (current_setting('kavachflow.role', true) = 'control_plane');
DROP POLICY IF EXISTS schema_migrations_runtime ON schema_migrations;
CREATE POLICY schema_migrations_control_plane ON schema_migrations USING (current_setting('kavachflow.role', true) = 'control_plane') WITH CHECK (current_setting('kavachflow.role', true) = 'control_plane');
`
	if err := migrator.ApplySQL(ctx, legacyPolicies); err != nil {
		t.Fatalf("install legacy policy fixture: %v", err)
	}
	for _, filename := range migrations {
		script, readErr := os.ReadFile(filename)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if applyErr := migrator.ApplySQL(ctx, string(script)); applyErr != nil {
			t.Fatalf("upgrade legacy RLS policy with %s: %v", filename, applyErr)
		}
	}
	if err := migrator.SchemaReady(ctx); err != nil {
		t.Fatalf("migrator cannot inspect schema readiness: %v", err)
	}
	if err := migrator.ValidateRuntimeRole(ctx); err == nil {
		t.Fatal("migration login unexpectedly passed runtime-role validation")
	}
	if err := admin.ValidateRuntimeRole(ctx); err == nil {
		t.Fatal("superuser unexpectedly passed runtime-role validation")
	}

	runtimeURL := withLogin(t, adminURL, runtimeName, "ci-test-only")
	runtime, err := NewPostgresStore(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if err := runtime.ValidateRuntimeRole(ctx); err != nil {
		t.Fatalf("valid runtime role rejected: %v", err)
	}
	if err := runtime.SchemaReady(ctx); err != nil {
		t.Fatalf("runtime role cannot inspect schema readiness: %v", err)
	}
	if enabled, version, err := runtime.GlobalPolicyState(ctx); err != nil || enabled || version != 1 {
		t.Fatalf("initial PostgreSQL kill state enabled=%v version=%d err=%v", enabled, version, err)
	}
	if version, err := runtime.SetGlobalPolicyStateWithAudit(ctx, true, AuditEvent{Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: "true"}); err != nil || version != 2 {
		t.Fatalf("set PostgreSQL kill state version=%d err=%v", version, err)
	}
	if enabled, _, err := runtime.GlobalPolicyState(ctx); err != nil || !enabled {
		t.Fatalf("PostgreSQL kill state enabled=%v err=%v", enabled, err)
	}
	policyAgent, err := runtime.CreateAgentWithAudit(ctx, Agent{Name: "ci-policy-state", Role: "worker"}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow", Result: "paused"})
	if err != nil {
		t.Fatalf("create policy-state agent: %v", err)
	}
	if revoked, err := runtime.AgentRevocationState(ctx, policyAgent.ID); err != nil || revoked {
		t.Fatalf("new PostgreSQL agent revoked=%v err=%v", revoked, err)
	}
	if err := runtime.SetAgentRevocationStateWithAudit(ctx, policyAgent.ID, true, AuditEvent{Actor: "owner", AgentID: policyAgent.ID, Action: "execution.agent.revoked", Decision: "allow", Result: "stopped"}); err != nil {
		t.Fatalf("revoke PostgreSQL agent: %v", err)
	}
	if revoked, err := runtime.AgentRevocationState(ctx, policyAgent.ID); err != nil || !revoked {
		t.Fatalf("PostgreSQL agent revoked=%v err=%v", revoked, err)
	}
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insertion for policy rollback: %v", err)
	}
	if _, err := runtime.SetGlobalPolicyStateWithAudit(ctx, false, AuditEvent{Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: "false"}); err == nil {
		t.Fatal("global kill state changed without an audit write")
	}
	if enabled, _, err := runtime.GlobalPolicyState(ctx); err != nil || !enabled {
		t.Fatalf("kill state survived failed audit transaction: enabled=%v err=%v", enabled, err)
	}
	if err := runtime.SetAgentRevocationStateWithAudit(ctx, policyAgent.ID, false, AuditEvent{Actor: "owner", AgentID: policyAgent.ID, Action: "execution.agent.restored", Decision: "allow", Result: "enabled"}); err == nil {
		t.Fatal("agent revocation changed without an audit write")
	}
	if revoked, err := runtime.AgentRevocationState(ctx, policyAgent.ID); err != nil || !revoked {
		t.Fatalf("agent revocation survived failed audit transaction: revoked=%v err=%v", revoked, err)
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insertion after policy rollback: %v", err)
	}
	if _, err := runtime.SetGlobalPolicyStateWithAudit(ctx, false, AuditEvent{Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: "false"}); err != nil {
		t.Fatalf("clear PostgreSQL kill state: %v", err)
	}
	relayEvent := AuditEvent{ID: "ci-relay-audit-" + fmt.Sprint(os.Getpid()), Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: "true", CreatedAt: time.Now()}
	if err := runtime.AppendAuditOnceContext(ctx, relayEvent); err != nil {
		t.Fatalf("persist relayed policy audit event: %v", err)
	}
	if err := runtime.AppendAuditOnceContext(ctx, relayEvent); err != nil {
		t.Fatalf("retry relayed policy audit event: %v", err)
	}
	var relayedEventCount int
	if err := admin.pool.QueryRow(ctx, `select count(*) from audit_events where id=$1`, relayEvent.ID).Scan(&relayedEventCount); err != nil || relayedEventCount != 1 {
		t.Fatalf("idempotent relayed audit count=%d err=%v; want one", relayedEventCount, err)
	}
	permission := ToolPermission{AgentID: "parent-orchestrator", Tool: "terminal", Resource: "ci-audit-atomicity", Operation: "execute", Effect: "deny"}
	permissionAudit := AuditEvent{Actor: "owner", AgentID: permission.AgentID, Action: "permission.changed", Decision: "allow", Resource: permission.Resource, Result: permission.Effect}
	if err := runtime.SetPermissionWithAudit(ctx, permission, permissionAudit); err != nil {
		t.Fatalf("write audited permission: %v", err)
	}
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insertion for permission rollback check: %v", err)
	}
	defer func() {
		_, _ = admin.pool.Exec(context.Background(), `grant insert on audit_events to kavachflow_runtime`)
	}()
	if err := runtime.SetPermissionWithAudit(ctx, ToolPermission{AgentID: "parent-orchestrator", Tool: "terminal", Resource: "ci-audit-rollback", Operation: "execute", Effect: "allow"}, AuditEvent{Actor: "owner", Action: "permission.changed", Decision: "allow", Resource: "ci-audit-rollback", Result: "allow"}); err == nil {
		t.Fatal("permission write succeeded without audit insertion permission")
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insertion after permission rollback check: %v", err)
	}
	var rolledBackPermissionExists bool
	if err := admin.pool.QueryRow(ctx, `select exists(select 1 from permissions where resource='ci-audit-rollback')`).Scan(&rolledBackPermissionExists); err != nil || rolledBackPermissionExists {
		t.Fatalf("permission survived failed audit transaction: exists=%v err=%v", rolledBackPermissionExists, err)
	}
	consumptionID := "ci-audit-consumption-" + suffix
	consumption := ApprovalRequest{ID: consumptionID, AgentID: "parent-orchestrator", TaskID: "ci-task-fixture", Tool: "test", Operation: "execute", Arguments: map[string]any{}, Resources: []string{"ci-resource"}, Risk: "low", Preview: "audit rollback", ActionFingerprint: "ci-consume-fingerprint-" + suffix, PolicyVersion: 1, Status: "approved", ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now()}
	runtime.PutApproval(consumption)
	if err := runtime.Error(); err != nil {
		t.Fatalf("insert approval consumption fixture: %v", err)
	}
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insertion for approval-consumption rollback check: %v", err)
	}
	if err := runtime.ConsumeApprovalWithAudit(ctx, consumptionID, consumption.ActionFingerprint, time.Now(), AuditEvent{Actor: "parent-orchestrator", TaskID: consumption.TaskID, AgentID: consumption.AgentID, Action: "approval.consumed", Decision: "allow", ApprovalID: consumptionID, Result: "authorized-once"}); err == nil {
		t.Fatal("approval consumption succeeded without audit insertion permission")
	}
	var approvalStatus string
	if err := runtime.pool.QueryRow(ctx, `select status from approvals where id=$1`, consumptionID).Scan(&approvalStatus); err != nil || approvalStatus != "approved" {
		t.Fatalf("approval state after failed audit transaction = %q, err=%v; want approved", approvalStatus, err)
	}
	updatedApproval := consumption
	updatedApproval.Status = "rejected"
	updatedApproval.DecisionNote = "must roll back with audit"
	if err := runtime.PutApprovalWithAudit(ctx, updatedApproval, AuditEvent{Actor: "owner", Action: "approval.rejected", Decision: "rejected", ApprovalID: consumptionID, Result: "recorded"}); err == nil {
		t.Fatal("approval decision succeeded without audit insertion permission")
	}
	if err := runtime.pool.QueryRow(ctx, `select status from approvals where id=$1`, consumptionID).Scan(&approvalStatus); err != nil || approvalStatus != "approved" {
		t.Fatalf("approval decision survived failed audit transaction: status=%q err=%v", approvalStatus, err)
	}
	newApprovalID := "ci-audit-approval-create-" + suffix
	newApproval := consumption
	newApproval.ID = newApprovalID
	newApproval.ActionFingerprint = "ci-create-fingerprint-" + suffix
	if err := runtime.PutApprovalWithAudit(ctx, newApproval, AuditEvent{Actor: "owner", Action: "approval.requested", Decision: "approval_required", ApprovalID: newApprovalID, Result: "paused"}); err == nil {
		t.Fatal("approval request succeeded without audit insertion permission")
	}
	var createdApprovalExists bool
	if err := admin.pool.QueryRow(ctx, `select exists(select 1 from approvals where id=$1)`, newApprovalID).Scan(&createdApprovalExists); err != nil || createdApprovalExists {
		t.Fatalf("approval survived failed audit transaction: exists=%v err=%v", createdApprovalExists, err)
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insertion after approval consumption rollback check: %v", err)
	}
	newAgentName := "ci-audited-agent-" + suffix
	createdAgent, err := runtime.CreateAgentWithAudit(ctx, Agent{Name: newAgentName, Role: "worker", Model: "test"}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow", Result: "paused"})
	if err != nil {
		t.Fatalf("create audited agent: %v", err)
	}
	var createdAgentAuditExists bool
	if err := runtime.pool.QueryRow(ctx, `select exists(select 1 from audit_events where action='agent.created' and agent_id=$1)`, createdAgent.ID).Scan(&createdAgentAuditExists); err != nil || !createdAgentAuditExists {
		t.Fatalf("agent creation audit missing: exists=%v err=%v", createdAgentAuditExists, err)
	}
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insertion: %v", err)
	}
	rollbackAgentName := "ci-audit-rollback-" + suffix
	if _, err := runtime.CreateAgentWithAudit(ctx, Agent{Name: rollbackAgentName, Role: "worker", Model: "test"}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow", Result: "paused"}); err == nil {
		t.Fatal("agent creation succeeded without audit insertion permission")
	}
	var createdAgentExists bool
	if err := admin.pool.QueryRow(ctx, `select exists(select 1 from agents where name=$1)`, rollbackAgentName).Scan(&createdAgentExists); err != nil || createdAgentExists {
		t.Fatalf("agent survived failed audit transaction: exists=%v err=%v", createdAgentExists, err)
	}
	memoryID := "ci-audit-memory-" + suffix
	memory := MemoryRecord{ID: memoryID, Scope: "workspace", Category: "fact", Content: "test", Creator: "owner", Confidence: 1, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := runtime.PutMemoryWithAudit(ctx, memory, AuditEvent{Actor: "owner", Action: "memory.created", Decision: "allow", Resource: memoryID, Result: "stored"}); err == nil {
		t.Fatal("memory creation succeeded without audit insertion permission")
	}
	var createdMemoryExists bool
	if err := admin.pool.QueryRow(ctx, `select exists(select 1 from memory_records where id=$1)`, memoryID).Scan(&createdMemoryExists); err != nil || createdMemoryExists {
		t.Fatalf("memory survived failed audit transaction: exists=%v err=%v", createdMemoryExists, err)
	}
	runtime.PutMemory(memory)
	if err := runtime.Error(); err != nil {
		t.Fatalf("seed memory for delete rollback check: %v", err)
	}
	if deleted, deleteErr := runtime.DeleteMemoryWithAudit(ctx, memoryID, AuditEvent{Actor: "owner", Action: "memory.deleted", Decision: "allow", Resource: memoryID, Result: "deleted"}); deleteErr == nil || deleted {
		t.Fatalf("memory deletion without audit permission = %v, %v; want rollback", deleted, deleteErr)
	}
	var memoryAfterDeleteFailure bool
	if err := admin.pool.QueryRow(ctx, `select exists(select 1 from memory_records where id=$1)`, memoryID).Scan(&memoryAfterDeleteFailure); err != nil || !memoryAfterDeleteFailure {
		t.Fatalf("memory row was lost after failed audited deletion: exists=%v err=%v", memoryAfterDeleteFailure, err)
	}
	if err := runtime.PutSkillWithAudit(ctx, Skill{ID: "ci-audit-skill-" + suffix, Name: "test", SourceURL: "https://example.com", CommitSHA: "abc", ContentHash: "sha256:abc", SecurityStatus: "pending", CreatedAt: time.Now()}, AuditEvent{Actor: "owner", Action: "skill.registered", Decision: "allow", Resource: "ci-audit-skill-" + suffix, Result: "pending-security-review"}); err == nil {
		t.Fatal("skill creation succeeded without audit insertion permission")
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insertion after owner-mutation rollback checks: %v", err)
	}
	var createdSkillExists bool
	if err := admin.pool.QueryRow(ctx, `select exists(select 1 from skills where id=$1)`, "ci-audit-skill-"+suffix).Scan(&createdSkillExists); err != nil || createdSkillExists {
		t.Fatalf("skill survived failed audit transaction: exists=%v err=%v", createdSkillExists, err)
	}

	if _, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "must roll back", AgentID: "missing-agent"}); err == nil {
		t.Fatal("outbox task creation with invalid agent unexpectedly succeeded")
	}
	pending, err := runtime.PendingOutbox(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("failed task transaction left outbox rows: %#v, err=%v", pending, err)
	}
	queued, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "transactional task dispatch"})
	if err != nil {
		t.Fatalf("create task with outbox: %v", err)
	}
	pending, err = runtime.PendingOutbox(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].TaskID != queued.ID {
		t.Fatalf("task dispatch intent missing: %#v, err=%v", pending, err)
	}
	var auditExists bool
	if err := runtime.pool.QueryRow(ctx, `select exists(select 1 from audit_events where task_id=$1 and action='task.created')`, queued.ID).Scan(&auditExists); err != nil || !auditExists {
		t.Fatalf("task audit was not committed with creation: exists=%t err=%v", auditExists, err)
	}
	if err := runtime.MarkOutboxPublished(ctx, pending[0].ID, "1700000000000-0"); err != nil {
		t.Fatalf("mark outbox published: %v", err)
	}
	pending, err = runtime.PendingOutbox(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("published outbox event remained pending: %#v, err=%v", pending, err)
	}
	approvalID := "ci-concurrent-approval-" + suffix
	approval := ApprovalRequest{ID: approvalID, AgentID: "parent-orchestrator", TaskID: queued.ID, Tool: "test", Operation: "execute", Arguments: map[string]any{"once": true}, Resources: []string{"test-resource"}, Risk: "low", Preview: "integration fixture", ActionFingerprint: "fingerprint-" + suffix, PolicyVersion: 1, Status: "approved", ExpiresAt: time.Now().Add(time.Minute), CreatedAt: time.Now()}
	runtime.PutApproval(approval)
	if err := runtime.Error(); err != nil {
		t.Fatalf("insert concurrent approval fixture: %v", err)
	}
	start := make(chan struct{})
	consumed := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			consumed <- runtime.ConsumeApproval(approvalID, approval.ActionFingerprint, time.Now())
		}()
	}
	close(start)
	first, second := <-consumed, <-consumed
	if (first == nil) == (second == nil) {
		t.Fatalf("concurrent approval consumption results = %v, %v; exactly one must succeed", first, second)
	}
	evidenceRegistry, err := evidence.NewPersistentRegistry(ctx, runtime)
	if err != nil {
		t.Fatalf("load persistent evidence: %v", err)
	}
	source, err := evidenceRegistry.AddAuditedContext(ctx, evidence.Source{Query: "integration query", URL: "https://example.com/research", Provider: "test", Title: "Research", Passage: "Durable passages support later citation checks."}, evidence.AuditEvent{Actor: "owner", Action: "evidence.added", Decision: "allow", Result: "stored"})
	if err != nil {
		t.Fatalf("persist audited evidence source: %v", err)
	}
	var creationAuditExists bool
	if err := runtime.pool.QueryRow(ctx, `select exists(select 1 from audit_events where action='evidence.added' and resource=$1)`, source.ID).Scan(&creationAuditExists); err != nil || !creationAuditExists {
		t.Fatalf("audited evidence creation missing event: exists=%v err=%v", creationAuditExists, err)
	}
	reloadedEvidence, err := evidence.NewPersistentRegistry(ctx, runtime)
	if err != nil || !reloadedEvidence.VerifyClaim(source.ID, "later citation checks") {
		t.Fatalf("evidence did not survive registry reload: err=%v", err)
	}
	workerSource, err := reloadedEvidence.AddContext(ctx, evidence.Source{Query: "worker query", URL: "https://example.com/worker", Provider: "test", Passage: "Created by a separate worker process."})
	if err != nil {
		t.Fatalf("persist worker evidence: %v", err)
	}
	if !evidenceRegistry.VerifyClaim(workerSource.ID, "separate worker process") {
		t.Fatal("API-side registry did not observe evidence written by the worker registry")
	}
	if deleted, deleteErr := runtime.DeleteEvidenceSourceWithAudit(ctx, workerSource.ID, AuditEvent{Actor: "owner", Action: "evidence.deleted", Decision: "allow", Resource: workerSource.ID, Result: "deleted"}); deleteErr != nil || !deleted {
		t.Fatalf("runtime audited evidence deletion = %v, %v", deleted, deleteErr)
	}
	if evidenceRegistry.VerifyClaim(workerSource.ID, "separate worker process") {
		t.Fatal("API-side registry still observed deleted worker evidence")
	}
	var deletionAuditExists bool
	if err := runtime.pool.QueryRow(ctx, `select exists(select 1 from audit_events where action='evidence.deleted' and resource=$1)`, workerSource.ID).Scan(&deletionAuditExists); err != nil || !deletionAuditExists {
		t.Fatalf("audited evidence deletion missing event: exists=%v err=%v", deletionAuditExists, err)
	}
	rollbackSource, err := reloadedEvidence.AddContext(ctx, evidence.Source{Query: "rollback query", URL: "https://example.com/rollback", Provider: "test", Passage: "This source must survive an audit-write failure."})
	if err != nil {
		t.Fatalf("persist rollback fixture: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.pool.Exec(context.Background(), `grant insert on audit_events to kavachflow_runtime`)
	})
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insertion for add rollback check: %v", err)
	}
	if _, err := reloadedEvidence.AddAuditedContext(ctx, evidence.Source{URL: "https://example.com/add-rollback", Passage: "This source must not survive an audit-write failure."}, evidence.AuditEvent{Actor: "owner", Action: "evidence.added", Decision: "allow", Result: "stored"}); err == nil {
		t.Fatal("audited evidence creation succeeded without audit insertion permission")
	}
	var rolledBackAddExists bool
	if err := admin.pool.QueryRow(ctx, `select exists(select 1 from evidence_sources where url='https://example.com/add-rollback')`).Scan(&rolledBackAddExists); err != nil || rolledBackAddExists {
		t.Fatalf("evidence row survived failed audit transaction: exists=%v err=%v", rolledBackAddExists, err)
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insertion after add rollback check: %v", err)
	}
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insertion for delete rollback check: %v", err)
	}
	deleted, deleteErr := runtime.DeleteEvidenceSourceWithAudit(ctx, rollbackSource.ID, AuditEvent{Actor: "owner", Action: "evidence.deleted", Decision: "allow", Resource: rollbackSource.ID, Result: "deleted"})
	if deleteErr == nil || deleted {
		t.Fatalf("evidence deletion without audit permission = deleted %v, err %v; want transaction failure", deleted, deleteErr)
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insertion after rollback check: %v", err)
	}
	if !evidenceRegistry.VerifyClaim(rollbackSource.ID, "survive an audit-write failure") {
		t.Fatal("evidence row was deleted even though its audit write failed")
	}

	task := runtime.CreateTask(Task{Objective: "exercise transactional result persistence"})
	if err := runtime.Error(); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if !runtime.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("runtime role failed to claim task: %v", runtime.Error())
	}
	collision := MemoryRecord{ID: "ci-existing-memory-" + suffix, Scope: "task-private", Category: "test", Content: "existing", Creator: "test", SourceTask: task.ID, Confidence: 0.5, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	runtime.PutMemory(collision)
	if err := runtime.Error(); err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	if err := runtime.CompleteTaskWithMemory(task.ID, collision); err == nil {
		t.Fatal("duplicate memory ID should fail result transaction")
	}
	if current, ok := runtime.GetTask(task.ID); !ok || current.Status != "running" {
		t.Fatalf("failed result transaction changed task state: %+v, found=%t", current, ok)
	}
	result := collision
	result.ID = "ci-task-output-" + suffix
	result.Content = "verified transaction output"
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insertion for task result rollback: %v", err)
	}
	rollbackResult := result
	rollbackResult.ID += "-audit-rollback"
	auditWriteErr := runtime.CompleteTaskWithMemoryAndAudit(ctx, task.ID, rollbackResult, AuditEvent{Actor: "worker", TaskID: task.ID, Action: "task.agent_output", Decision: "allow", Result: "stored"})
	if auditWriteErr == nil {
		t.Fatal("task completion succeeded without audit insertion permission")
	}
	if current, ok := runtime.GetTask(task.ID); !ok || current.Status != "running" {
		t.Fatalf("task state survived failed result audit transaction: %+v, found=%t", current, ok)
	}
	for _, memory := range runtime.Memory() {
		if memory.ID == rollbackResult.ID {
			t.Fatal("task result survived failed audit transaction")
		}
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insertion after task result rollback: %v", err)
	}
	if err := runtime.CompleteTaskWithMemoryAndAudit(ctx, task.ID, result, AuditEvent{Actor: "worker", TaskID: task.ID, Action: "task.agent_output", Decision: "allow", Result: "stored"}); err != nil {
		t.Fatalf("complete task transaction: %v", err)
	}
	if current, ok := runtime.GetTask(task.ID); !ok || current.Status != "awaiting_verification" {
		t.Fatalf("task completion status = %+v, found=%t", current, ok)
	}
	child, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "must wait for verified parent", AgentID: "parent-orchestrator", Dependencies: []string{task.ID}})
	if err != nil {
		t.Fatalf("create dependent task: %v", err)
	}
	if ready, err := runtime.TaskDependenciesSatisfied(ctx, child.ID); err != nil || ready {
		t.Fatalf("dependency readiness while parent awaits verification = %v err=%v", ready, err)
	}
	if runtime.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("PostgreSQL allowed child claim before parent verification")
	}
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insertion for verification rollback: %v", err)
	}
	verifyErr := runtime.VerifyTaskWithAudit(ctx, task.ID, "accept", "this audit must fail", AuditEvent{Actor: "owner", TaskID: task.ID, Action: "task.verified"})
	if verifyErr == nil {
		t.Fatal("task verification succeeded without audit insertion permission")
	}
	if current, ok := runtime.GetTask(task.ID); !ok || current.Status != "awaiting_verification" {
		t.Fatalf("failed verification audit changed task state: %+v found=%t", current, ok)
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insertion after verification rollback: %v", err)
	}
	if err := runtime.VerifyTaskWithAudit(ctx, task.ID, "accept", "owner reviewed output", AuditEvent{Actor: "owner", TaskID: task.ID, Action: "task.verified"}); err != nil {
		t.Fatalf("accept verified task: %v", err)
	}
	if ready, err := runtime.TaskDependenciesSatisfied(ctx, child.ID); err != nil || !ready {
		t.Fatalf("dependency readiness after owner acceptance = %v err=%v", ready, err)
	}
	if !runtime.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("PostgreSQL did not unblock child after owner accepted parent")
	}

	testPostgresEvidenceRetention(t, ctx, admin, runtime, suffix)

	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT USAGE ON SCHEMA public TO %s", pgx.Identifier{untrustedName}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT SELECT ON agents TO %s", pgx.Identifier{untrustedName}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	untrustedURL := withLogin(t, adminURL, untrustedName, "ci-test-only")
	untrusted, err := NewPostgresStore(ctx, untrustedURL)
	if err != nil {
		t.Fatal(err)
	}
	defer untrusted.Close()
	if err := untrusted.ValidateRuntimeRole(ctx); err == nil {
		t.Fatal("untrusted role unexpectedly passed runtime-role validation")
	}
	if _, err := untrusted.pool.Exec(ctx, "SELECT set_config('kavachflow.role', 'control_plane', false)"); err != nil {
		t.Fatalf("setting arbitrary custom GUC: %v", err)
	}
	var visible int
	if err := untrusted.pool.QueryRow(ctx, "SELECT count(*) FROM agents").Scan(&visible); err != nil {
		t.Fatal(err)
	}
	if visible != 0 {
		t.Fatalf("untrusted login saw %d rows after spoofing the old GUC", visible)
	}
}

func withLogin(t *testing.T, databaseURL, username, password string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(username, password)
	return parsed.String()
}
