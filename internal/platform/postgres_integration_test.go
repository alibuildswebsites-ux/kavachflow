//go:build integration

package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/session/database"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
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
	setOnlyMigratorName := "kavachflow_ci_setmig_" + suffix
	inheritedMigratorName := "kavachflow_ci_inhmig_" + suffix
	inertMigratorName := "kavachflow_ci_inertmig_" + suffix
	untrustedName := "kavachflow_ci_untrusted_" + suffix
	for _, name := range []string{migratorName, runtimeName, setOnlyMigratorName, inheritedMigratorName, inertMigratorName, untrustedName} {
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
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT kavachflow_runtime TO %s WITH INHERIT TRUE, SET TRUE", pgx.Identifier{setOnlyMigratorName}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT kavachflow_migrator TO %s WITH INHERIT FALSE, SET TRUE", pgx.Identifier{setOnlyMigratorName}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT kavachflow_runtime TO %s WITH INHERIT TRUE, SET TRUE", pgx.Identifier{inheritedMigratorName}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT kavachflow_migrator TO %s WITH INHERIT TRUE, SET FALSE", pgx.Identifier{inheritedMigratorName}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT kavachflow_runtime TO %s WITH INHERIT TRUE, SET TRUE", pgx.Identifier{inertMigratorName}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf("GRANT kavachflow_migrator TO %s WITH INHERIT FALSE, SET FALSE", pgx.Identifier{inertMigratorName}.Sanitize())); err != nil {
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
	adkDB, err := gorm.Open(postgres.Open(withLogin(t, adminURL, runtimeName, "ci-test-only")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open ADK session DB as runtime role: %v", err)
	}
	adkSQLDB, err := adkDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer adkSQLDB.Close()
	adkSessions, err := database.NewSessionServiceFromDB(adkDB)
	if err != nil {
		t.Fatal(err)
	}
	createdSession, err := adkSessions.Create(ctx, &session.CreateRequest{AppName: "integration-app", UserID: "integration-agent", SessionID: "integration-session", State: map[string]any{"probe": "runtime-write"}})
	if err != nil {
		t.Fatalf("create durable ADK session without runtime migration privileges: %v", err)
	}
	event := session.NewEvent(ctx, "integration-invocation")
	event.Author = "integration-agent"
	if err := adkSessions.AppendEvent(ctx, createdSession.Session, event); err != nil {
		t.Fatalf("append durable ADK session event as runtime role: %v", err)
	}
	loadedSession, err := adkSessions.Get(ctx, &session.GetRequest{AppName: "integration-app", UserID: "integration-agent", SessionID: createdSession.Session.ID()})
	if err != nil || loadedSession.Session == nil || loadedSession.Session.Events().Len() != 1 {
		t.Fatalf("load durable ADK session: response=%+v err=%v", loadedSession, err)
	}
	rollbackTable := "ci_migration_rollback_" + suffix
	rollbackName := pgx.Identifier{rollbackTable}.Sanitize()
	if _, err := admin.pool.Exec(ctx, "DROP TABLE IF EXISTS "+rollbackName); err != nil {
		t.Fatalf("clean migration atomicity fixture: %v", err)
	}
	rollbackSQL := fmt.Sprintf("CREATE TABLE %s (id integer PRIMARY KEY); INSERT INTO %s VALUES (1); SELECT 1/0;", rollbackName, rollbackName)
	if err := admin.ApplySQL(ctx, rollbackSQL); err == nil {
		t.Fatal("deliberately failing migration script unexpectedly succeeded")
	}
	var rollbackTableExists bool
	if err := admin.pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", "public."+rollbackTable).Scan(&rollbackTableExists); err != nil || rollbackTableExists {
		t.Fatalf("failed multi-statement migration left partial DDL: exists=%v err=%v", rollbackTableExists, err)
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
	var canUpdateArtifactStatus, canUpdateArtifactName, canDeleteArtifacts bool
	if err := admin.pool.QueryRow(ctx, `select has_column_privilege('kavachflow_runtime','sandbox_artifacts','status','UPDATE'),has_column_privilege('kavachflow_runtime','sandbox_artifacts','name','UPDATE'),has_table_privilege('kavachflow_runtime','sandbox_artifacts','DELETE')`).Scan(&canUpdateArtifactStatus, &canUpdateArtifactName, &canDeleteArtifacts); err != nil {
		t.Fatalf("inspect artifact lifecycle privileges: %v", err)
	}
	if !canUpdateArtifactStatus || canUpdateArtifactName || canDeleteArtifacts {
		t.Fatalf("runtime artifact lifecycle privileges are too broad/narrow: status=%v name=%v delete=%v", canUpdateArtifactStatus, canUpdateArtifactName, canDeleteArtifacts)
	}
	setOnlyMigratorURL := withLogin(t, adminURL, setOnlyMigratorName, "ci-test-only")
	setOnlyMigrator, err := NewPostgresStore(ctx, setOnlyMigratorURL)
	if err != nil {
		t.Fatal(err)
	}
	defer setOnlyMigrator.Close()
	var inheritedMigratorPrivileges, canSetMigratorRole, isMigratorMember bool
	if err := setOnlyMigrator.pool.QueryRow(ctx, `
		select pg_has_role(current_user, 'kavachflow_migrator', 'USAGE'),
		       pg_has_role(current_user, 'kavachflow_migrator', 'SET'),
		       pg_has_role(current_user, 'kavachflow_migrator', 'MEMBER')
	`).Scan(&inheritedMigratorPrivileges, &canSetMigratorRole, &isMigratorMember); err != nil {
		t.Fatal(err)
	}
	if inheritedMigratorPrivileges || !canSetMigratorRole || !isMigratorMember {
		t.Fatalf("SET-only migrator fixture does not represent intended privilege edge: USAGE=%v SET=%v MEMBER=%v", inheritedMigratorPrivileges, canSetMigratorRole, isMigratorMember)
	}
	if _, err := setOnlyMigrator.pool.Exec(ctx, "SET ROLE kavachflow_migrator"); err != nil {
		t.Fatalf("SET-only login could not assume migrator role: %v", err)
	}
	if _, err := setOnlyMigrator.pool.Exec(ctx, "RESET ROLE"); err != nil {
		t.Fatalf("reset SET-only migrator fixture role: %v", err)
	}
	if err := setOnlyMigrator.ValidateRuntimeRole(ctx); err == nil {
		t.Fatal("runtime login with SET ROLE access to kavachflow_migrator unexpectedly passed validation")
	}
	inheritedMigratorURL := withLogin(t, adminURL, inheritedMigratorName, "ci-test-only")
	inheritedMigrator, err := NewPostgresStore(ctx, inheritedMigratorURL)
	if err != nil {
		t.Fatal(err)
	}
	defer inheritedMigrator.Close()
	if err := inheritedMigrator.pool.QueryRow(ctx, `
		select pg_has_role(current_user, 'kavachflow_migrator', 'USAGE'),
		       pg_has_role(current_user, 'kavachflow_migrator', 'SET')
	`).Scan(&inheritedMigratorPrivileges, &canSetMigratorRole); err != nil {
		t.Fatal(err)
	}
	if !inheritedMigratorPrivileges || canSetMigratorRole {
		t.Fatalf("inherited-only migrator fixture has unexpected capabilities: USAGE=%v SET=%v", inheritedMigratorPrivileges, canSetMigratorRole)
	}
	if _, err := inheritedMigrator.pool.Exec(ctx, "SET ROLE kavachflow_migrator"); err == nil {
		t.Fatal("INHERIT-only login unexpectedly assumed kavachflow_migrator")
	}
	if err := inheritedMigrator.ValidateRuntimeRole(ctx); err == nil {
		t.Fatal("runtime login with inherited kavachflow_migrator privileges unexpectedly passed validation")
	}
	inertMigratorURL := withLogin(t, adminURL, inertMigratorName, "ci-test-only")
	inertMigrator, err := NewPostgresStore(ctx, inertMigratorURL)
	if err != nil {
		t.Fatal(err)
	}
	defer inertMigrator.Close()
	if err := inertMigrator.pool.QueryRow(ctx, `
		select pg_has_role(current_user, 'kavachflow_migrator', 'USAGE'),
		       pg_has_role(current_user, 'kavachflow_migrator', 'SET'),
		       pg_has_role(current_user, 'kavachflow_migrator', 'MEMBER')
	`).Scan(&inheritedMigratorPrivileges, &canSetMigratorRole, &isMigratorMember); err != nil {
		t.Fatal(err)
	}
	if inheritedMigratorPrivileges || canSetMigratorRole || !isMigratorMember {
		t.Fatalf("non-privileged migrator membership fixture has unexpected capabilities: USAGE=%v SET=%v MEMBER=%v", inheritedMigratorPrivileges, canSetMigratorRole, isMigratorMember)
	}
	if _, err := inertMigrator.pool.Exec(ctx, "SET ROLE kavachflow_migrator"); err == nil {
		t.Fatal("membership with SET FALSE unexpectedly assumed kavachflow_migrator")
	}
	if err := inertMigrator.ValidateRuntimeRole(ctx); err != nil {
		t.Fatalf("runtime role with no inherited or assumable migrator privileges was rejected: %v", err)
	}
	testPostgresUpgradeFromPre010(t, ctx, admin, adminURL, migratorURL, runtimeURL, runtimeName, suffix)
	for _, table := range []string{"agent_messages", "file_claims", "merge_proposals"} {
		var originalOwner string
		if err := admin.pool.QueryRow(ctx, `select pg_get_userbyid(relowner) from pg_class where oid=to_regclass($1)`, "public."+table).Scan(&originalOwner); err != nil {
			t.Fatalf("inspect %s owner: %v", table, err)
		}
		if _, err := admin.pool.Exec(ctx, fmt.Sprintf("alter table public.%s owner to %s", pgx.Identifier{table}.Sanitize(), pgx.Identifier{runtimeName}.Sanitize())); err != nil {
			t.Fatalf("make runtime login owner of %s for validator regression: %v", table, err)
		}
		ownershipErr := runtime.ValidateRuntimeRole(ctx)
		if _, err := admin.pool.Exec(ctx, fmt.Sprintf("alter table public.%s owner to %s", pgx.Identifier{table}.Sanitize(), pgx.Identifier{originalOwner}.Sanitize())); err != nil {
			t.Fatalf("restore %s owner after validator regression: %v", table, err)
		}
		if ownershipErr == nil {
			t.Errorf("runtime role passed validation while owning protected table %s", table)
		}
		if err := runtime.ValidateRuntimeRole(ctx); err != nil {
			t.Fatalf("runtime role rejected after restoring %s owner: %v", table, err)
		}
	}
	workerProfile, err := runtime.CreateAgentWithAudit(ctx, Agent{Name: "ci-worker-scope-" + suffix, Role: "worker", Model: "gemini-3.5-flash-lite", MemoryScopes: []string{"project"}}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow"})
	if err != nil {
		t.Fatalf("create worker profile with required result scope: %v", err)
	}
	if !contains(workerProfile.MemoryScopes, "task-private") || !contains(workerProfile.MemoryScopes, "project") {
		t.Fatalf("worker memory scopes = %#v; task-private and requested project expected", workerProfile.MemoryScopes)
	}
	if err := runtime.SchemaReady(ctx); err != nil {
		t.Fatalf("runtime role cannot inspect schema readiness: %v", err)
	}
	if _, err := admin.pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version='008-evidence-retention'`); err != nil {
		t.Fatalf("remove migration marker for readiness regression: %v", err)
	}
	if err := runtime.SchemaReady(ctx); err == nil {
		t.Fatal("schema readiness passed without migration 008's runtime row-lock privilege marker")
	}
	if _, err := admin.pool.Exec(ctx, `INSERT INTO schema_migrations(version) VALUES ('008-evidence-retention')`); err != nil {
		t.Fatalf("restore migration marker after readiness regression: %v", err)
	}
	if err := runtime.SchemaReady(ctx); err != nil {
		t.Fatalf("runtime role schema readiness failed after restoring migration marker: %v", err)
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
	createdAgent, err := runtime.CreateAgentWithAudit(ctx, Agent{Name: newAgentName, Role: "worker", Model: "test", Instructions: "Cite primary sources.", MaxLLMCalls: 5}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow", Result: "paused"})
	if err != nil {
		t.Fatalf("create audited agent: %v", err)
	}
	var createdAgentAuditExists bool
	if err := runtime.pool.QueryRow(ctx, `select exists(select 1 from audit_events where action='agent.created' and agent_id=$1)`, createdAgent.ID).Scan(&createdAgentAuditExists); err != nil || !createdAgentAuditExists {
		t.Fatalf("agent creation audit missing: exists=%v err=%v", createdAgentAuditExists, err)
	}
	if current, ok := runtime.GetAgent(createdAgent.ID); !ok || current.Status != "paused" || current.Instructions != "Cite primary sources." || current.MaxLLMCalls != 5 {
		t.Fatalf("new worker status = %+v found=%t, want paused", current, ok)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, createdAgent.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
		t.Fatalf("activate worker: %v", err)
	}
	if current, ok := runtime.GetAgent(createdAgent.ID); !ok || current.Status != "active" {
		t.Fatalf("activated worker status = %+v found=%t", current, ok)
	}
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insertion for worker pause rollback: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, createdAgent.ID, "paused", AuditEvent{Actor: "owner", Action: "agent.paused"}); err == nil {
		t.Fatal("worker pause succeeded without an audit insert")
	}
	if current, ok := runtime.GetAgent(createdAgent.ID); !ok || current.Status != "active" {
		t.Fatalf("worker pause survived failed audit transaction: %+v found=%t", current, ok)
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insertion after worker pause rollback: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, createdAgent.ID, "paused", AuditEvent{Actor: "owner", Action: "agent.paused"}); err != nil {
		t.Fatalf("pause worker after restore: %v", err)
	}
	if current, ok := runtime.GetAgent(createdAgent.ID); !ok || current.Status != "paused" {
		t.Fatalf("new worker status = %+v found=%t, want paused", current, ok)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, createdAgent.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
		t.Fatalf("activate worker: %v", err)
	}
	if current, ok := runtime.GetAgent(createdAgent.ID); !ok || current.Status != "active" {
		t.Fatalf("activated worker status = %+v found=%t", current, ok)
	}
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insertion for worker pause rollback: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, createdAgent.ID, "paused", AuditEvent{Actor: "owner", Action: "agent.paused"}); err == nil {
		t.Fatal("worker pause succeeded without an audit insert")
	}
	if current, ok := runtime.GetAgent(createdAgent.ID); !ok || current.Status != "active" {
		t.Fatalf("worker pause survived failed audit transaction: %+v found=%t", current, ok)
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insertion after worker pause rollback: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, createdAgent.ID, "paused", AuditEvent{Actor: "owner", Action: "agent.paused"}); err != nil {
		t.Fatalf("pause worker after restore: %v", err)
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

	// Verify persisted signed delegation, child result acceptance and atomic parent resume under the restricted runtime role.
	delegatedWorker, err := runtime.CreateAgentWithAudit(ctx, Agent{
		Name: "ci-delegated-worker-" + suffix, Role: "worker", Model: "gemini-3.5-flash-lite",
		Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"},
	}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow", Result: "paused"})
	if err != nil {
		t.Fatalf("create delegated worker: %v", err)
	}
	delegatedWorker, err = runtime.UpdateAgentProfileWithAudit(ctx, delegatedWorker.ID, delegatedWorker.ProfileVersion, delegatedWorker.Model, "Use verified primary sources", 12, AuditEvent{Actor: "owner"})
	if err != nil || delegatedWorker.ProfileVersion != 2 || delegatedWorker.Instructions != "Use verified primary sources" || delegatedWorker.MaxLLMCalls != 12 {
		t.Fatalf("update persisted worker profile=%+v err=%v", delegatedWorker, err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, delegatedWorker.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
		t.Fatalf("activate delegated worker: %v", err)
	}
	parentTask, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "coordinate child research", AgentID: "parent-orchestrator"})
	if err != nil {
		t.Fatalf("create delegation parent task: %v", err)
	}
	if !runtime.ClaimTask(parentTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim delegation parent task")
	}
	childID := NewTaskID()
	manifest := SignedAgentManifest{KeyID: "ci-ed25519-test-key", Signature: make([]byte, 64), Manifest: AgentManifest{
		Version: 1, TaskID: childID, ParentTaskID: parentTask.ID, AgentID: delegatedWorker.ID, IssuerAgentID: "parent-orchestrator",
		AllowedTools: []string{"search_web"}, MemoryScopes: []string{"task-private"}, Model: delegatedWorker.Model, ProfileVersion: delegatedWorker.ProfileVersion, MaxLLMCalls: 4, ExpiresAt: time.Now().Add(30 * time.Minute), Nonce: "0123456789abcdef0123456789abcdef0123456789abcdef",
	}}
	delegatedTask, err := runtime.CreateDelegatedTaskWithOutbox(ctx, Task{ID: childID, Objective: "research primary sources", AgentID: delegatedWorker.ID, ParentTaskID: parentTask.ID, Depth: 1, Acceptance: []string{"include sources"}}, manifest, AuditEvent{Actor: "parent-orchestrator", TaskID: childID, Action: "task.delegated"})
	if err != nil {
		t.Fatalf("persist signed delegated task: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, delegatedWorker.ID, "paused", AuditEvent{Actor: "owner", Action: "agent.paused"}); err != nil {
		t.Fatalf("pause worker for profile conflict check: %v", err)
	}
	if _, err := runtime.UpdateAgentProfileWithAudit(ctx, delegatedWorker.ID, delegatedWorker.ProfileVersion, delegatedWorker.Model, "must not replace queued work profile", 8, AuditEvent{Actor: "owner"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("profile update with queued task error=%v, want conflict", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, delegatedWorker.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
		t.Fatalf("reactivate worker after profile conflict check: %v", err)
	}
	loadedManifest, found, err := runtime.GetAgentManifest(ctx, childID)
	if err != nil || !found {
		t.Fatalf("load child manifest found=%v err=%v", found, err)
	}
	if loadedManifest.KeyID != manifest.KeyID || len(loadedManifest.Signature) != 64 || loadedManifest.Manifest.TaskID != childID {
		t.Fatalf("persisted signed manifest fields are incomplete: %+v", loadedManifest)
	}
	children, err := runtime.ChildTasks(ctx, parentTask.ID)
	if err != nil || len(children) != 1 || children[0].ID != delegatedTask.ID {
		t.Fatalf("persisted children=%+v err=%v", children, err)
	}
	parentOutput := MemoryRecord{ID: "ci-parent-plan-" + suffix, Scope: "task-private", Category: "agent-output", Content: "delegate and later aggregate", Creator: "parent-orchestrator", SourceTask: parentTask.ID, Confidence: 0.5, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := runtime.CompleteTaskWithMemoryAndAuditStatus(ctx, parentTask.ID, parentOutput, AuditEvent{Actor: "parent-orchestrator", TaskID: parentTask.ID, Action: "task.agent_output"}, "awaiting_children"); err != nil {
		t.Fatalf("persist parent waiting-for-child result: %v", err)
	}
	if !runtime.ClaimTask(childID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim delegated child task")
	}
	childOutput := MemoryRecord{ID: "ci-child-result-" + suffix, Scope: "task-private", Category: "agent-output", Content: "source-backed child research", Creator: delegatedWorker.ID, SourceTask: childID, Confidence: 0.7, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := runtime.CompleteTaskWithMemoryAndAudit(ctx, childID, childOutput, AuditEvent{Actor: delegatedWorker.ID, TaskID: childID, Action: "task.agent_output"}); err != nil {
		t.Fatalf("persist delegated child output: %v", err)
	}
	if err := runtime.VerifyTaskWithAudit(ctx, childID, "accept", "child report checked", AuditEvent{Actor: "owner", TaskID: childID, Action: "task.verified"}); err != nil {
		t.Fatalf("owner accepts child result: %v", err)
	}
	if resumed, ok := runtime.GetTask(parentTask.ID); !ok || resumed.Status != "queued" {
		t.Fatalf("parent status after final child acceptance=%+v found=%v", resumed, ok)
	}
	resumeEvents, err := runtime.PendingOutbox(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	var parentResumeFound bool
	for _, outboxEvent := range resumeEvents {
		if outboxEvent.Type == "task.resume" && outboxEvent.TaskID == parentTask.ID {
			parentResumeFound = true
		}
	}
	if !parentResumeFound {
		t.Fatalf("parent resume intent missing from outbox: %+v", resumeEvents)
	}
	testPostgresDelegationBoundsAndConcurrentResume(t, ctx, admin, runtime, suffix)
	testPostgresAgentMessageHandoff(t, ctx, runtime, suffix)
	testPostgresVerifierRetry(t, ctx, admin, runtime, suffix)
	testPostgresSandboxArtifactInventory(t, ctx, admin, runtime, suffix)
	testPostgresOrphanArtifactReconciliation(t, ctx, admin, runtime, suffix)
	testPostgresTaskWorktreeOwnership(t, ctx, admin, runtime, suffix)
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
	taskListProbe, err := runtime.CreateTaskWithOutbox(ctx, Task{
		Objective:  "postgres task-list scanner regression " + suffix,
		Workspace:  "ci-task-list-" + suffix,
		Acceptance: []string{"task is returned by Tasks", "all selected task columns are scanned"},
	})
	if err != nil {
		t.Fatalf("create PostgreSQL task-list regression fixture: %v", err)
	}
	var taskListProbeFound bool
	for _, listed := range runtime.Tasks() {
		if listed.ID != taskListProbe.ID {
			continue
		}
		taskListProbeFound = true
		if listed.Objective != taskListProbe.Objective || listed.Status != "queued" || listed.Workspace != taskListProbe.Workspace || listed.Depth != 0 || listed.ParentTaskID != "" {
			t.Fatalf("listed task metadata mismatch: got %#v; want %#v", listed, taskListProbe)
		}
		if len(listed.Acceptance) != 2 || listed.Acceptance[0] != "task is returned by Tasks" || listed.Acceptance[1] != "all selected task columns are scanned" {
			t.Fatalf("listed task acceptance criteria mismatch: %#v", listed.Acceptance)
		}
		if listed.CreatedAt.IsZero() || listed.UpdatedAt.IsZero() {
			t.Fatalf("listed task timestamps were not populated: created=%v updated=%v", listed.CreatedAt, listed.UpdatedAt)
		}
	}
	if !taskListProbeFound {
		t.Fatalf("created task %s was not returned by PostgreSQL Tasks()", taskListProbe.ID)
	}

	conversationWorkerA, err := runtime.CreateAgentWithAudit(ctx, Agent{Name: "conversation worker A " + suffix, Role: "worker", Model: "test-model"}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow"})
	if err != nil {
		t.Fatalf("create conversation worker A: %v", err)
	}
	conversationWorkerB, err := runtime.CreateAgentWithAudit(ctx, Agent{Name: "conversation worker B " + suffix, Role: "worker", Model: "test-model"}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow"})
	if err != nil {
		t.Fatalf("create conversation worker B: %v", err)
	}
	for _, workerAgent := range []Agent{conversationWorkerA, conversationWorkerB} {
		if err := runtime.SetAgentStatusWithAudit(ctx, workerAgent.ID, "active", AuditEvent{Actor: "owner", Action: "agent.status.changed", Decision: "allow"}); err != nil {
			t.Fatalf("activate conversation worker: %v", err)
		}
	}
	conversationRoot, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "conversation snapshot root " + suffix})
	if err != nil {
		t.Fatalf("create conversation root: %v", err)
	}
	conversationChildA, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "conversation child A " + suffix, ParentTaskID: conversationRoot.ID, AgentID: conversationWorkerA.ID, Depth: 1})
	if err != nil {
		t.Fatalf("create conversation child A: %v", err)
	}
	conversationChildB, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "conversation child B " + suffix, ParentTaskID: conversationRoot.ID, AgentID: conversationWorkerB.ID, Depth: 1})
	if err != nil {
		t.Fatalf("create conversation child B: %v", err)
	}
	for _, child := range []Task{conversationChildA, conversationChildB} {
		if !runtime.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
			t.Fatalf("claim conversation child %s", child.ID)
		}
	}
	conversationOutside, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "unrelated conversation " + suffix})
	if err != nil {
		t.Fatalf("create unrelated conversation: %v", err)
	}
	tree, err := runtime.TaskTree(ctx, conversationRoot.ID, 10)
	if err != nil || len(tree) != 3 || tree[0].ID != conversationRoot.ID || tree[1].ID != conversationChildA.ID || tree[2].ID != conversationChildB.ID {
		t.Fatalf("PostgreSQL task tree = %+v err=%v", tree, err)
	}
	if _, err := runtime.TaskTree(ctx, conversationChildA.ID, 10); err == nil {
		t.Fatal("PostgreSQL task tree accepted a non-root task")
	}
	requestContent := "Please validate the primary source dates."
	requestDigest := sha256.Sum256([]byte(requestContent))
	requestMessage := AgentMessage{ID: NewTaskID(), TaskID: conversationChildA.ID, SenderAgentID: conversationWorkerA.ID, RecipientAgentID: conversationWorkerB.ID, Nonce: NewTaskID() + NewTaskID(), KeyID: "integration-key", Kind: "coordination", Content: requestContent, ContentHash: fmt.Sprintf("%x", requestDigest), Signature: make([]byte, 64), CreatedAt: time.Now().UTC()}
	if err := runtime.CreateAgentMessageWithAudit(ctx, requestMessage, AuditEvent{}); err != nil {
		t.Fatalf("persist PostgreSQL conversation request: %v", err)
	}
	replyContent := "Both dates match the official source records."
	replyDigest := sha256.Sum256([]byte(replyContent))
	replyMessage := AgentMessage{ID: NewTaskID(), TaskID: conversationChildB.ID, SenderAgentID: conversationWorkerB.ID, RecipientAgentID: conversationWorkerA.ID, Nonce: NewTaskID() + NewTaskID(), KeyID: "integration-key", Kind: "coordination", Content: replyContent, ContentHash: fmt.Sprintf("%x", replyDigest), Signature: make([]byte, 64), CreatedAt: time.Now().UTC().Add(time.Second)}
	if err := runtime.CreateAgentMessageWithAudit(ctx, replyMessage, AuditEvent{}); err != nil {
		t.Fatalf("persist PostgreSQL conversation reply: %v", err)
	}
	treeMessages, err := runtime.ListAgentMessagesForTaskTree(ctx, conversationRoot.ID, 10)
	if err != nil || len(treeMessages) != 2 || treeMessages[0].ID != requestMessage.ID || treeMessages[1].ID != replyMessage.ID {
		t.Fatalf("PostgreSQL conversation messages = %+v err=%v", treeMessages, err)
	}
	if _, err := runtime.ListAgentMessagesForTaskTree(ctx, conversationChildA.ID, 10); err == nil {
		t.Fatal("PostgreSQL message transcript accepted a non-root task")
	}
	if _, err := runtime.ListAgentMessagesForTaskTree(ctx, conversationOutside.ID, 10); err != nil {
		t.Fatalf("empty unrelated root messages: %v", err)
	}
	if err := runtime.AppendAuditContext(ctx, AuditEvent{Actor: "parent-orchestrator", AgentID: "parent-orchestrator", TaskID: conversationRoot.ID, Action: "execution.lease.created", Decision: "allow", Result: "started"}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.AppendAuditContext(ctx, AuditEvent{Actor: conversationWorkerA.ID, AgentID: conversationWorkerA.ID, TaskID: conversationChildA.ID, Action: "skill.discovery.completed", Decision: "allow", Result: "candidate summary"}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.AppendAuditContext(ctx, AuditEvent{Actor: conversationWorkerA.ID, AgentID: conversationWorkerA.ID, TaskID: conversationChildA.ID, Action: "skill.installed", Decision: "allow", Result: "pinned commit"}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.AppendAuditContext(ctx, AuditEvent{Actor: "owner", TaskID: taskListProbe.ID, Action: "task.created", Decision: "allow", Result: "unrelated"}); err != nil {
		t.Fatal(err)
	}
	treeEvents, err := runtime.AuditEventsForTaskTree(ctx, conversationRoot.ID, 20)
	if err != nil {
		t.Fatalf("PostgreSQL conversation audit query: %v", err)
	}
	var sawRootStart, sawDiscovery, sawInstall, sawRequest, sawReply bool
	for _, event := range treeEvents {
		if event.TaskID == taskListProbe.ID {
			t.Fatalf("PostgreSQL conversation leaked unrelated event: %+v", event)
		}
		switch event.Action {
		case "execution.lease.created":
			sawRootStart = event.TaskID == conversationRoot.ID
		case "skill.discovery.completed":
			sawDiscovery = event.TaskID == conversationChildA.ID
		case "skill.installed":
			sawInstall = event.TaskID == conversationChildA.ID
		case "agent.message.sent":
			sawRequest = sawRequest || event.Result == requestMessage.ID
			sawReply = sawReply || event.Result == replyMessage.ID
		}
	}
	if !sawRootStart || !sawDiscovery || !sawInstall || !sawRequest || !sawReply {
		t.Fatalf("PostgreSQL conversation missed timeline events: %+v", treeEvents)
	}
	baseTime := time.Now().UTC()
	for version, content := range []string{"older private output", "latest private output"} {
		record := MemoryRecord{ID: NewTaskID(), Scope: "task-private", Category: "agent-output", Content: content, Creator: conversationWorkerA.ID, SourceTask: conversationChildA.ID, Confidence: 1, Version: version + 1, Status: "active", CreatedAt: baseTime.Add(time.Duration(version) * time.Second), UpdatedAt: baseTime.Add(time.Duration(version) * time.Second)}
		if err := runtime.PutMemoryWithAudit(ctx, record, AuditEvent{Actor: conversationWorkerA.ID, AgentID: conversationWorkerA.ID, TaskID: conversationChildA.ID, Action: "task.agent_output", Decision: "allow"}); err != nil {
			t.Fatalf("store conversation output %d: %v", version, err)
		}
	}
	treeOutputs, err := runtime.TaskOutputsForTaskTree(ctx, conversationRoot.ID, 10)
	if err != nil || len(treeOutputs) != 1 || treeOutputs[0].SourceTask != conversationChildA.ID || treeOutputs[0].Content != "latest private output" {
		t.Fatalf("PostgreSQL conversation outputs = %+v err=%v", treeOutputs, err)
	}
	if _, err := runtime.TaskOutputsForTaskTree(ctx, conversationChildA.ID, 10); err == nil {
		t.Fatal("PostgreSQL outputs accepted a non-root task")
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

func testPostgresUpgradeFromPre010(t *testing.T, ctx context.Context, root *PostgresStore, adminURL, migratorURL, runtimeURL, migratorName, suffix string) {
	t.Helper()
	databaseName := "kavachflow_upgrade_ci_" + suffix
	if _, err := root.pool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{databaseName}.Sanitize()); err != nil {
		t.Fatalf("create isolated upgrade database: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = root.pool.Exec(cleanupCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{databaseName}.Sanitize()+" WITH (FORCE)")
	})
	upgradeAdmin, err := NewPostgresStore(ctx, withDatabase(t, adminURL, databaseName))
	if err != nil {
		t.Fatalf("connect upgrade database admin: %v", err)
	}
	defer upgradeAdmin.Close()
	roles, err := os.ReadFile(filepath.Join("..", "..", "infrastructure", "database", "roles.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := upgradeAdmin.ApplySQL(ctx, string(roles)); err != nil {
		t.Fatalf("bootstrap upgrade database roles: %v", err)
	}
	if err := upgradeAdmin.ApplySQL(ctx, "CREATE EXTENSION IF NOT EXISTS pgcrypto"); err != nil {
		t.Fatalf("prepare pgcrypto for upgrade migrator: %v", err)
	}
	upgradeMigrator, err := NewPostgresStore(ctx, withDatabase(t, migratorURL, databaseName))
	if err != nil {
		t.Fatalf("connect pre-010 migrator: %v", err)
	}
	defer upgradeMigrator.Close()
	legacySchema, err := os.ReadFile(filepath.Join("..", "..", "infrastructure", "database", "testdata", "schema-pre-010.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := upgradeMigrator.ApplySQL(ctx, string(legacySchema)); err != nil {
		t.Fatalf("install pre-010 schema snapshot as restricted migrator: %v", err)
	}
	migrationRoot := filepath.Join("..", "..", "infrastructure", "database", "migrations")
	legacyMigrations, err := filepath.Glob(filepath.Join(migrationRoot, "00[2-9]-*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(legacyMigrations)
	for _, filename := range legacyMigrations {
		script, readErr := os.ReadFile(filename)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if applyErr := upgradeMigrator.ApplySQL(ctx, string(script)); applyErr != nil {
			t.Fatalf("prepare pre-010 baseline with %s: %v", filename, applyErr)
		}
	}
	if _, err := upgradeMigrator.pool.Exec(ctx, `insert into agents(id,name,role,status,model,config) values('upgrade-worker','upgrade worker','worker','paused','upgrade-model','{"tools":["search_web"],"memory_scopes":["project"]}'::jsonb)`); err != nil {
		t.Fatalf("seed pre-upgrade worker profile: %v", err)
	}
	if _, err := upgradeMigrator.pool.Exec(ctx, `insert into tasks(id,objective,status,agent_id,acceptance,dependencies) values('upgrade-existing-task','preserve this pre-upgrade task','queued','upgrade-worker','[]','[]')`); err != nil {
		t.Fatalf("seed pre-upgrade task: %v", err)
	}
	newMigrations, err := filepath.Glob(filepath.Join(migrationRoot, "0[1-2][0-9]-*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(newMigrations)
	for _, filename := range newMigrations {
		script, readErr := os.ReadFile(filename)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if applyErr := upgradeMigrator.ApplySQL(ctx, string(script)); applyErr != nil {
			t.Fatalf("upgrade pre-010 database with %s: %v", filename, applyErr)
		}
	}
	if err := upgradeMigrator.SchemaReady(ctx); err != nil {
		t.Fatalf("upgraded pre-010 schema is not ready: %v", err)
	}
	var taskParent string
	var taskDepth int
	if err := upgradeMigrator.pool.QueryRow(ctx, `select coalesce(parent_task_id,''),delegation_depth from tasks where id='upgrade-existing-task'`).Scan(&taskParent, &taskDepth); err != nil || taskParent != "" || taskDepth != 0 {
		t.Fatalf("pre-existing task was not preserved/defaulted: parent=%q depth=%d err=%v", taskParent, taskDepth, err)
	}
	var config []byte
	if err := upgradeMigrator.pool.QueryRow(ctx, `select config from agents where id='upgrade-worker'`).Scan(&config); err != nil {
		t.Fatal(err)
	}
	var profile struct {
		MemoryScopes []string `json:"memory_scopes"`
	}
	if err := json.Unmarshal(config, &profile); err != nil || !contains(profile.MemoryScopes, "project") || !contains(profile.MemoryScopes, "task-private") {
		t.Fatalf("worker memory scope upgrade lost existing config: scopes=%v err=%v", profile.MemoryScopes, err)
	}
	for _, version := range []string{"010-signed-agent-manifests", "011-worker-task-private-result-scope", "012-signed-agent-messages", "013-file-claims-and-merge-proposals", "014-typed-agent-messages", "015-adk-durable-sessions", "016-sandbox-artifact-inventory", "017-sandbox-artifact-deletion", "018-orphan-artifact-reconciliation", "019-task-worktrees", "020-parent-skill-orchestration", "021-durable-agent-message-handoff", "022-durable-agent-inbox-wait"} {
		var present bool
		if err := upgradeMigrator.pool.QueryRow(ctx, `select exists(select 1 from schema_migrations where version=$1)`, version).Scan(&present); err != nil || !present {
			t.Fatalf("upgrade migration %s recorded=%v err=%v", version, present, err)
		}
	}
	upgradeRuntime, err := NewPostgresStore(ctx, withDatabase(t, runtimeURL, databaseName))
	if err != nil {
		t.Fatalf("connect upgraded runtime role: %v", err)
	}
	defer upgradeRuntime.Close()
	if err := upgradeRuntime.ValidateRuntimeRole(ctx); err != nil {
		t.Fatalf("runtime role cannot use upgraded schema: %v", err)
	}

}

func withDatabase(t *testing.T, databaseURL, databaseName string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Path = "/" + databaseName
	return parsed.String()
}
