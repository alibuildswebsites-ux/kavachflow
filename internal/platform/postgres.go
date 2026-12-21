package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
)

// PostgresStore is the durable repository used when DATABASE_URL is set. The
// public Repository interface is intentionally kept small for the local MVP;
// this adapter records operational errors so the API can expose health status
// rather than silently switching back to in-memory state.
type PostgresStore struct {
	pool    *pgxpool.Pool
	mu      sync.RWMutex
	lastErr error
}

func NewPostgresStore(ctx context.Context, databaseURL string) (*PostgresStore, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, errors.New("database URL is required")
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.MaxConns = 10
	config.MinConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &PostgresStore{pool: pool}, nil
}

func (s *PostgresStore) Close() {
	if s != nil && s.pool != nil {
		s.pool.Close()
	}
}

// ApplySQL applies an explicit schema or migration script. Migrations are
// intentionally not run implicitly by request handlers.
func (s *PostgresStore) ApplySQL(ctx context.Context, script string) error {
	if strings.TrimSpace(script) == "" {
		return errors.New("migration script is empty")
	}
	_, err := s.pool.Exec(ctx, script)
	s.record(err)
	return err
}

func (s *PostgresStore) SchemaReady(ctx context.Context) error {
	var ready bool
	err := s.pool.QueryRow(ctx, `
		with required(name) as (values
			('agents'), ('tasks'), ('permissions'), ('approvals'),
			('memory_records'), ('skills'), ('audit_events'), ('task_outbox'), ('evidence_sources'), ('control_policy_state'), ('agent_manifests'), ('agent_messages'), ('file_claims'), ('merge_proposals'), ('sandbox_artifacts'), ('sandbox_orphan_artifact_deletions'), ('task_worktrees')
		)
		select count(*) filter (where c.oid is not null) = 17
		   and count(*) filter (where c.relrowsecurity and c.relforcerowsecurity) = 17
		   and to_regclass('public.task_outbox') is not null
		   and to_regclass('public.evidence_sources') is not null
		   and to_regclass('public.control_policy_state') is not null
		   and to_regclass('public.sessions') is not null
		   and to_regclass('public.events') is not null
		   and to_regclass('public.app_states') is not null
		   and to_regclass('public.user_states') is not null
		   and exists (select 1 from information_schema.columns where table_schema='public' and table_name='tasks' and column_name='waiting_for_agent_message' and data_type='boolean')
		   and (select count(*) from schema_migrations where version = any(array[
			   '002-hardening', '003-role-based-rls', '004-task-outbox',
			   '005-evidence-sources', '006-evidence-deletion',
			   '007-canonical-policy-state', '008-evidence-retention',
			   '009-task-dependency-arrays', '010-signed-agent-manifests',
			   '011-worker-task-private-result-scope', '012-signed-agent-messages',
			   '013-file-claims-and-merge-proposals', '014-typed-agent-messages',
			   '015-adk-durable-sessions', '016-sandbox-artifact-inventory',
			   '017-sandbox-artifact-deletion', '018-orphan-artifact-reconciliation',
			'019-task-worktrees', '020-parent-skill-orchestration',
			'021-durable-agent-message-handoff', '022-durable-agent-inbox-wait'
		   ])) = 21
		from required r
		left join pg_class c on c.oid = to_regclass('public.' || r.name)
	`).Scan(&ready)
	s.record(err)
	if err != nil {
		return err
	}
	if !ready {
		return errors.New("KavachFlow schema is not migrated")
	}
	return nil
}

// ValidateRuntimeRole ensures production API and worker connections use a
// non-superuser role covered by the explicit runtime RLS grant. A custom GUC
// is not an identity boundary because any SQL session can set it.
func (s *PostgresStore) ValidateRuntimeRole(ctx context.Context) error {
	var username string
	var superuser, bypassRLS, createRole, createDB, replication bool
	var runtimeMember, migratorPrivileges, databaseCreate, schemaCreate, ownsAppObjects bool
	err := s.pool.QueryRow(ctx, `select current_user, r.rolsuper, r.rolbypassrls,
		r.rolcreaterole, r.rolcreatedb, r.rolreplication,
		pg_has_role(current_user, 'kavachflow_runtime', 'USAGE'),
		(pg_has_role(current_user, 'kavachflow_migrator', 'USAGE') or pg_has_role(current_user, 'kavachflow_migrator', 'SET')),
		has_database_privilege(current_user, current_database(), 'CREATE'),
		has_schema_privilege(current_user, 'public', 'CREATE'),
		exists (
			select 1 from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname = 'public'
			  and c.relname = any(array['agents','tasks','permissions','approvals','memory_records','skills','audit_events','schema_migrations','task_outbox','evidence_sources','control_policy_state','agent_manifests','agent_messages','file_claims','merge_proposals','sandbox_artifacts'])
			  and (c.relowner = r.oid or pg_has_role(current_user, c.relowner, 'MEMBER'))
		)
		from pg_roles r where r.rolname = current_user`).Scan(&username, &superuser, &bypassRLS, &createRole, &createDB, &replication, &runtimeMember, &migratorPrivileges, &databaseCreate, &schemaCreate, &ownsAppObjects)
	s.record(err)
	if err != nil {
		return err
	}
	if superuser || bypassRLS || createRole || createDB || replication {
		return errors.New("database runtime role has privileged PostgreSQL attributes")
	}
	if !runtimeMember || migratorPrivileges {
		return errors.New("database runtime role must inherit kavachflow_runtime without inherited or assumable kavachflow_migrator privileges")
	}
	if databaseCreate || schemaCreate || ownsAppObjects {
		return errors.New("database runtime role must not create schemas or own application tables")
	}
	return nil
}
func (s *PostgresStore) Error() error { s.mu.RLock(); defer s.mu.RUnlock(); return s.lastErr }
func (s *PostgresStore) record(err error) {
	s.mu.Lock()
	s.lastErr = err
	s.mu.Unlock()
}
func (s *PostgresStore) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func (s *PostgresStore) Agents() []Agent {
	ctx, cancel := s.ctx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `select id,name,role,status,model,policy_version,config,created_at,updated_at from agents order by created_at`)
	if err != nil {
		s.record(err)
		return nil
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		var a Agent
		var config []byte
		if err := rows.Scan(&a.ID, &a.Name, &a.Role, &a.Status, &a.Model, &a.PolicyVersion, &config, &a.CreatedAt, &a.UpdatedAt); err != nil {
			s.record(err)
			return nil
		}
		var extra struct {
			Tools           []string `json:"tools"`
			MemoryScopes    []string `json:"memory_scopes"`
			Instructions    string   `json:"instructions"`
			MaxLLMCalls     int      `json:"max_llm_calls"`
			ProfileVersion  uint64   `json:"profile_version"`
			SkillIDs        []string `json:"skill_ids"`
			ManagedByParent bool     `json:"managed_by_parent"`
		}
		_ = json.Unmarshal(config, &extra)
		a.Tools = extra.Tools
		a.MemoryScopes = extra.MemoryScopes
		a.Instructions, a.MaxLLMCalls = extra.Instructions, extra.MaxLLMCalls
		a.ProfileVersion = extra.ProfileVersion
		a.SkillIDs = extra.SkillIDs
		a.ManagedByParent = extra.ManagedByParent
		out = append(out, normalizeAgentProfile(a))
	}
	if err := rows.Err(); err != nil {
		s.record(err)
	}
	return out
}
func (s *PostgresStore) CreateAgent(a Agent) Agent {
	a = normalizeAgentProfile(a)
	a.ID = newID()
	a.Status = "paused"
	a.CreatedAt = time.Now().UTC()
	a.UpdatedAt = a.CreatedAt
	config, _ := json.Marshal(map[string]any{"tools": a.Tools, "memory_scopes": a.MemoryScopes, "instructions": a.Instructions, "max_llm_calls": a.MaxLLMCalls, "profile_version": a.ProfileVersion, "skill_ids": a.SkillIDs, "managed_by_parent": a.ManagedByParent})
	ctx, cancel := s.ctx()
	defer cancel()
	_, err := s.pool.Exec(ctx, `insert into agents(id,name,role,status,model,policy_version,config,created_at,updated_at) values($1,$2,$3,$4,$5,$6,$7,$8,$9)`, a.ID, a.Name, a.Role, a.Status, a.Model, a.PolicyVersion, config, a.CreatedAt, a.UpdatedAt)
	if err == nil {
		_, err = s.pool.Exec(ctx, `insert into control_policy_state(state_key,enabled,version) values($1,false,1)`, "agent-revoked:"+a.ID)
	}
	s.record(err)
	return a
}
func (s *PostgresStore) CreateAgentWithAudit(ctx context.Context, a Agent, event AuditEvent) (Agent, error) {
	a = normalizeAgentProfile(a)
	a.ID = newID()
	a.Status = "paused"
	a.CreatedAt = time.Now().UTC()
	a.UpdatedAt = a.CreatedAt
	config, err := json.Marshal(map[string]any{"tools": a.Tools, "memory_scopes": a.MemoryScopes, "instructions": a.Instructions, "max_llm_calls": a.MaxLLMCalls, "profile_version": a.ProfileVersion, "skill_ids": a.SkillIDs, "managed_by_parent": a.ManagedByParent})
	if err != nil {
		return Agent{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return Agent{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `insert into agents(id,name,role,status,model,policy_version,config,created_at,updated_at) values($1,$2,$3,$4,$5,$6,$7,$8,$9)`, a.ID, a.Name, a.Role, a.Status, a.Model, a.PolicyVersion, config, a.CreatedAt, a.UpdatedAt)
	if err == nil {
		_, err = tx.Exec(ctx, `insert into control_policy_state(state_key,enabled,version) values($1,false,1)`, "agent-revoked:"+a.ID)
	}
	if err == nil {
		if event.AgentID == "" {
			event.AgentID = a.ID
		}
		err = insertAuditTx(ctx, tx, event)
	}
	if err != nil {
		s.record(err)
		return Agent{}, err
	}
	err = tx.Commit(ctx)
	s.record(err)
	if err != nil {
		return Agent{}, err
	}
	return a, nil
}
func (s *PostgresStore) GetAgent(id string) (Agent, bool) {
	ctx, cancel := s.ctx()
	defer cancel()
	var agent Agent
	var config []byte
	err := s.pool.QueryRow(ctx, `select id,name,role,status,model,policy_version,config,created_at,updated_at from agents where id=$1`, id).Scan(
		&agent.ID, &agent.Name, &agent.Role, &agent.Status, &agent.Model, &agent.PolicyVersion, &config, &agent.CreatedAt, &agent.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Agent{}, false
	}
	if err != nil {
		s.record(err)
		return Agent{}, false
	}
	var extra struct {
		Tools           []string `json:"tools"`
		MemoryScopes    []string `json:"memory_scopes"`
		Instructions    string   `json:"instructions"`
		MaxLLMCalls     int      `json:"max_llm_calls"`
		ProfileVersion  uint64   `json:"profile_version"`
		SkillIDs        []string `json:"skill_ids"`
		ManagedByParent bool     `json:"managed_by_parent"`
	}
	if err := json.Unmarshal(config, &extra); err != nil {
		s.record(err)
		return Agent{}, false
	}
	agent.Tools, agent.MemoryScopes = extra.Tools, extra.MemoryScopes
	agent.Instructions, agent.MaxLLMCalls = extra.Instructions, extra.MaxLLMCalls
	agent.ProfileVersion = extra.ProfileVersion
	agent.SkillIDs = extra.SkillIDs
	agent.ManagedByParent = extra.ManagedByParent
	return normalizeAgentProfile(agent), true
}

func (s *PostgresStore) SetAgentStatusWithAudit(ctx context.Context, id, status string, event AuditEvent) error {
	if status != "active" && status != "paused" {
		return errors.New("worker agent status must be active or paused")
	}
	action := "agent.activated"
	if status == "paused" {
		action = "agent.paused"
	}
	if event.Actor == "" {
		event.Actor = "owner"
	}
	if event.AgentID == "" {
		event.AgentID = id
	}
	if event.Action == "" {
		event.Action = action
	}
	event.Decision, event.Result = "allow", status
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	result, err := tx.Exec(ctx, `update agents set status=$2,updated_at=now() where id=$1 and role='worker'`, id, status)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() != 1 {
		var role string
		queryErr := tx.QueryRow(ctx, `select role from agents where id=$1`, id).Scan(&role)
		if errors.Is(queryErr, pgx.ErrNoRows) {
			s.record(ErrNotFound)
			return ErrNotFound
		}
		if queryErr != nil {
			s.record(queryErr)
			return queryErr
		}
		s.record(ErrConflict)
		return ErrConflict
	}
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return err
	}
	s.record(nil)
	return nil
}

// UpdateAgentProfileWithAudit changes a paused worker profile using a version
// check. The row lock serializes edits with task assignment; the active-task
// check prevents already queued work from silently adopting the new profile.
func (s *PostgresStore) UpdateAgentProfileWithAudit(ctx context.Context, id string, expectedVersion uint64, model, instructions string, maxLLMCalls int, event AuditEvent) (Agent, error) {
	model = strings.TrimSpace(model)
	if model == "" || len(model) > 128 || strings.ContainsRune(model, '\x00') || len(instructions) > 4000 || strings.ContainsRune(instructions, '\x00') || maxLLMCalls < 1 || maxLLMCalls > 20 || expectedVersion == 0 {
		return Agent{}, errors.New("worker profile fields or expected version are invalid")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return Agent{}, err
	}
	defer tx.Rollback(ctx)
	var role, status, oldModel string
	var config []byte
	err = tx.QueryRow(ctx, `select role,status,model,config from agents where id=$1 for update`, id).Scan(&role, &status, &oldModel, &config)
	if errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return Agent{}, ErrNotFound
	}
	if err != nil {
		s.record(err)
		return Agent{}, err
	}
	if role != "worker" || status != "paused" {
		s.record(ErrConflict)
		return Agent{}, ErrConflict
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(config, &fields); err != nil {
		s.record(err)
		return Agent{}, err
	}
	var current uint64
	if raw := fields["profile_version"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &current); err != nil {
			s.record(err)
			return Agent{}, err
		}
	}
	if current == 0 {
		current = 1
	}
	if current != expectedVersion || current == ^uint64(0) {
		s.record(ErrConflict)
		return Agent{}, ErrConflict
	}
	var pending bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from tasks where agent_id=$1 and status not in ('completed','rejected','failed'))`, id).Scan(&pending); err != nil {
		s.record(err)
		return Agent{}, err
	}
	if pending {
		s.record(ErrConflict)
		return Agent{}, ErrConflict
	}
	putJSON := func(key string, value any) error {
		encoded, err := json.Marshal(value)
		if err == nil {
			fields[key] = encoded
		}
		return err
	}
	if fields == nil {
		fields = make(map[string]json.RawMessage)
	}
	if err := putJSON("instructions", instructions); err != nil {
		return Agent{}, err
	}
	if err := putJSON("max_llm_calls", maxLLMCalls); err != nil {
		return Agent{}, err
	}
	if err := putJSON("profile_version", current+1); err != nil {
		return Agent{}, err
	}
	updatedConfig, err := json.Marshal(fields)
	if err != nil {
		return Agent{}, err
	}
	_, err = tx.Exec(ctx, `update agents set model=$2,config=$3,updated_at=now() where id=$1`, id, model, updatedConfig)
	if err != nil {
		s.record(err)
		return Agent{}, err
	}
	if event.Actor == "" {
		event.Actor = "owner"
	}
	if event.AgentID == "" {
		event.AgentID = id
	}
	event.Action, event.Decision = "agent.profile.updated", "allow"
	event.Resource = fmt.Sprintf("profile:%d", current+1)
	event.Result = fmt.Sprintf("model=%s max_llm_calls=%d", model, maxLLMCalls)
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return Agent{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return Agent{}, err
	}
	updated, ok := s.GetAgent(id)
	if !ok {
		if err := s.Error(); err != nil {
			return Agent{}, err
		}
		return Agent{}, ErrNotFound
	}
	s.record(nil)
	return updated, nil
}

func (s *PostgresStore) HasAgent(id string) bool {
	ctx, cancel := s.ctx()
	defer cancel()
	var exists bool
	err := s.pool.QueryRow(ctx, `select exists(select 1 from agents where id=$1)`, id).Scan(&exists)
	s.record(err)
	return err == nil && exists
}

func (s *PostgresStore) Tasks() []Task {
	ctx, cancel := s.ctx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `select id,objective,status,coalesce(agent_id,''),coalesce(workspace,''),acceptance,dependencies,coalesce(parent_task_id,''),delegation_depth,created_at,updated_at from tasks order by created_at desc`)
	if err != nil {
		s.record(err)
		return nil
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		var t Task
		var acceptance, dependencies []byte
		if err := rows.Scan(&t.ID, &t.Objective, &t.Status, &t.AgentID, &t.Workspace, &acceptance, &dependencies, &t.ParentTaskID, &t.Depth, &t.CreatedAt, &t.UpdatedAt); err != nil {
			s.record(err)
			return nil
		}
		if err := json.Unmarshal(acceptance, &t.Acceptance); err != nil {
			s.record(fmt.Errorf("decode task acceptance criteria: %w", err))
			return nil
		}
		if err := json.Unmarshal(dependencies, &t.Dependencies); err != nil {
			s.record(fmt.Errorf("decode task dependencies: %w", err))
			return nil
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil
	}
	s.record(nil)
	return out
}

// TaskTree returns one bounded root-to-descendant snapshot for the owner
// conversation. It avoids loading unrelated workspaces on every chat refresh.
func (s *PostgresStore) TaskTree(ctx context.Context, rootTaskID string, limit int) ([]Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rootTaskID) == "" {
		return nil, errors.New("root task identifier is required")
	}
	if limit <= 0 || limit > 2000 {
		limit = 1001
	}
	rows, err := s.pool.Query(ctx, `
		with recursive tree(id) as (
			select id from tasks where id=$1 and parent_task_id is null
			union all
			select child.id from tasks child join tree parent on child.parent_task_id=parent.id
		)
		select t.id,t.objective,t.status,coalesce(t.agent_id,''),coalesce(t.workspace,''),t.acceptance,t.dependencies,
		       coalesce(t.parent_task_id,''),t.delegation_depth,t.created_at,t.updated_at
		from tasks t join tree on tree.id=t.id
		order by t.created_at,t.id limit $2`, rootTaskID, limit)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	tasks := make([]Task, 0)
	for rows.Next() {
		var task Task
		var acceptance, dependencies []byte
		if err := rows.Scan(&task.ID, &task.Objective, &task.Status, &task.AgentID, &task.Workspace, &acceptance, &dependencies, &task.ParentTaskID, &task.Depth, &task.CreatedAt, &task.UpdatedAt); err != nil {
			s.record(err)
			return nil, err
		}
		if err := json.Unmarshal(acceptance, &task.Acceptance); err != nil {
			s.record(err)
			return nil, fmt.Errorf("decode task acceptance criteria: %w", err)
		}
		if err := json.Unmarshal(dependencies, &task.Dependencies); err != nil {
			s.record(err)
			return nil, fmt.Errorf("decode task dependencies: %w", err)
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	if len(tasks) == 0 {
		var exists bool
		if err := s.pool.QueryRow(ctx, `select exists(select 1 from tasks where id=$1)`, rootTaskID).Scan(&exists); err != nil {
			s.record(err)
			return nil, err
		}
		if !exists {
			return nil, ErrNotFound
		}
		return nil, errors.New("conversation must be requested for a root task")
	}
	s.record(nil)
	return tasks, nil
}

func (s *PostgresStore) CreateTask(t Task) Task {
	t.ID = newID()
	t.Status = "queued"
	t.CreatedAt = time.Now().UTC()
	t.UpdatedAt = t.CreatedAt
	if t.Acceptance == nil {
		t.Acceptance = []string{}
	}
	if t.Dependencies == nil {
		t.Dependencies = []string{}
	}
	acceptance, _ := json.Marshal(t.Acceptance)
	dependencies, _ := json.Marshal(t.Dependencies)
	ctx, cancel := s.ctx()
	defer cancel()
	_, err := s.pool.Exec(ctx, `insert into tasks(id,objective,status,agent_id,workspace,acceptance,dependencies,parent_task_id,delegation_depth,created_at,updated_at) values($1,$2,$3,nullif($4,''),nullif($5,''),$6,$7,nullif($8,''),$9,$10,$11)`, t.ID, t.Objective, t.Status, t.AgentID, t.Workspace, acceptance, dependencies, t.ParentTaskID, t.Depth, t.CreatedAt, t.UpdatedAt)
	s.record(err)
	return t
}

// CreateTaskWithOutbox persists the task and its dispatch intent atomically.
// The outbox publisher may publish more than once if it crashes after XADD;
// task claims are the idempotency boundary for workers.
func (s *PostgresStore) CreateTaskWithOutbox(ctx context.Context, t Task) (Task, error) {
	t.ID, t.Status, t.CreatedAt, t.UpdatedAt = newID(), "queued", time.Now().UTC(), time.Now().UTC()
	if t.Acceptance == nil {
		t.Acceptance = []string{}
	}
	if t.Dependencies == nil {
		t.Dependencies = []string{}
	}
	acceptance, err := json.Marshal(t.Acceptance)
	if err != nil {
		return Task{}, err
	}
	dependencies, err := json.Marshal(t.Dependencies)
	if err != nil {
		return Task{}, err
	}
	payload, err := json.Marshal(map[string]any{"objective": t.Objective, "agent_id": t.AgentID})
	if err != nil {
		return Task{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return Task{}, err
	}
	defer tx.Rollback(ctx)
	if t.AgentID != "" {
		var role, status string
		err = tx.QueryRow(ctx, `select role,status from agents where id=$1 for share`, t.AgentID).Scan(&role, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			s.record(ErrNotFound)
			return Task{}, ErrNotFound
		}
		if err != nil {
			s.record(err)
			return Task{}, err
		}
		if role == "worker" && status != "active" {
			s.record(ErrConflict)
			return Task{}, ErrConflict
		}
	}
	_, err = tx.Exec(ctx, `insert into tasks(id,objective,status,agent_id,workspace,acceptance,dependencies,parent_task_id,delegation_depth,created_at,updated_at) values($1,$2,$3,nullif($4,''),nullif($5,''),$6,$7,nullif($8,''),$9,$10,$11)`, t.ID, t.Objective, t.Status, t.AgentID, t.Workspace, acceptance, dependencies, t.ParentTaskID, t.Depth, t.CreatedAt, t.UpdatedAt)
	if err == nil {
		_, err = tx.Exec(ctx, `insert into task_outbox(id,event_type,task_id,payload,created_at) values($1,'task.created',$1,$2,now())`, t.ID, payload)
	}
	if err == nil {
		_, err = tx.Exec(ctx, `insert into audit_events(id,actor,task_id,action,decision,result,created_at) values($1,'owner',$2,'task.created','allow','queued',now())`, newID(), t.ID)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	s.record(err)
	if err != nil {
		return Task{}, err
	}
	return t, nil
}

func (s *PostgresStore) CreateDelegatedTaskWithOutbox(ctx context.Context, task Task, signed SignedAgentManifest, event AuditEvent) (Task, error) {
	manifest := signed.Manifest
	if manifest.ProfileVersion == 0 {
		manifest.ProfileVersion = 1
	}
	if signed.KeyID == "" || len(signed.Signature) != 64 || task.ID == "" || manifest.TaskID != task.ID || task.ParentTaskID == "" || task.ParentTaskID != manifest.ParentTaskID || task.AgentID != manifest.AgentID || task.Depth < 1 || task.Depth > 2 {
		return Task{}, errors.New("a complete signed agent manifest bound to the delegated task is required")
	}
	if strings.TrimSpace(task.Objective) == "" || len(task.Objective) > 10000 {
		return Task{}, errors.New("delegated task objective is required and must be at most 10000 bytes")
	}
	if !manifest.ExpiresAt.After(time.Now().UTC()) {
		return Task{}, errors.New("delegated agent manifest is expired")
	}
	if task.Acceptance == nil {
		task.Acceptance = []string{}
	}
	if task.Dependencies == nil {
		task.Dependencies = []string{}
	}
	acceptance, err := json.Marshal(task.Acceptance)
	if err != nil {
		return Task{}, err
	}
	dependencies, err := json.Marshal(task.Dependencies)
	if err != nil {
		return Task{}, err
	}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return Task{}, err
	}
	payload, err := json.Marshal(map[string]any{"objective": task.Objective, "agent_id": task.AgentID, "parent_task_id": task.ParentTaskID})
	if err != nil {
		return Task{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return Task{}, err
	}
	defer tx.Rollback(ctx)
	var parentAgentID, parentStatus string
	var parentDepth int
	if err := tx.QueryRow(ctx, `select coalesce(agent_id,'parent-orchestrator'),delegation_depth,status from tasks where id=$1 for update`, task.ParentTaskID).Scan(&parentAgentID, &parentDepth, &parentStatus); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return Task{}, ErrNotFound
	} else if err != nil {
		s.record(err)
		return Task{}, err
	}
	if parentDepth+1 != task.Depth || parentAgentID != manifest.IssuerAgentID || parentStatus != "running" {
		s.record(ErrConflict)
		return Task{}, ErrConflict
	}
	var activeChildren int
	if err := tx.QueryRow(ctx, `select count(*) from tasks where parent_task_id=$1 and status not in ('completed','rejected','failed')`, task.ParentTaskID).Scan(&activeChildren); err != nil {
		s.record(err)
		return Task{}, err
	}
	if activeChildren >= MaxActiveDelegatedChildren {
		s.record(ErrConflict)
		return Task{}, ErrConflict
	}
	var role, status, model string
	var config []byte
	if err := tx.QueryRow(ctx, `select role,status,model,config from agents where id=$1 for share`, task.AgentID).Scan(&role, &status, &model, &config); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return Task{}, ErrNotFound
	} else if err != nil {
		s.record(err)
		return Task{}, err
	}
	if role != "worker" || status != "active" {
		s.record(ErrConflict)
		return Task{}, ErrConflict
	}
	if model != manifest.Model {
		return Task{}, errors.New("delegated manifest model does not match owner-configured worker model")
	}
	var caps struct {
		Tools          []string `json:"tools"`
		MemoryScopes   []string `json:"memory_scopes"`
		MaxLLMCalls    int      `json:"max_llm_calls"`
		ProfileVersion uint64   `json:"profile_version"`
	}
	if err := json.Unmarshal(config, &caps); err != nil {
		s.record(err)
		return Task{}, err
	}
	if caps.MaxLLMCalls == 0 {
		caps.MaxLLMCalls = 8
	}
	if caps.ProfileVersion == 0 {
		caps.ProfileVersion = 1
	}
	if caps.ProfileVersion != manifest.ProfileVersion {
		s.record(ErrConflict)
		return Task{}, ErrConflict
	}
	if manifest.MaxLLMCalls > caps.MaxLLMCalls {
		return Task{}, errors.New("delegated manifest exceeds the owner-configured worker model-call budget")
	}
	for _, toolName := range manifest.AllowedTools {
		if !contains(caps.Tools, toolName) {
			return Task{}, fmt.Errorf("delegated tool %q is outside the owner's worker allowlist", toolName)
		}
	}
	for _, scope := range manifest.MemoryScopes {
		if !contains(caps.MemoryScopes, scope) {
			return Task{}, fmt.Errorf("delegated memory scope %q is outside the owner's worker allowlist", scope)
		}
	}
	var idExists bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from tasks where id=$1)`, task.ID).Scan(&idExists); err != nil {
		s.record(err)
		return Task{}, err
	}
	if idExists {
		return Task{}, ErrConflict
	}
	var invalidDependency bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from jsonb_array_elements_text($1::jsonb) dep(id) left join tasks d on d.id=dep.id where d.id is null or dep.id=$2 or dep.id=$3)`, dependencies, task.ID, task.ParentTaskID).Scan(&invalidDependency); err != nil {
		s.record(err)
		return Task{}, err
	}
	if invalidDependency {
		return Task{}, errors.New("delegated task dependency is missing, self-referential or points to its parent")
	}
	now := time.Now().UTC()
	task.Status, task.CreatedAt, task.UpdatedAt = "queued", now, now
	_, err = tx.Exec(ctx, `insert into tasks(id,objective,status,agent_id,workspace,acceptance,dependencies,parent_task_id,delegation_depth,created_at,updated_at) values($1,$2,'queued',$3,nullif($4,''),$5,$6,$7,$8,$9,$10)`, task.ID, task.Objective, task.AgentID, task.Workspace, acceptance, dependencies, task.ParentTaskID, task.Depth, now, now)
	if err == nil {
		_, err = tx.Exec(ctx, `insert into agent_manifests(task_id,parent_task_id,agent_id,issuer_agent_id,key_id,nonce,manifest,signature,created_at) values($1,$2,$3,$4,$5,$6,$7,$8,$9)`, task.ID, task.ParentTaskID, task.AgentID, manifest.IssuerAgentID, signed.KeyID, manifest.Nonce, manifestJSON, signed.Signature, now)
	}
	if err == nil {
		_, err = tx.Exec(ctx, `insert into task_outbox(id,event_type,task_id,payload,created_at) values($1,'task.created',$1,$2,$3)`, task.ID, payload, now)
	}
	if event.Actor == "" {
		event.Actor = manifest.IssuerAgentID
	}
	if event.TaskID == "" {
		event.TaskID = task.ID
	}
	if event.AgentID == "" {
		event.AgentID = manifest.IssuerAgentID
	}
	if event.Action == "" {
		event.Action = "task.delegated"
	}
	event.Decision, event.Resource, event.Result = "allow", task.ID, "queued"
	if err == nil {
		err = insertAuditTx(ctx, tx, event)
	}
	if err != nil {
		s.record(err)
		return Task{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		s.record(err)
		return Task{}, err
	}
	s.record(nil)
	return task, nil
}

func (s *PostgresStore) GetAgentManifest(ctx context.Context, taskID string) (SignedAgentManifest, bool, error) {
	var signed SignedAgentManifest
	var manifestJSON []byte
	err := s.pool.QueryRow(ctx, `select key_id,manifest,signature from agent_manifests where task_id=$1`, taskID).Scan(&signed.KeyID, &manifestJSON, &signed.Signature)
	if errors.Is(err, pgx.ErrNoRows) {
		return SignedAgentManifest{}, false, nil
	}
	if err != nil {
		s.record(err)
		return SignedAgentManifest{}, false, err
	}
	if err := json.Unmarshal(manifestJSON, &signed.Manifest); err != nil {
		s.record(err)
		return SignedAgentManifest{}, false, err
	}
	return signed, true, nil
}

func (s *PostgresStore) ChildTasks(ctx context.Context, parentTaskID string) ([]Task, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `select exists(select 1 from tasks where id=$1)`, parentTaskID).Scan(&exists); err != nil {
		s.record(err)
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `select id,objective,status,coalesce(agent_id,''),coalesce(workspace,''),acceptance,dependencies,coalesce(parent_task_id,''),delegation_depth,created_at,updated_at from tasks where parent_task_id=$1 order by created_at,id`, parentTaskID)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	children := make([]Task, 0)
	for rows.Next() {
		var task Task
		var acceptance, dependencies []byte
		if err := rows.Scan(&task.ID, &task.Objective, &task.Status, &task.AgentID, &task.Workspace, &acceptance, &dependencies, &task.ParentTaskID, &task.Depth, &task.CreatedAt, &task.UpdatedAt); err != nil {
			s.record(err)
			return nil, err
		}
		_ = json.Unmarshal(acceptance, &task.Acceptance)
		_ = json.Unmarshal(dependencies, &task.Dependencies)
		children = append(children, task)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	return children, nil
}

func (s *PostgresStore) ChildReports(ctx context.Context, parentTaskID string) ([]TaskChildReport, error) {
	var parentExists bool
	if err := s.pool.QueryRow(ctx, `select exists(select 1 from tasks where id=$1)`, parentTaskID).Scan(&parentExists); err != nil {
		s.record(err)
		return nil, err
	}
	if !parentExists {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `
		select
			t.id,t.objective,t.status,coalesce(t.agent_id,''),coalesce(t.workspace,''),t.acceptance,t.dependencies,
			coalesce(t.parent_task_id,''),t.delegation_depth,t.created_at,t.updated_at,
			coalesce(m.id,''),coalesce(m.scope,''),coalesce(m.category,''),coalesce(m.content,''),
			coalesce(m.creator,''),coalesce(m.source_task,''),coalesce(m.confidence,0),coalesce(m.version,0),
			coalesce(m.provenance,''),coalesce(m.status,''),coalesce(m.created_at,'epoch'::timestamptz),
			coalesce(m.updated_at,'epoch'::timestamptz),coalesce(v.result,''),coalesce(f.result,'')
		from tasks t
		left join lateral (
			select id,scope,category,content,creator,source_task,confidence,version,provenance,status,created_at,updated_at
			from memory_records
			where source_task=t.id and scope='task-private' and category='agent-output'
			order by updated_at desc,id desc limit 1
		) m on true
		left join lateral (
			select result from audit_events
			where task_id=t.id and action='task.verified' and decision='reject'
			order by created_at desc,id desc limit 1
		) v on t.status='rejected'
		left join lateral (
			select result from audit_events
			where task_id=t.id and action in ('task.failed','task.dependency_failed')
			order by created_at desc,id desc limit 1
		) f on t.status='failed'
		where t.parent_task_id=$1
		order by t.created_at,t.id`, parentTaskID)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	reports := make([]TaskChildReport, 0)
	for rows.Next() {
		var report TaskChildReport
		var acceptance, dependencies []byte
		var outputID string
		var output MemoryRecord
		if err := rows.Scan(
			&report.Task.ID, &report.Task.Objective, &report.Task.Status, &report.Task.AgentID, &report.Task.Workspace, &acceptance, &dependencies,
			&report.Task.ParentTaskID, &report.Task.Depth, &report.Task.CreatedAt, &report.Task.UpdatedAt,
			&outputID, &output.Scope, &output.Category, &output.Content, &output.Creator, &output.SourceTask, &output.Confidence,
			&output.Version, &output.Provenance, &output.Status, &output.CreatedAt, &output.UpdatedAt, &report.VerificationNote, &report.FailureReason,
		); err != nil {
			s.record(err)
			return nil, err
		}
		if err := json.Unmarshal(acceptance, &report.Task.Acceptance); err != nil {
			s.record(err)
			return nil, err
		}
		if err := json.Unmarshal(dependencies, &report.Task.Dependencies); err != nil {
			s.record(err)
			return nil, err
		}
		if outputID != "" {
			report.Output = &output
		}
		reports = append(reports, report)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	return reports, nil
}

func (s *PostgresStore) CreateAgentMessageWithAudit(ctx context.Context, message AgentMessage, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateStoredAgentMessage(message); err != nil {
		return err
	}
	payload, err := ParseAgentMessagePayload(message.Kind, message.Content)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	rootID, err := s.lockAgentMessageTree(ctx, tx, message.TaskID)
	if err != nil {
		s.record(err)
		return err
	}
	var assignedAgentID, senderStatus string
	var acceptanceJSON []byte
	if err := tx.QueryRow(ctx, `select coalesce(agent_id,'parent-orchestrator'),status,acceptance from tasks where id=$1 for share`, message.TaskID).Scan(&assignedAgentID, &senderStatus, &acceptanceJSON); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return ErrNotFound
	} else if err != nil {
		s.record(err)
		return err
	}
	if assignedAgentID != message.SenderAgentID || senderStatus != "running" {
		s.record(ErrConflict)
		return ErrConflict
	}
	var acceptance []string
	if err := json.Unmarshal(acceptanceJSON, &acceptance); err != nil {
		s.record(err)
		return err
	}
	for _, criterion := range payload.Criteria {
		if criterion > len(acceptance) {
			return errors.New("review request references an acceptance criterion outside the sender task")
		}
	}
	for _, artifact := range payload.Artifacts {
		var matches bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from merge_proposals where id=$1 and root_task_id=$2 and content_sha256=$3)`, artifact.ProposalID, rootID, artifact.ContentSHA256).Scan(&matches); err != nil {
			s.record(err)
			return err
		}
		if !matches {
			return errors.New("result artifact reference does not match a merge proposal in this task tree")
		}
	}
	for _, reference := range payload.Evidence {
		var matches bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from evidence_sources where id=$1 and content_hash=$2)`, reference.EvidenceID, reference.ContentHash).Scan(&matches); err != nil {
			s.record(err)
			return err
		}
		if !matches {
			return errors.New("result evidence reference does not match a stored source")
		}
	}
	var senderExists, recipientExists bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from agents where id=$1),exists(select 1 from agents where id=$2)`, message.SenderAgentID, message.RecipientAgentID).Scan(&senderExists, &recipientExists); err != nil {
		s.record(err)
		return err
	}
	if !senderExists || !recipientExists {
		s.record(ErrNotFound)
		return ErrNotFound
	}
	var recipientParticipates bool
	if err := tx.QueryRow(ctx, `
		with recursive ancestors(id,parent_task_id) as (
			select id,parent_task_id from tasks where id=$1
			union
			select parent.id,parent.parent_task_id from tasks parent join ancestors child on parent.id=child.parent_task_id
		), root(id) as (
			select id from ancestors where parent_task_id is null limit 1
		), tree(id,agent_id,status) as (
			select task.id,coalesce(task.agent_id,'parent-orchestrator'),task.status from tasks task join root on root.id=task.id
			union all
			select child.id,coalesce(child.agent_id,'parent-orchestrator'),child.status from tasks child join tree parent on child.parent_task_id=parent.id
		)
		select exists(select 1 from tree where agent_id=$2 and status not in ('completed','rejected','failed'))`, message.TaskID, message.RecipientAgentID).Scan(&recipientParticipates); err != nil {
		s.record(err)
		return err
	}
	if !recipientParticipates {
		return errors.New("message recipient is not an active participant in the task tree")
	}
	if message.Kind == "result" || message.Kind == "blocker" || message.Kind == "review_request" {
		var recipientIsAncestor bool
		if err := tx.QueryRow(ctx, `
			with recursive ancestors(id,parent_task_id,agent_id,path) as (
				select parent.id,parent.parent_task_id,coalesce(parent.agent_id,'parent-orchestrator'),array[parent.id]
				from tasks child join tasks parent on parent.id=child.parent_task_id where child.id=$1
				union all
				select parent.id,parent.parent_task_id,coalesce(parent.agent_id,'parent-orchestrator'),ancestors.path || parent.id
				from tasks parent join ancestors on parent.id=ancestors.parent_task_id
				where not parent.id=any(ancestors.path)
			)
			select exists(select 1 from ancestors where agent_id=$2)`, message.TaskID, message.RecipientAgentID).Scan(&recipientIsAncestor); err != nil {
			s.record(err)
			return err
		}
		if !recipientIsAncestor {
			return errors.New("result, blocker and review-request messages must be addressed to an ancestor agent")
		}
	}
	var requestRecipientTaskID, requestRecipientStatus string
	var requestRecipientResumeID string
	if message.Kind == "request" {
		rows, err := tx.Query(ctx, `
			with recursive tree(id) as (
				select id from tasks where id=$1
				union all
				select child.id from tasks child join tree parent on child.parent_task_id=parent.id
			)
			select task.id,task.status,coalesce(task.resume_message_id,'')
			from tasks task join tree on tree.id=task.id
			left join agents recipient on recipient.id=coalesce(task.agent_id,'parent-orchestrator')
			where coalesce(task.agent_id,'parent-orchestrator')=$2
			  and (recipient.status='active' or coalesce(task.agent_id,'parent-orchestrator')='parent-orchestrator')
			  and (task.status in ('queued','running') or (task.status='awaiting_message' and task.waiting_for_agent_message))
			order by task.id for update of task`, rootID, message.RecipientAgentID)
		if err != nil {
			s.record(err)
			return err
		}
		for rows.Next() {
			var candidateID, candidateStatus, candidateResumeID string
			if err := rows.Scan(&candidateID, &candidateStatus, &candidateResumeID); err != nil {
				rows.Close()
				s.record(err)
				return err
			}
			if requestRecipientTaskID != "" {
				rows.Close()
				return errors.New("request recipient must have exactly one queued, running or inbox-waiting task in the same task tree")
			}
			requestRecipientTaskID, requestRecipientStatus = candidateID, candidateStatus
			requestRecipientResumeID = candidateResumeID
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			s.record(err)
			return err
		}
		rows.Close()
		if requestRecipientTaskID == "" {
			return errors.New("request recipient must have exactly one queued, running or inbox-waiting task in the same task tree")
		}
	}
	if message.Kind == "reply" {
		var requestTaskID, requestSenderID, requestRecipientID, requestKind string
		if err := tx.QueryRow(ctx, `select task_id,sender_agent_id,recipient_agent_id,kind from agent_messages where id=$1`, message.InReplyTo).Scan(&requestTaskID, &requestSenderID, &requestRecipientID, &requestKind); errors.Is(err, pgx.ErrNoRows) {
			return errors.New("reply references an unknown request message")
		} else if err != nil {
			s.record(err)
			return err
		}
		if requestKind != "request" || requestSenderID != message.RecipientAgentID || requestRecipientID != message.SenderAgentID {
			return errors.New("reply sender and recipient must reverse the referenced request")
		}
		requestRootID, rootErr := s.rootTaskForMessage(ctx, tx, requestTaskID)
		if rootErr != nil || requestRootID != rootID {
			return errors.New("reply request belongs to a different task tree")
		}
	}
	_, err = tx.Exec(ctx, `insert into agent_messages(id,task_id,sender_agent_id,recipient_agent_id,nonce,key_id,kind,in_reply_to,content,content_sha256,signature,created_at) values($1,$2,$3,$4,$5,$6,$7,nullif($8,''),$9,$10,$11,$12)`,
		message.ID, message.TaskID, message.SenderAgentID, message.RecipientAgentID, message.Nonce, message.KeyID,
		message.Kind, message.InReplyTo, message.Content, message.ContentHash, message.Signature, message.CreatedAt.UTC())
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			s.record(ErrConflict)
			return ErrConflict
		}
		s.record(err)
		return err
	}
	if message.Kind == "request" {
		if requestRecipientStatus == "queued" {
			if requestRecipientResumeID == "" {
				if _, resumeErr := tx.Exec(ctx, `update tasks set resume_message_id=$2,updated_at=now() where id=$1 and status='queued' and resume_message_id is null`, requestRecipientTaskID, message.ID); resumeErr != nil {
					s.record(resumeErr)
					return resumeErr
				}
			}
			// The original task.created event may already have been published
			// before its consumer crashed. A new request always gets a fresh
			// durable wake event even when the recipient is already queued.
			resumeID := newID()
			payload, _ := json.Marshal(map[string]any{"parent_task_id": requestRecipientTaskID, "incoming_message_id": message.ID})
			if _, resumeErr := tx.Exec(ctx, `insert into task_outbox(id,event_type,task_id,payload,created_at) values($1,'task.resume',$2,$3,now())`, resumeID, requestRecipientTaskID, payload); resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
			if resumeErr := insertAuditTx(ctx, tx, AuditEvent{ID: newID(), Actor: "system", TaskID: requestRecipientTaskID, AgentID: message.RecipientAgentID, Action: "agent.message.request_wake_queued", Decision: "allow", Resource: message.ID, Result: resumeID, CreatedAt: time.Now().UTC()}); resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
		} else {
			resumeResult, resumeErr := tx.Exec(ctx, `update tasks set status='queued',waiting_for_message_id=NULL,waiting_for_agent_message=false,resume_message_id=coalesce(resume_message_id,$2),updated_at=now() where id=$1 and (status='running' or (status='awaiting_message' and waiting_for_agent_message=true))`, requestRecipientTaskID, message.ID)
			if resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
			if resumeResult.RowsAffected() != 1 {
				s.record(ErrConflict)
				return ErrConflict
			}
			resumeID := newID()
			payload, _ := json.Marshal(map[string]any{"parent_task_id": requestRecipientTaskID, "incoming_message_id": message.ID})
			if _, resumeErr = tx.Exec(ctx, `insert into task_outbox(id,event_type,task_id,payload,created_at) values($1,'task.resume',$2,$3,now())`, resumeID, requestRecipientTaskID, payload); resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
			if resumeErr = insertAuditTx(ctx, tx, AuditEvent{ID: newID(), Actor: "system", TaskID: requestRecipientTaskID, AgentID: message.RecipientAgentID, Action: "agent.message.request_wake_queued", Decision: "allow", Resource: message.ID, Result: resumeID, CreatedAt: time.Now().UTC()}); resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
		}
	}
	if message.Kind == "reply" {
		var requestTaskID, requestSenderID string
		if err := tx.QueryRow(ctx, `select task_id,sender_agent_id from agent_messages where id=$1`, message.InReplyTo).Scan(&requestTaskID, &requestSenderID); err != nil {
			s.record(err)
			return err
		}
		resumeResult, resumeErr := tx.Exec(ctx, `update tasks set status='queued',waiting_for_message_id=NULL,resume_message_id=$3,updated_at=now() where id=$1 and coalesce(agent_id,'parent-orchestrator')=$2 and status='awaiting_message' and waiting_for_message_id=$4`, requestTaskID, requestSenderID, message.ID, message.InReplyTo)
		if resumeErr != nil {
			s.record(resumeErr)
			return resumeErr
		}
		if resumeResult.RowsAffected() == 1 {
			resumeID := newID()
			payload, _ := json.Marshal(map[string]any{"parent_task_id": requestTaskID, "reply_message_id": message.ID})
			if _, resumeErr = tx.Exec(ctx, `insert into task_outbox(id,event_type,task_id,payload,created_at) values($1,'task.resume',$2,$3,now())`, resumeID, requestTaskID, payload); resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
			if resumeErr = insertAuditTx(ctx, tx, AuditEvent{ID: newID(), Actor: "system", TaskID: requestTaskID, AgentID: requestSenderID, Action: "agent.message.reply_wake_queued", Decision: "allow", Resource: message.InReplyTo, Result: resumeID, CreatedAt: time.Now().UTC()}); resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
		}
	}
	event.Actor, event.TaskID, event.AgentID = message.SenderAgentID, message.TaskID, message.SenderAgentID
	event.Action, event.Decision = "agent.message.sent", "allow"
	event.Resource, event.Result = "agent:"+message.RecipientAgentID, message.ID
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return err
	}
	s.record(nil)
	return nil
}

func (s *PostgresStore) GetAgentMessage(ctx context.Context, id string) (AgentMessage, bool, error) {
	var message AgentMessage
	err := s.pool.QueryRow(ctx, `select id,task_id,sender_agent_id,recipient_agent_id,nonce,key_id,kind,coalesce(in_reply_to,''),content,content_sha256,signature,created_at from agent_messages where id=$1`, id).Scan(
		&message.ID, &message.TaskID, &message.SenderAgentID, &message.RecipientAgentID,
		&message.Nonce, &message.KeyID, &message.Kind, &message.InReplyTo,
		&message.Content, &message.ContentHash, &message.Signature, &message.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentMessage{}, false, nil
	}
	if err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	return message, true, nil
}

// ListAgentMessagesForTaskTree is the owner-facing counterpart to the scoped
// agent inbox. It returns both sent and received messages for every task in a
// root task's delegation tree. The API route exposing it is owner-authenticated.
func (s *PostgresStore) ListAgentMessagesForTaskTree(ctx context.Context, rootTaskID string, limit int) ([]AgentMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rootTaskID) == "" {
		return nil, errors.New("root task identifier is required")
	}
	if limit <= 0 || limit > 10000 {
		limit = 5001
	}
	var rootExists bool
	var parentID string
	if err := s.pool.QueryRow(ctx, `select exists(select 1 from tasks where id=$1), coalesce((select parent_task_id from tasks where id=$1),'')`, rootTaskID).Scan(&rootExists, &parentID); err != nil {
		s.record(err)
		return nil, err
	}
	if !rootExists {
		return nil, ErrNotFound
	}
	if parentID != "" {
		return nil, errors.New("conversation must be requested for a root task")
	}
	rows, err := s.pool.Query(ctx, `
		with recursive tree(id) as (
			select id from tasks where id=$1 and parent_task_id is null
			union all
			select child.id from tasks child join tree parent on child.parent_task_id=parent.id
		)
		select id,task_id,sender_agent_id,recipient_agent_id,nonce,key_id,kind,coalesce(in_reply_to,''),content,content_sha256,signature,created_at
		from (
			select message.id,message.task_id,message.sender_agent_id,message.recipient_agent_id,message.nonce,message.key_id,message.kind,
			       message.in_reply_to,message.content,message.content_sha256,message.signature,message.created_at
			from agent_messages message join tree on tree.id=message.task_id
			order by message.created_at desc,message.id desc limit $2
		) recent
		order by created_at,id`, rootTaskID, limit)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	messages := make([]AgentMessage, 0)
	for rows.Next() {
		var message AgentMessage
		if err := rows.Scan(&message.ID, &message.TaskID, &message.SenderAgentID, &message.RecipientAgentID, &message.Nonce,
			&message.KeyID, &message.Kind, &message.InReplyTo, &message.Content, &message.ContentHash, &message.Signature, &message.CreatedAt); err != nil {
			s.record(err)
			return nil, err
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	s.record(nil)
	return messages, nil
}

// WaitForAgentReply commits the wait state only after checking for an early
// reply while holding the requester task row lock. A concurrent reply writer
// uses the same row lock before changing awaiting_message to queued.
func (s *PostgresStore) WaitForAgentReply(ctx context.Context, taskID, agentID, requestID string, event AuditEvent) (AgentMessage, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	defer tx.Rollback(ctx)
	rootID, err := s.lockAgentMessageTree(ctx, tx, taskID)
	if err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	var assignedAgentID, taskStatus string
	if err := tx.QueryRow(ctx, `select coalesce(agent_id,'parent-orchestrator'),status from tasks where id=$1 for update`, taskID).Scan(&assignedAgentID, &taskStatus); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return AgentMessage{}, false, ErrNotFound
	} else if err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	if assignedAgentID != agentID || taskStatus != "running" {
		s.record(ErrConflict)
		return AgentMessage{}, false, ErrConflict
	}
	var requestTaskID, requestSenderID, requestKind string
	if err := tx.QueryRow(ctx, `select task_id,sender_agent_id,kind from agent_messages where id=$1`, requestID).Scan(&requestTaskID, &requestSenderID, &requestKind); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return AgentMessage{}, false, ErrNotFound
	} else if err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	if requestKind != "request" || requestTaskID != taskID || requestSenderID != agentID {
		return AgentMessage{}, false, errors.New("only the task that sent a request may wait for its reply")
	}
	var hasUnansweredIncoming bool
	if err := tx.QueryRow(ctx, `
		with recursive tree(id) as (
			select id from tasks where id=$1
			union all
			select child.id from tasks child join tree parent on child.parent_task_id=parent.id
		)
		select exists(
			select 1 from agent_messages incoming
			where incoming.kind='request' and incoming.recipient_agent_id=$2
			  and incoming.task_id in (select id from tree)
			  and not exists(select 1 from agent_messages r where r.kind='reply' and r.in_reply_to=incoming.id)
		)`, rootID, agentID).Scan(&hasUnansweredIncoming); err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	if hasUnansweredIncoming {
		s.record(ErrUnansweredIncomingRequest)
		return AgentMessage{}, false, ErrUnansweredIncomingRequest
	}
	var reply AgentMessage
	err = tx.QueryRow(ctx, `select id,task_id,sender_agent_id,recipient_agent_id,nonce,key_id,kind,coalesce(in_reply_to,''),content,content_sha256,signature,created_at from agent_messages where kind='reply' and in_reply_to=$1 and recipient_agent_id=$2`, requestID, agentID).Scan(
		&reply.ID, &reply.TaskID, &reply.SenderAgentID, &reply.RecipientAgentID,
		&reply.Nonce, &reply.KeyID, &reply.Kind, &reply.InReplyTo,
		&reply.Content, &reply.ContentHash, &reply.Signature, &reply.CreatedAt,
	)
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			s.record(err)
			return AgentMessage{}, false, err
		}
		s.record(nil)
		return reply, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		s.record(err)
		return AgentMessage{}, false, err
	}
	if _, err := tx.Exec(ctx, `update tasks set status='awaiting_message',waiting_for_message_id=$2,waiting_for_agent_message=false,resume_message_id=NULL,updated_at=now() where id=$1 and status='running'`, taskID, requestID); err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	event.Actor, event.TaskID, event.AgentID = agentID, taskID, agentID
	event.Action, event.Decision = "agent.message.waiting", "allow"
	event.Resource, event.Result = requestID, "awaiting_message"
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	s.record(nil)
	return AgentMessage{}, true, nil
}

// WaitForAgentMessage returns the oldest unanswered request in the current
// task tree or atomically parks the recipient task until one is committed.
func (s *PostgresStore) WaitForAgentMessage(ctx context.Context, taskID, agentID string, event AuditEvent) (AgentMessage, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	defer tx.Rollback(ctx)
	rootID, err := s.lockAgentMessageTree(ctx, tx, taskID)
	if err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	var assignedAgentID, taskStatus string
	if err := tx.QueryRow(ctx, `select coalesce(agent_id,'parent-orchestrator'),status from tasks where id=$1 for update`, taskID).Scan(&assignedAgentID, &taskStatus); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return AgentMessage{}, false, ErrNotFound
	} else if err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	if assignedAgentID != agentID || taskStatus != "running" {
		s.record(ErrConflict)
		return AgentMessage{}, false, ErrConflict
	}
	var message AgentMessage
	err = tx.QueryRow(ctx, `
		with recursive tree(id) as (
			select id from tasks where id=$1
			union all
			select child.id from tasks child join tree parent on child.parent_task_id=parent.id
		)
		select m.id,m.task_id,m.sender_agent_id,m.recipient_agent_id,m.nonce,m.key_id,m.kind,coalesce(m.in_reply_to,''),m.content,m.content_sha256,m.signature,m.created_at
		from agent_messages m
		where m.recipient_agent_id=$2 and m.kind='request' and m.task_id in (select id from tree)
		  and not exists(select 1 from agent_messages r where r.kind='reply' and r.in_reply_to=m.id)
		order by m.created_at,m.id limit 1`, rootID, agentID).Scan(
		&message.ID, &message.TaskID, &message.SenderAgentID, &message.RecipientAgentID,
		&message.Nonce, &message.KeyID, &message.Kind, &message.InReplyTo,
		&message.Content, &message.ContentHash, &message.Signature, &message.CreatedAt,
	)
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			s.record(err)
			return AgentMessage{}, false, err
		}
		s.record(nil)
		return message, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		s.record(err)
		return AgentMessage{}, false, err
	}
	var hasUnansweredOutgoing bool
	if err := tx.QueryRow(ctx, `
		with recursive tree(id) as (
			select id from tasks where id=$1
			union all
			select child.id from tasks child join tree parent on child.parent_task_id=parent.id
		)
		select exists(
			select 1 from agent_messages outgoing
			where outgoing.kind='request' and outgoing.sender_agent_id=$2
			  and outgoing.task_id in (select id from tree)
			  and not exists(select 1 from agent_messages r where r.kind='reply' and r.in_reply_to=outgoing.id)
		)`, rootID, agentID).Scan(&hasUnansweredOutgoing); err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	if hasUnansweredOutgoing {
		s.record(ErrUnansweredOutgoingRequest)
		return AgentMessage{}, false, ErrUnansweredOutgoingRequest
	}
	if result, updateErr := tx.Exec(ctx, `update tasks set status='awaiting_message',waiting_for_message_id=NULL,waiting_for_agent_message=true,resume_message_id=NULL,updated_at=now() where id=$1 and status='running'`, taskID); updateErr != nil {
		s.record(updateErr)
		return AgentMessage{}, false, updateErr
	} else if result.RowsAffected() != 1 {
		s.record(ErrConflict)
		return AgentMessage{}, false, ErrConflict
	}
	event.Actor, event.TaskID, event.AgentID = agentID, taskID, agentID
	event.Action, event.Decision = "agent.message.inbox_waiting", "allow"
	event.Resource, event.Result = "task:"+taskID, "awaiting_incoming_request"
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return AgentMessage{}, false, err
	}
	s.record(nil)
	return AgentMessage{}, true, nil
}

func (s *PostgresStore) ListAgentMessagesForAgent(ctx context.Context, agentID, taskID string, limit int) ([]AgentMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(agentID) == "" || strings.TrimSpace(taskID) == "" {
		return nil, errors.New("agent and task identifiers are required")
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var taskExists bool
	if err := s.pool.QueryRow(ctx, `select exists(select 1 from tasks where id=$1)`, taskID).Scan(&taskExists); err != nil {
		s.record(err)
		return nil, err
	}
	if !taskExists {
		return nil, ErrNotFound
	}
	var participant bool
	if err := s.pool.QueryRow(ctx, `
		with recursive ancestors(id,parent_task_id) as (
			select id,parent_task_id from tasks where id=$1
			union
			select parent.id,parent.parent_task_id from tasks parent join ancestors child on parent.id=child.parent_task_id
		), root(id) as (
			select id from ancestors where parent_task_id is null limit 1
		), tree(id,agent_id) as (
			select task.id,coalesce(task.agent_id,'parent-orchestrator') from tasks task join root on root.id=task.id
			union all
			select child.id,coalesce(child.agent_id,'parent-orchestrator') from tasks child join tree parent on child.parent_task_id=parent.id
		)
		select exists(select 1 from tree where agent_id=$2)`, taskID, agentID).Scan(&participant); err != nil {
		s.record(err)
		return nil, err
	}
	if !participant {
		return nil, errors.New("agent is not a participant in the requested task tree")
	}
	rows, err := s.pool.Query(ctx, `
		with recursive ancestors(id,parent_task_id) as (
			select id,parent_task_id from tasks where id=$1
			union
			select parent.id,parent.parent_task_id from tasks parent join ancestors child on parent.id=child.parent_task_id
		), root(id) as (
			select id from ancestors where parent_task_id is null limit 1
		), tree(id) as (
			select id from root
			union all
			select child.id from tasks child join tree parent on child.parent_task_id=parent.id
		)
		select message.id,message.task_id,message.sender_agent_id,message.recipient_agent_id,message.nonce,message.key_id,message.kind,
		       coalesce(message.in_reply_to,''),message.content,message.content_sha256,message.signature,message.created_at
		from agent_messages message join tree on tree.id=message.task_id
		where message.recipient_agent_id=$2
		order by message.created_at desc,message.id desc limit $3`, taskID, agentID, limit)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	messages := make([]AgentMessage, 0)
	for rows.Next() {
		var message AgentMessage
		if err := rows.Scan(&message.ID, &message.TaskID, &message.SenderAgentID, &message.RecipientAgentID, &message.Nonce,
			&message.KeyID, &message.Kind, &message.InReplyTo, &message.Content, &message.ContentHash, &message.Signature, &message.CreatedAt); err != nil {
			s.record(err)
			return nil, err
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	// Query newest-first for bounded storage reads, then return chronological
	// order so an agent can append the messages naturally to its task context.
	for left, right := 0, len(messages)-1; left < right; left, right = left+1, right-1 {
		messages[left], messages[right] = messages[right], messages[left]
	}
	return messages, nil
}

// lockAgentMessageTree serializes all request/reply creation and waiting for
// one task tree without taking the root task row lock. This gives sibling
// communication one lock order (tree lock, then task rows) and avoids a cycle
// with task completion paths that update a child before the parent.
func (s *PostgresStore) lockAgentMessageTree(ctx context.Context, tx pgx.Tx, taskID string) (string, error) {
	rootID, err := s.rootTaskForMessage(ctx, tx, taskID)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, rootID); err != nil {
		return "", err
	}
	return rootID, nil
}

func (s *PostgresStore) rootTaskForMessage(ctx context.Context, tx pgx.Tx, taskID string) (string, error) {
	var rootID string
	err := tx.QueryRow(ctx, `
		with recursive ancestors(id,parent_task_id,path) as (
			select id,parent_task_id,array[id] from tasks where id=$1
			union all
			select parent.id,parent.parent_task_id,ancestors.path || parent.id
			from tasks parent join ancestors on parent.id=ancestors.parent_task_id
			where not parent.id=any(ancestors.path)
		) select id from ancestors where parent_task_id is null limit 1`, taskID).Scan(&rootID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return rootID, err
}

func (s *PostgresStore) rootTaskForUpdate(ctx context.Context, tx pgx.Tx, taskID string) (string, error) {
	var rootID string
	err := tx.QueryRow(ctx, `
		with recursive ancestors(id,parent_task_id) as (
			select id,parent_task_id from tasks where id=$1
			union
			select parent.id,parent.parent_task_id from tasks parent join ancestors child on parent.id=child.parent_task_id
		)
		select id from ancestors where parent_task_id is null limit 1`, taskID).Scan(&rootID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	var lockedRoot string
	if err := tx.QueryRow(ctx, `select id from tasks where id=$1 for update`, rootID).Scan(&lockedRoot); err != nil {
		return "", err
	}
	return lockedRoot, nil
}

func (s *PostgresStore) CreateFileClaimWithAudit(ctx context.Context, claim FileClaim, event AuditEvent) (FileClaim, error) {
	if err := ctx.Err(); err != nil {
		return FileClaim{}, err
	}
	path, err := NormalizeProjectPath(claim.Path)
	if err != nil {
		return FileClaim{}, err
	}
	now := time.Now().UTC()
	claim.Path, claim.ExpiresAt = path, claim.ExpiresAt.UTC()
	if claim.ID == "" || claim.TaskID == "" || claim.AgentID == "" || !claim.ExpiresAt.After(now) || claim.ExpiresAt.After(now.Add(MaxFileClaimLifetime)) {
		return FileClaim{}, errors.New("file claim ID, task, agent and expiry (within 15 minutes) are required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return FileClaim{}, err
	}
	defer tx.Rollback(ctx)
	rootID, err := s.rootTaskForUpdate(ctx, tx, claim.TaskID)
	if err != nil {
		s.record(err)
		return FileClaim{}, err
	}
	var assignedAgentID, taskStatus, agentRole, agentStatus string
	if err := tx.QueryRow(ctx, `
		select coalesce(t.agent_id,''),t.status,a.role,a.status
		from tasks t join agents a on a.id=t.agent_id where t.id=$1`, claim.TaskID).Scan(&assignedAgentID, &taskStatus, &agentRole, &agentStatus); err != nil {
		s.record(err)
		return FileClaim{}, err
	}
	if assignedAgentID != claim.AgentID || taskStatus != "running" || agentRole != "worker" || agentStatus != "active" {
		s.record(ErrConflict)
		return FileClaim{}, ErrConflict
	}
	if claim.RootTaskID != "" && claim.RootTaskID != rootID {
		s.record(ErrConflict)
		return FileClaim{}, ErrConflict
	}
	var overlap bool
	if err := tx.QueryRow(ctx, `
		select exists(select 1 from file_claims
		 where root_task_id=$1 and status='active' and expires_at>now()
		   and (path=$2 or left(path,char_length($2)+1)=$2 || '/' or left($2,char_length(path)+1)=path || '/'))`, rootID, path).Scan(&overlap); err != nil {
		s.record(err)
		return FileClaim{}, err
	}
	if overlap {
		s.record(ErrConflict)
		return FileClaim{}, ErrConflict
	}
	claim.RootTaskID, claim.Status, claim.CreatedAt = rootID, "active", now
	_, err = tx.Exec(ctx, `insert into file_claims(id,root_task_id,task_id,agent_id,path,status,expires_at,created_at) values($1,$2,$3,$4,$5,'active',$6,$7)`, claim.ID, rootID, claim.TaskID, claim.AgentID, path, claim.ExpiresAt, now)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			s.record(ErrConflict)
			return FileClaim{}, ErrConflict
		}
		s.record(err)
		return FileClaim{}, err
	}
	if event.Actor == "" {
		event.Actor = claim.AgentID
	}
	if event.TaskID == "" {
		event.TaskID = claim.TaskID
	}
	if event.AgentID == "" {
		event.AgentID = claim.AgentID
	}
	event.Action, event.Decision = "workspace.file_claimed", "allow"
	event.Resource, event.Result = path, claim.ID
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return FileClaim{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return FileClaim{}, err
	}
	s.record(nil)
	return claim, nil
}

func (s *PostgresStore) ReleaseFileClaimWithAudit(ctx context.Context, claimID, agentID string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	var rootID, taskID, ownerAgentID, filePath string
	var status string
	if err := tx.QueryRow(ctx, `select root_task_id,task_id,agent_id,path,status from file_claims where id=$1 for update`, claimID).Scan(&rootID, &taskID, &ownerAgentID, &filePath, &status); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return ErrNotFound
	} else if err != nil {
		s.record(err)
		return err
	}
	if status != "active" || (event.Actor != "owner" && (agentID == "" || ownerAgentID != agentID || event.Actor != agentID)) {
		s.record(ErrConflict)
		return ErrConflict
	}
	result, err := tx.Exec(ctx, `update file_claims set status='released',released_at=now() where id=$1 and status='active' and expires_at>now()`, claimID)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() != 1 {
		s.record(ErrConflict)
		return ErrConflict
	}
	event.TaskID, event.AgentID = taskID, ownerAgentID
	event.Action, event.Decision = "workspace.file_claim_released", "allow"
	event.Resource, event.Result = filePath, claimID
	if event.Actor == "" {
		event.Actor = ownerAgentID
	}
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return err
	}
	s.record(nil)
	return nil
}

func (s *PostgresStore) FileClaimsForTaskTree(ctx context.Context, taskID string) ([]FileClaim, error) {
	var rootID string
	err := s.pool.QueryRow(ctx, `
		with recursive ancestors(id,parent_task_id) as (
			select id,parent_task_id from tasks where id=$1
			union select p.id,p.parent_task_id from tasks p join ancestors c on p.id=c.parent_task_id
		) select id from ancestors where parent_task_id is null limit 1`, taskID).Scan(&rootID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		s.record(err)
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `select id,root_task_id,task_id,agent_id,path,case when status='active' and expires_at<=now() then 'expired' else status end,expires_at,created_at,released_at from file_claims where root_task_id=$1 order by created_at,id`, rootID)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	claims := make([]FileClaim, 0)
	for rows.Next() {
		var claim FileClaim
		if err := rows.Scan(&claim.ID, &claim.RootTaskID, &claim.TaskID, &claim.AgentID, &claim.Path, &claim.Status, &claim.ExpiresAt, &claim.CreatedAt, &claim.ReleasedAt); err != nil {
			s.record(err)
			return nil, err
		}
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	return claims, nil
}

func (s *PostgresStore) CreateMergeProposalWithAudit(ctx context.Context, proposal MergeProposal, event AuditEvent) (MergeProposal, error) {
	if err := ctx.Err(); err != nil {
		return MergeProposal{}, err
	}
	if proposal.ID == "" || proposal.ClaimID == "" || !sha256DigestPattern.MatchString(proposal.ContentSHA256) || proposal.ArtifactID != "sha256:"+proposal.ContentSHA256 || !validOptionalSHA256(proposal.BaseSHA256) {
		return MergeProposal{}, errors.New("merge proposal requires an immutable SHA-256 artifact reference and optional valid base digest")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return MergeProposal{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, proposal.ArtifactID); err != nil {
		s.record(err)
		return MergeProposal{}, err
	}
	var knownArtifactWithoutActiveOwner bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from sandbox_artifacts where artifact_id=$1)
		and not exists(select 1 from sandbox_artifacts where artifact_id=$1 and status='active')`, proposal.ArtifactID).Scan(&knownArtifactWithoutActiveOwner); err != nil {
		s.record(err)
		return MergeProposal{}, err
	}
	if knownArtifactWithoutActiveOwner {
		s.record(ErrConflict)
		return MergeProposal{}, ErrConflict
	}
	var claim FileClaim
	if err := tx.QueryRow(ctx, `select id,root_task_id,task_id,agent_id,path,status,expires_at,created_at,released_at from file_claims where id=$1 for update`, proposal.ClaimID).Scan(&claim.ID, &claim.RootTaskID, &claim.TaskID, &claim.AgentID, &claim.Path, &claim.Status, &claim.ExpiresAt, &claim.CreatedAt, &claim.ReleasedAt); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return MergeProposal{}, ErrNotFound
	} else if err != nil {
		s.record(err)
		return MergeProposal{}, err
	}
	if claim.Status != "active" || !claim.ExpiresAt.After(time.Now().UTC()) || claim.TaskID != proposal.TaskID || claim.AgentID != proposal.AgentID {
		s.record(ErrConflict)
		return MergeProposal{}, ErrConflict
	}
	var assignedAgentID, taskStatus string
	if err := tx.QueryRow(ctx, `select coalesce(agent_id,''),status from tasks where id=$1`, proposal.TaskID).Scan(&assignedAgentID, &taskStatus); err != nil {
		s.record(err)
		return MergeProposal{}, err
	}
	if assignedAgentID != proposal.AgentID || taskStatus != "running" {
		s.record(ErrConflict)
		return MergeProposal{}, ErrConflict
	}
	var duplicate bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from merge_proposals where claim_id=$1 and status='pending')`, claim.ID).Scan(&duplicate); err != nil {
		s.record(err)
		return MergeProposal{}, err
	}
	if duplicate {
		s.record(ErrConflict)
		return MergeProposal{}, ErrConflict
	}
	proposal.RootTaskID, proposal.TargetPath = claim.RootTaskID, claim.Path
	proposal.Status, proposal.CreatedAt = "pending", time.Now().UTC()
	_, err = tx.Exec(ctx, `insert into merge_proposals(id,root_task_id,task_id,agent_id,claim_id,target_path,artifact_id,content_sha256,base_sha256,status,created_at) values($1,$2,$3,$4,$5,$6,$7,$8,nullif($9,''),'pending',$10)`, proposal.ID, proposal.RootTaskID, proposal.TaskID, proposal.AgentID, proposal.ClaimID, proposal.TargetPath, proposal.ArtifactID, proposal.ContentSHA256, proposal.BaseSHA256, proposal.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			s.record(ErrConflict)
			return MergeProposal{}, ErrConflict
		}
		s.record(err)
		return MergeProposal{}, err
	}
	if event.Actor == "" {
		event.Actor = proposal.AgentID
	}
	if event.TaskID == "" {
		event.TaskID = proposal.TaskID
	}
	if event.AgentID == "" {
		event.AgentID = proposal.AgentID
	}
	event.Action, event.Decision = "workspace.merge_proposed", "allow"
	event.Resource, event.Result = proposal.TargetPath, proposal.ID
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return MergeProposal{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return MergeProposal{}, err
	}
	s.record(nil)
	return proposal, nil
}

func (s *PostgresStore) ReviewMergeProposalWithAudit(ctx context.Context, proposalID, decision, note string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if decision != "approve" && decision != "reject" {
		return errors.New("merge review decision must be approve or reject")
	}
	if len(note) > 1000 {
		return errors.New("merge review note exceeds 1000 bytes")
	}
	if event.Actor != "owner" {
		return errors.New("merge proposal review requires the owner actor")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	status := "approved"
	if decision == "reject" {
		status = "rejected"
	}
	var taskID, agentID, targetPath string
	result, err := tx.Exec(ctx, `update merge_proposals set status=$2,review_note=$3,reviewed_at=now() where id=$1 and status='pending'`, proposalID, status, note)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() != 1 {
		var exists bool
		if queryErr := tx.QueryRow(ctx, `select exists(select 1 from merge_proposals where id=$1)`, proposalID).Scan(&exists); queryErr != nil {
			s.record(queryErr)
			return queryErr
		}
		if !exists {
			s.record(ErrNotFound)
			return ErrNotFound
		}
		s.record(ErrConflict)
		return ErrConflict
	}
	if err := tx.QueryRow(ctx, `select task_id,agent_id,target_path from merge_proposals where id=$1`, proposalID).Scan(&taskID, &agentID, &targetPath); err != nil {
		s.record(err)
		return err
	}
	event.TaskID, event.AgentID = taskID, agentID
	event.Action, event.Decision = "workspace.merge_reviewed", decision
	event.Resource, event.Result = targetPath, proposalID+": "+note
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return err
	}
	s.record(nil)
	return nil
}

func (s *PostgresStore) MergeProposalsForTaskTree(ctx context.Context, taskID string) ([]MergeProposal, error) {
	var rootID string
	err := s.pool.QueryRow(ctx, `
		with recursive ancestors(id,parent_task_id) as (
			select id,parent_task_id from tasks where id=$1
			union select p.id,p.parent_task_id from tasks p join ancestors c on p.id=c.parent_task_id
		) select id from ancestors where parent_task_id is null limit 1`, taskID).Scan(&rootID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		s.record(err)
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `select id,root_task_id,task_id,agent_id,claim_id,target_path,artifact_id,content_sha256,coalesce(base_sha256,''),status,review_note,created_at,reviewed_at,applied_at from merge_proposals where root_task_id=$1 order by created_at,id`, rootID)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	proposals := make([]MergeProposal, 0)
	for rows.Next() {
		var proposal MergeProposal
		if err := rows.Scan(&proposal.ID, &proposal.RootTaskID, &proposal.TaskID, &proposal.AgentID, &proposal.ClaimID, &proposal.TargetPath, &proposal.ArtifactID, &proposal.ContentSHA256, &proposal.BaseSHA256, &proposal.Status, &proposal.ReviewNote, &proposal.CreatedAt, &proposal.ReviewedAt, &proposal.AppliedAt); err != nil {
			s.record(err)
			return nil, err
		}
		proposals = append(proposals, proposal)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	return proposals, nil
}

func (s *PostgresStore) ListMergeProposals(ctx context.Context, before time.Time, beforeID string, limit int) ([]MergeProposal, error) {
	if limit < 1 || limit > 101 || before.IsZero() != (beforeID == "") {
		return nil, errors.New("artifact inventory cursor or page size is invalid")
	}
	var cursorTime any
	if !before.IsZero() {
		cursorTime = before
	}
	rows, err := s.pool.Query(ctx, `
		select id,root_task_id,task_id,agent_id,claim_id,target_path,artifact_id,content_sha256,coalesce(base_sha256,''),status,review_note,created_at,reviewed_at,applied_at
		from merge_proposals
		where $1::timestamptz is null or (created_at,id)<($1::timestamptz,$2::text)
		order by created_at desc,id desc limit $3`, cursorTime, beforeID, limit)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	proposals := make([]MergeProposal, 0)
	for rows.Next() {
		var proposal MergeProposal
		if err := rows.Scan(&proposal.ID, &proposal.RootTaskID, &proposal.TaskID, &proposal.AgentID, &proposal.ClaimID, &proposal.TargetPath, &proposal.ArtifactID, &proposal.ContentSHA256, &proposal.BaseSHA256, &proposal.Status, &proposal.ReviewNote, &proposal.CreatedAt, &proposal.ReviewedAt, &proposal.AppliedAt); err != nil {
			s.record(err)
			return nil, err
		}
		proposals = append(proposals, proposal)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	s.record(nil)
	return proposals, nil
}

func (s *PostgresStore) GetMergeProposal(ctx context.Context, proposalID string) (MergeProposal, bool, error) {
	var proposal MergeProposal
	err := s.pool.QueryRow(ctx, `select id,root_task_id,task_id,agent_id,claim_id,target_path,artifact_id,content_sha256,coalesce(base_sha256,''),status,review_note,created_at,reviewed_at,applied_at from merge_proposals where id=$1`, proposalID).Scan(
		&proposal.ID, &proposal.RootTaskID, &proposal.TaskID, &proposal.AgentID, &proposal.ClaimID, &proposal.TargetPath,
		&proposal.ArtifactID, &proposal.ContentSHA256, &proposal.BaseSHA256, &proposal.Status, &proposal.ReviewNote,
		&proposal.CreatedAt, &proposal.ReviewedAt, &proposal.AppliedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return MergeProposal{}, false, nil
	}
	if err != nil {
		s.record(err)
		return MergeProposal{}, false, err
	}
	return proposal, true, nil
}

func (s *PostgresStore) MarkMergeProposalAppliedWithAudit(ctx context.Context, proposalID string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if event.Actor != "owner" {
		return errors.New("applying a merge proposal requires the owner actor")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	var taskID, agentID, targetPath string
	result, err := tx.Exec(ctx, `update merge_proposals set status='applied',applied_at=now() where id=$1 and status='approved'`, proposalID)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() != 1 {
		var exists bool
		if queryErr := tx.QueryRow(ctx, `select exists(select 1 from merge_proposals where id=$1)`, proposalID).Scan(&exists); queryErr != nil {
			s.record(queryErr)
			return queryErr
		}
		if !exists {
			s.record(ErrNotFound)
			return ErrNotFound
		}
		s.record(ErrConflict)
		return ErrConflict
	}
	if err := tx.QueryRow(ctx, `select task_id,agent_id,target_path from merge_proposals where id=$1`, proposalID).Scan(&taskID, &agentID, &targetPath); err != nil {
		s.record(err)
		return err
	}
	event.TaskID, event.AgentID = taskID, agentID
	event.Action, event.Decision = "workspace.merge_applied", "allow"
	event.Resource, event.Result = targetPath, proposalID
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return err
	}
	s.record(nil)
	return nil
}

func (s *PostgresStore) PendingOutbox(ctx context.Context, limit int) ([]OutboxEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `select id,event_type,task_id,payload,created_at from task_outbox where published_at is null order by created_at,id limit $1`, limit)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	out := make([]OutboxEvent, 0)
	for rows.Next() {
		var event OutboxEvent
		var payload []byte
		if err := rows.Scan(&event.ID, &event.Type, &event.TaskID, &payload, &event.CreatedAt); err != nil {
			s.record(err)
			return nil, err
		}
		if err := json.Unmarshal(payload, &event.Payload); err != nil {
			s.record(err)
			return nil, err
		}
		out = append(out, event)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	return out, nil
}

func (s *PostgresStore) MarkOutboxPublished(ctx context.Context, id, queueID string) error {
	result, err := s.pool.Exec(ctx, `update task_outbox set published_at=now(),queue_id=$2 where id=$1 and published_at is null`, id, queueID)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() == 0 {
		var exists bool
		if queryErr := s.pool.QueryRow(ctx, `select exists(select 1 from task_outbox where id=$1 and published_at is not null)`, id).Scan(&exists); queryErr != nil {
			s.record(queryErr)
			return queryErr
		}
		if !exists {
			return ErrNotFound
		}
	}
	return nil
}
func (s *PostgresStore) HasTask(id string) bool {
	ctx, cancel := s.ctx()
	defer cancel()
	var exists bool
	err := s.pool.QueryRow(ctx, `select exists(select 1 from tasks where id=$1)`, id).Scan(&exists)
	s.record(err)
	return err == nil && exists
}

func (s *PostgresStore) GetTask(id string) (Task, bool) {
	ctx, cancel := s.ctx()
	defer cancel()
	var task Task
	var acceptance, dependencies []byte
	err := s.pool.QueryRow(ctx, `select id,objective,status,coalesce(agent_id,''),coalesce(workspace,''),acceptance,dependencies,coalesce(parent_task_id,''),delegation_depth,coalesce(waiting_for_message_id,''),waiting_for_agent_message,coalesce(resume_message_id,''),claim_generation,created_at,updated_at from tasks where id=$1`, id).Scan(&task.ID, &task.Objective, &task.Status, &task.AgentID, &task.Workspace, &acceptance, &dependencies, &task.ParentTaskID, &task.Depth, &task.WaitingMessageID, &task.WaitingForAgentMessage, &task.ResumeMessageID, &task.ClaimGeneration, &task.CreatedAt, &task.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Task{}, false
	}
	if err != nil {
		s.record(err)
		return Task{}, false
	}
	_ = json.Unmarshal(acceptance, &task.Acceptance)
	_ = json.Unmarshal(dependencies, &task.Dependencies)
	return task, true
}

func (s *PostgresStore) TaskDependenciesSatisfied(ctx context.Context, id string) (bool, error) {
	var taskExists, satisfied bool
	var failedDependency string
	err := s.pool.QueryRow(ctx, `
		select exists(select 1 from tasks where id=$1),
		       coalesce((
		         select d.id
		         from tasks t
		         cross join lateral jsonb_array_elements_text(t.dependencies) dep(dependency_id)
		         join tasks d on d.id=dep.dependency_id
		         where t.id=$1 and d.status in ('rejected','failed')
		         order by d.id limit 1
		       ),''),
		       exists(select 1 from tasks t where t.id=$1) and not exists (
		         select 1
		         from tasks t
		         cross join lateral jsonb_array_elements_text(t.dependencies) dep(dependency_id)
		         left join tasks d on d.id=dep.dependency_id
		         where t.id=$1 and (d.id is null or d.status <> 'completed')
		       )`, id).Scan(&taskExists, &failedDependency, &satisfied)
	if err != nil {
		s.record(err)
		return false, err
	}
	if !taskExists {
		return false, ErrNotFound
	}
	if failedDependency != "" {
		return false, fmt.Errorf("%w: %s", ErrDependencyFailed, failedDependency)
	}
	return satisfied, nil
}

func (s *PostgresStore) MarkTaskFailedWithAudit(ctx context.Context, id, reason string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(reason) > 1000 {
		return errors.New("task failure reason exceeds 1000 bytes")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := s.lockAgentMessageTree(ctx, tx, id); err != nil {
		s.record(err)
		return err
	}
	var parentID, agentID string
	if err := tx.QueryRow(ctx, `select coalesce(parent_task_id,''),coalesce(agent_id,'') from tasks where id=$1`, id).Scan(&parentID, &agentID); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return ErrNotFound
	} else if err != nil {
		s.record(err)
		return err
	}
	var parentAgentID, parentStatus string
	if parentID != "" {
		if err := tx.QueryRow(ctx, `select coalesce(agent_id,''),status from tasks where id=$1 for update`, parentID).Scan(&parentAgentID, &parentStatus); err != nil {
			s.record(err)
			return err
		}
	}
	result, err := tx.Exec(ctx, `update tasks set status='failed',updated_at=now() where id=$1 and status in ('queued','running')`, id)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() != 1 {
		s.record(ErrConflict)
		return ErrConflict
	}
	if event.Actor == "" {
		event.Actor = "system"
	}
	if event.TaskID == "" {
		event.TaskID = id
	}
	if event.AgentID == "" {
		event.AgentID = agentID
	}
	if event.Action == "" {
		event.Action = "task.failed"
	}
	event.Decision, event.Result = "deny", reason
	if event.Resource == "" {
		event.Resource = parentID
	}
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	if parentID != "" && parentStatus == "awaiting_children" {
		resume, resumeErr := tx.Exec(ctx, `update tasks p set status='queued',updated_at=now() where p.id=$1 and p.status='awaiting_children' and not exists(select 1 from tasks c where c.parent_task_id=p.id and c.status not in ('completed','rejected','failed'))`, parentID)
		if resumeErr != nil {
			s.record(resumeErr)
			return resumeErr
		}
		if resume.RowsAffected() == 1 {
			resumeID := newID()
			payload, _ := json.Marshal(map[string]any{"parent_task_id": parentID, "failed_child_id": id})
			if _, resumeErr = tx.Exec(ctx, `insert into task_outbox(id,event_type,task_id,payload,created_at) values($1,'task.resume',$2,$3,now())`, resumeID, parentID, payload); resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
			if resumeErr = insertAuditTx(ctx, tx, AuditEvent{ID: newID(), Actor: "system", TaskID: parentID, AgentID: parentAgentID, Action: "task.resume_queued", Decision: "allow", Resource: id, Result: resumeID, CreatedAt: time.Now().UTC()}); resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return err
	}
	s.record(nil)
	return nil
}

func (s *PostgresStore) ClaimTask(id string, staleBefore time.Time) bool {
	ctx, cancel := s.ctx()
	defer cancel()
	result, err := s.pool.Exec(ctx, `
		update tasks t set status='running', waiting_for_message_id=NULL, waiting_for_agent_message=false, claim_generation=claim_generation+1, updated_at=now()
		where t.id=$1
		  and (t.status='queued' or (t.status='running' and t.updated_at < $2))
		  and not exists (
			select 1
			from jsonb_array_elements_text(t.dependencies) dep(dependency_id)
			left join tasks d on d.id=dep.dependency_id
			where d.id is null or d.status <> 'completed'
		  )`, id, staleBefore)
	s.record(err)
	return err == nil && result.RowsAffected() == 1
}

func (s *PostgresStore) VerifyTaskWithAudit(ctx context.Context, id, decision, note string, event AuditEvent) error {
	decision = strings.TrimSpace(decision)
	if decision != "accept" && decision != "reject" {
		return errors.New("verification decision must be accept or reject")
	}
	if len(note) > 1000 {
		return errors.New("verification note exceeds 1000 bytes")
	}
	status := "completed"
	if decision == "reject" {
		status = "rejected"
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := s.lockAgentMessageTree(ctx, tx, id); err != nil {
		s.record(err)
		return err
	}
	var parentID string
	if err := tx.QueryRow(ctx, `select coalesce(parent_task_id,'') from tasks where id=$1`, id).Scan(&parentID); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return ErrNotFound
	} else if err != nil {
		s.record(err)
		return err
	}
	var parentAgentID string
	var parentStatus string
	if parentID != "" {
		if err := tx.QueryRow(ctx, `select coalesce(agent_id,''),status from tasks where id=$1 for update`, parentID).Scan(&parentAgentID, &parentStatus); err != nil {
			s.record(err)
			return err
		}
	}
	result, err := tx.Exec(ctx, `update tasks set status=$2,updated_at=now() where id=$1 and status='awaiting_verification'`, id, status)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() != 1 {
		var exists bool
		if queryErr := tx.QueryRow(ctx, `select exists(select 1 from tasks where id=$1)`, id).Scan(&exists); queryErr != nil {
			s.record(queryErr)
			return queryErr
		}
		if !exists {
			s.record(ErrNotFound)
			return ErrNotFound
		}
		s.record(ErrConflict)
		return ErrConflict
	}
	if event.Actor == "" {
		event.Actor = "owner"
	}
	if event.TaskID == "" {
		event.TaskID = id
	}
	if event.Action == "" {
		event.Action = "task.verified"
	}
	event.Decision = decision
	event.Result = note
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	if parentID != "" && parentStatus == "awaiting_children" {
		resumeResult, resumeErr := tx.Exec(ctx, `update tasks p set status='queued',updated_at=now() where p.id=$1 and p.status='awaiting_children' and not exists(select 1 from tasks c where c.parent_task_id=p.id and c.status not in ('completed','rejected','failed'))`, parentID)
		if resumeErr != nil {
			s.record(resumeErr)
			return resumeErr
		}
		if resumeResult.RowsAffected() == 1 {
			resumeID := newID()
			resumePayload, _ := json.Marshal(map[string]any{"parent_task_id": parentID, "completed_child_id": id})
			if _, resumeErr = tx.Exec(ctx, `insert into task_outbox(id,event_type,task_id,payload,created_at) values($1,'task.resume',$2,$3,now())`, resumeID, parentID, resumePayload); resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
			if resumeErr = insertAuditTx(ctx, tx, AuditEvent{ID: newID(), Actor: "system", TaskID: parentID, AgentID: parentAgentID, Action: "task.resume_queued", Decision: "allow", Resource: id, Result: resumeID, CreatedAt: time.Now().UTC()}); resumeErr != nil {
				s.record(resumeErr)
				return resumeErr
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return err
	}
	s.record(nil)
	return nil
}

func (s *PostgresStore) UpdateTaskStatus(id, status string) bool {
	ctx, cancel := s.ctx()
	defer cancel()
	result, err := s.pool.Exec(ctx, `update tasks set status=$2, updated_at=now() where id=$1`, id, status)
	s.record(err)
	return err == nil && result.RowsAffected() == 1
}

func (s *PostgresStore) RequeueRunningTask(id string) bool {
	ctx, cancel := s.ctx()
	defer cancel()
	result, err := s.pool.Exec(ctx, `update tasks set status='queued',updated_at=now() where id=$1 and status='running'`, id)
	s.record(err)
	return err == nil && result.RowsAffected() == 1
}

// CompleteTaskWithMemory commits the worker result and the task's transition
// together so a crash cannot leave a durable result attached to a queued task
// or a completed task without its result.
func (s *PostgresStore) CompleteTaskWithMemory(id string, memory MemoryRecord) error {
	return s.CompleteTaskWithMemoryAndAudit(context.Background(), id, memory, AuditEvent{})
}

func (s *PostgresStore) CompleteTaskWithMemoryAndAudit(ctx context.Context, id string, memory MemoryRecord, event AuditEvent) error {
	return s.CompleteTaskWithMemoryAndAuditStatus(ctx, id, memory, event, "awaiting_verification")
}

func (s *PostgresStore) CompleteTaskWithMemoryAndAuditStatus(ctx context.Context, id string, memory MemoryRecord, event AuditEvent, nextStatus string) error {
	if nextStatus != "awaiting_verification" && nextStatus != "awaiting_children" {
		return errors.New("task result status must be awaiting_verification or awaiting_children")
	}
	if memory.Scope != "task-private" || memory.SourceTask != id {
		return errors.New("task result memory must be scoped to its source task")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	// Delegation locks the same parent row FOR UPDATE before checking that it
	// is still running and inserting a child. Take that lock before inspecting
	// children here so a concurrent delegation cannot slip between the worker
	// snapshot and the parent completion transition.
	var currentStatus string
	if err := tx.QueryRow(ctx, `select status from tasks where id=$1 for update`, id).Scan(&currentStatus); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return ErrNotFound
	} else if err != nil {
		s.record(err)
		return err
	}
	if currentStatus != "running" {
		s.record(ErrConflict)
		return ErrConflict
	}
	var hasChildren, hasPendingChildren bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from tasks where parent_task_id=$1), exists(select 1 from tasks where parent_task_id=$1 and status not in ('completed','rejected','failed'))`, id).Scan(&hasChildren, &hasPendingChildren); err != nil {
		s.record(err)
		return err
	}
	if nextStatus == "awaiting_children" && !hasChildren {
		return errors.New("awaiting_children requires at least one child task")
	}
	if hasPendingChildren {
		nextStatus = "awaiting_children"
	}
	_, err = tx.Exec(ctx, `insert into memory_records(id,scope,category,content,creator,source_task,confidence,version,provenance,status,created_at,updated_at) values($1,$2,$3,$4,$5,nullif($6,''),$7,$8,$9,$10,$11,$12)`, memory.ID, memory.Scope, memory.Category, memory.Content, memory.Creator, memory.SourceTask, memory.Confidence, memory.Version, memory.Provenance, memory.Status, memory.CreatedAt, memory.UpdatedAt)
	if err != nil {
		s.record(err)
		return err
	}
	result, err := tx.Exec(ctx, `update tasks set status=$2,waiting_for_message_id=NULL,waiting_for_agent_message=false,resume_message_id=NULL,updated_at=now() where id=$1 and status='running'`, id, nextStatus)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() != 1 {
		s.record(ErrConflict)
		return ErrConflict
	}
	if event.Action != "" {
		if event.TaskID == "" {
			event.TaskID = id
		}
		if event.Resource == "" {
			event.Resource = memory.ID
		}
		if err := insertAuditTx(ctx, tx, event); err != nil {
			s.record(err)
			return err
		}
	}
	if nextStatus == "awaiting_children" {
		var pending bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from tasks where parent_task_id=$1 and status not in ('completed','rejected','failed'))`, id).Scan(&pending); err != nil {
			s.record(err)
			return err
		}
		if !pending {
			if _, err := tx.Exec(ctx, `update tasks set status='queued',updated_at=now() where id=$1 and status='awaiting_children'`, id); err != nil {
				s.record(err)
				return err
			}
			resumeID := newID()
			payload, _ := json.Marshal(map[string]any{"parent_task_id": id, "completed_child_id": id})
			if _, err := tx.Exec(ctx, `insert into task_outbox(id,event_type,task_id,payload,created_at) values($1,'task.resume',$2,$3,now())`, resumeID, id, payload); err != nil {
				s.record(err)
				return err
			}
			if err := insertAuditTx(ctx, tx, AuditEvent{ID: newID(), Actor: "system", TaskID: id, AgentID: memory.Creator, Action: "task.resume_queued", Decision: "allow", Resource: id, Result: resumeID, CreatedAt: time.Now().UTC()}); err != nil {
				s.record(err)
				return err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return err
	}
	s.record(nil)
	return nil
}

func (s *PostgresStore) Approvals() []ApprovalRequest {
	ctx, cancel := s.ctx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `select id,agent_id,task_id,tool,operation,arguments,resources,risk,preview,action_fingerprint,policy_version,status,decision_note,expires_at,created_at,decided_at,used_at from approvals order by created_at desc`)
	if err != nil {
		s.record(err)
		return nil
	}
	defer rows.Close()
	out := []ApprovalRequest{}
	for rows.Next() {
		var a ApprovalRequest
		var arguments, resources []byte
		if err := rows.Scan(&a.ID, &a.AgentID, &a.TaskID, &a.Tool, &a.Operation, &arguments, &resources, &a.Risk, &a.Preview, &a.ActionFingerprint, &a.PolicyVersion, &a.Status, &a.DecisionNote, &a.ExpiresAt, &a.CreatedAt, &a.DecidedAt, &a.UsedAt); err != nil {
			s.record(err)
			return nil
		}
		_ = json.Unmarshal(arguments, &a.Arguments)
		_ = json.Unmarshal(resources, &a.Resources)
		out = append(out, a)
	}
	return out
}
func (s *PostgresStore) GetApproval(id string) (ApprovalRequest, bool) {
	ctx, cancel := s.ctx()
	defer cancel()
	var a ApprovalRequest
	var arguments, resources []byte
	err := s.pool.QueryRow(ctx, `select id,agent_id,task_id,tool,operation,arguments,resources,risk,preview,action_fingerprint,policy_version,status,decision_note,expires_at,created_at,decided_at,used_at from approvals where id=$1`, id).Scan(&a.ID, &a.AgentID, &a.TaskID, &a.Tool, &a.Operation, &arguments, &resources, &a.Risk, &a.Preview, &a.ActionFingerprint, &a.PolicyVersion, &a.Status, &a.DecisionNote, &a.ExpiresAt, &a.CreatedAt, &a.DecidedAt, &a.UsedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ApprovalRequest{}, false
	}
	if err != nil {
		s.record(err)
		return ApprovalRequest{}, false
	}
	_ = json.Unmarshal(arguments, &a.Arguments)
	_ = json.Unmarshal(resources, &a.Resources)
	return a, true
}
func (s *PostgresStore) PutApproval(a ApprovalRequest) {
	arguments, _ := json.Marshal(a.Arguments)
	resources, _ := json.Marshal(a.Resources)
	ctx, cancel := s.ctx()
	defer cancel()
	_, err := s.pool.Exec(ctx, `insert into approvals(id,agent_id,task_id,tool,operation,arguments,resources,risk,preview,action_fingerprint,policy_version,status,decision_note,expires_at,created_at,decided_at,used_at) values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17) on conflict(id) do update set status=excluded.status,decision_note=excluded.decision_note,decided_at=excluded.decided_at,used_at=excluded.used_at`, a.ID, a.AgentID, a.TaskID, a.Tool, a.Operation, arguments, resources, a.Risk, a.Preview, a.ActionFingerprint, a.PolicyVersion, a.Status, a.DecisionNote, a.ExpiresAt, a.CreatedAt, a.DecidedAt, a.UsedAt)
	s.record(err)
}

func (s *PostgresStore) PutApprovalWithAudit(ctx context.Context, a ApprovalRequest, event AuditEvent) error {
	arguments, err := json.Marshal(a.Arguments)
	if err != nil {
		return err
	}
	resources, err := json.Marshal(a.Resources)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `insert into approvals(id,agent_id,task_id,tool,operation,arguments,resources,risk,preview,action_fingerprint,policy_version,status,decision_note,expires_at,created_at,decided_at,used_at) values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17) on conflict(id) do update set status=excluded.status,decision_note=excluded.decision_note,decided_at=excluded.decided_at,used_at=excluded.used_at`, a.ID, a.AgentID, a.TaskID, a.Tool, a.Operation, arguments, resources, a.Risk, a.Preview, a.ActionFingerprint, a.PolicyVersion, a.Status, a.DecisionNote, a.ExpiresAt, a.CreatedAt, a.DecidedAt, a.UsedAt)
	if err != nil {
		s.record(err)
		return err
	}
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	err = tx.Commit(ctx)
	s.record(err)
	return err
}

func (s *PostgresStore) ConsumeApprovalWithAudit(ctx context.Context, id, fingerprint string, now time.Time, event AuditEvent) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	result, err := tx.Exec(ctx, `update approvals set status='consumed', used_at=$3 where id=$1 and action_fingerprint=$2 and status='approved' and used_at is null and expires_at > $3`, id, fingerprint, now)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrConflict
	}
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	err = tx.Commit(ctx)
	s.record(err)
	return err
}

func insertAuditTx(ctx context.Context, tx pgx.Tx, event AuditEvent) error {
	if event.ID == "" {
		event.ID = newID()
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}
	_, err := tx.Exec(ctx, `insert into audit_events(id,actor,task_id,agent_id,action,resource,decision,approval_id,result,created_at) values($1,$2,nullif($3,''),nullif($4,''),$5,nullif($6,''),$7,nullif($8,''),$9,$10)`, event.ID, event.Actor, event.TaskID, event.AgentID, event.Action, event.Resource, event.Decision, event.ApprovalID, event.Result, event.CreatedAt)
	return err
}

func (s *PostgresStore) ConsumeApproval(id, fingerprint string, now time.Time) error {
	ctx, cancel := s.ctx()
	defer cancel()
	return s.ConsumeApprovalWithAudit(ctx, id, fingerprint, now, AuditEvent{Actor: "system", Action: "approval.consumed", Decision: "allow", ApprovalID: id, Result: "authorized-once"})
}

func (s *PostgresStore) Memory() []MemoryRecord {
	ctx, cancel := s.ctx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `select id,scope,category,content,creator,coalesce(source_task,''),confidence,version,coalesce(provenance,''),status,created_at,updated_at from memory_records order by updated_at desc`)
	if err != nil {
		s.record(err)
		return nil
	}
	defer rows.Close()
	out := []MemoryRecord{}
	for rows.Next() {
		var m MemoryRecord
		if err := rows.Scan(&m.ID, &m.Scope, &m.Category, &m.Content, &m.Creator, &m.SourceTask, &m.Confidence, &m.Version, &m.Provenance, &m.Status, &m.CreatedAt, &m.UpdatedAt); err != nil {
			s.record(err)
			return nil
		}
		out = append(out, m)
	}
	return out
}
func (s *PostgresStore) PutMemory(m MemoryRecord) {
	ctx, cancel := s.ctx()
	defer cancel()
	_, err := s.pool.Exec(ctx, `insert into memory_records(id,scope,category,content,creator,source_task,confidence,version,provenance,status,created_at,updated_at) values($1,$2,$3,$4,$5,nullif($6,''),$7,$8,$9,$10,$11,$12) on conflict(id) do update set content=excluded.content,version=excluded.version,updated_at=excluded.updated_at`, m.ID, m.Scope, m.Category, m.Content, m.Creator, m.SourceTask, m.Confidence, m.Version, m.Provenance, m.Status, m.CreatedAt, m.UpdatedAt)
	s.record(err)
}
func (s *PostgresStore) PutMemoryWithAudit(ctx context.Context, m MemoryRecord, event AuditEvent) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `insert into memory_records(id,scope,category,content,creator,source_task,confidence,version,provenance,status,created_at,updated_at) values($1,$2,$3,$4,$5,nullif($6,''),$7,$8,$9,$10,$11,$12) on conflict(id) do update set content=excluded.content,version=excluded.version,updated_at=excluded.updated_at`, m.ID, m.Scope, m.Category, m.Content, m.Creator, m.SourceTask, m.Confidence, m.Version, m.Provenance, m.Status, m.CreatedAt, m.UpdatedAt)
	if err == nil {
		if event.Resource == "" {
			event.Resource = m.ID
		}
		err = insertAuditTx(ctx, tx, event)
	}
	if err != nil {
		s.record(err)
		return err
	}
	err = tx.Commit(ctx)
	s.record(err)
	return err
}
func (s *PostgresStore) DeleteMemory(id string) bool {
	ctx, cancel := s.ctx()
	defer cancel()
	result, err := s.pool.Exec(ctx, `delete from memory_records where id=$1`, id)
	s.record(err)
	return err == nil && result.RowsAffected() > 0
}
func (s *PostgresStore) DeleteMemoryWithAudit(ctx context.Context, id string, event AuditEvent) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	result, err := tx.Exec(ctx, `delete from memory_records where id=$1`, id)
	if err != nil {
		s.record(err)
		return false, err
	}
	if result.RowsAffected() == 0 {
		return false, nil
	}
	if event.Resource == "" {
		event.Resource = id
	}
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return false, err
	}
	err = tx.Commit(ctx)
	s.record(err)
	return err == nil, err
}
func (s *PostgresStore) SearchMemory(query string, scopes ...string) []MemoryRecord {
	records := s.Memory()
	allowed := map[string]bool{}
	for _, scope := range scopes {
		allowed[scope] = true
	}
	out := []MemoryRecord{}
	needle := strings.ToLower(query)
	for _, m := range records {
		if len(allowed) > 0 && !allowed[m.Scope] {
			continue
		}
		if needle == "" || strings.Contains(strings.ToLower(m.Content), needle) || strings.Contains(strings.ToLower(m.Category), needle) {
			out = append(out, m)
		}
	}
	return out
}

func (s *PostgresStore) Skills() []Skill {
	ctx, cancel := s.ctx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `select id,name,source_url,commit_sha,version,content_hash,security_status,compatibility,created_at from skills order by created_at desc`)
	if err != nil {
		s.record(err)
		return nil
	}
	defer rows.Close()
	out := []Skill{}
	for rows.Next() {
		var skill Skill
		if err := rows.Scan(&skill.ID, &skill.Name, &skill.SourceURL, &skill.CommitSHA, &skill.Version, &skill.ContentHash, &skill.SecurityStatus, &skill.Compatibility, &skill.CreatedAt); err != nil {
			s.record(err)
			return nil
		}
		out = append(out, skill)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil
	}
	s.record(nil)
	return out
}
func (s *PostgresStore) PutSkill(skill Skill) {
	ctx, cancel := s.ctx()
	defer cancel()
	_, err := s.pool.Exec(ctx, `insert into skills(id,name,source_url,commit_sha,version,content_hash,security_status,compatibility,created_at) values($1,$2,$3,$4,$5,$6,$7,$8,$9) on conflict(id) do update set security_status=excluded.security_status,compatibility=excluded.compatibility`, skill.ID, skill.Name, skill.SourceURL, skill.CommitSHA, skill.Version, skill.ContentHash, skill.SecurityStatus, skill.Compatibility, skill.CreatedAt)
	s.record(err)
}
func (s *PostgresStore) PutSkillWithAudit(ctx context.Context, skill Skill, event AuditEvent) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `insert into skills(id,name,source_url,commit_sha,version,content_hash,security_status,compatibility,created_at) values($1,$2,$3,$4,$5,$6,$7,$8,$9) on conflict(id) do update set security_status=excluded.security_status,compatibility=excluded.compatibility`, skill.ID, skill.Name, skill.SourceURL, skill.CommitSHA, skill.Version, skill.ContentHash, skill.SecurityStatus, skill.Compatibility, skill.CreatedAt)
	if err == nil {
		if event.Resource == "" {
			event.Resource = skill.ID
		}
		err = insertAuditTx(ctx, tx, event)
	}
	if err != nil {
		s.record(err)
		return err
	}
	err = tx.Commit(ctx)
	s.record(err)
	return err
}
func (s *PostgresStore) Permissions() []ToolPermission {
	ctx, cancel := s.ctx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `select agent_id,tool,resource,operation,effect,approval_required from permissions`)
	if err != nil {
		s.record(err)
		return nil
	}
	defer rows.Close()
	out := []ToolPermission{}
	for rows.Next() {
		var p ToolPermission
		if err := rows.Scan(&p.AgentID, &p.Tool, &p.Resource, &p.Operation, &p.Effect, &p.Approval); err != nil {
			s.record(err)
			return nil
		}
		out = append(out, p)
	}
	return out
}
func (s *PostgresStore) SetPermission(p ToolPermission) {
	ctx, cancel := s.ctx()
	defer cancel()
	_, err := s.pool.Exec(ctx, `insert into permissions(agent_id,tool,resource,operation,effect,approval_required) values($1,$2,$3,$4,$5,$6) on conflict(agent_id,tool,resource,operation) do update set effect=excluded.effect, approval_required=excluded.approval_required, policy_version=permissions.policy_version+1`, p.AgentID, p.Tool, p.Resource, p.Operation, p.Effect, p.Approval)
	s.record(err)
}

func (s *PostgresStore) SetPermissionWithAudit(ctx context.Context, p ToolPermission, event AuditEvent) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `insert into permissions(agent_id,tool,resource,operation,effect,approval_required) values($1,$2,$3,$4,$5,$6) on conflict(agent_id,tool,resource,operation) do update set effect=excluded.effect, approval_required=excluded.approval_required, policy_version=permissions.policy_version+1`, p.AgentID, p.Tool, p.Resource, p.Operation, p.Effect, p.Approval); err != nil {
		s.record(err)
		return err
	}
	if event.ID == "" {
		event.ID = newID()
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}
	if _, err = tx.Exec(ctx, `insert into audit_events(id,actor,task_id,agent_id,action,resource,decision,approval_id,result,created_at) values($1,$2,nullif($3,''),nullif($4,''),$5,nullif($6,''),$7,nullif($8,''),$9,$10)`, event.ID, event.Actor, event.TaskID, event.AgentID, event.Action, event.Resource, event.Decision, event.ApprovalID, event.Result, event.CreatedAt); err != nil {
		s.record(err)
		return err
	}
	err = tx.Commit(ctx)
	s.record(err)
	return err
}

func (s *PostgresStore) GlobalPolicyState(ctx context.Context) (bool, uint64, error) {
	var enabled bool
	var version int64
	err := s.pool.QueryRow(ctx, `select enabled,version from control_policy_state where state_key='global-kill'`).Scan(&enabled, &version)
	if err != nil {
		s.record(err)
		return true, 0, err
	}
	return enabled, uint64(version), nil
}

func (s *PostgresStore) SetGlobalPolicyStateWithAudit(ctx context.Context, enabled bool, event AuditEvent) (uint64, error) {
	if event.Actor == "" || event.Action == "" || event.Decision == "" {
		return 0, errors.New("policy audit actor, action and decision are required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var version int64
	err = tx.QueryRow(ctx, `update control_policy_state set enabled=$1,version=version+1,updated_at=now() where state_key='global-kill' returning version`, enabled).Scan(&version)
	if err == nil {
		err = insertAuditTx(ctx, tx, event)
	}
	if err != nil {
		s.record(err)
		return 0, err
	}
	err = tx.Commit(ctx)
	s.record(err)
	return uint64(version), err
}

func (s *PostgresStore) AgentRevocationState(ctx context.Context, agentID string) (bool, error) {
	if agentID == "" {
		return true, errors.New("agent ID is required")
	}
	var revoked bool
	err := s.pool.QueryRow(ctx, `select enabled from control_policy_state where state_key=$1`, "agent-revoked:"+agentID).Scan(&revoked)
	if err != nil {
		s.record(err)
		return true, err
	}
	return revoked, nil
}

func (s *PostgresStore) SetAgentRevocationStateWithAudit(ctx context.Context, agentID string, revoked bool, event AuditEvent) error {
	if agentID == "" || event.Actor == "" || event.Action == "" || event.Decision == "" {
		return errors.New("agent policy state and audit fields are required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `update control_policy_state set enabled=$1,version=version+1,updated_at=now() where state_key=$2`, revoked, "agent-revoked:"+agentID)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	if err == nil {
		err = insertAuditTx(ctx, tx, event)
	}
	if err != nil {
		s.record(err)
		return err
	}
	err = tx.Commit(ctx)
	s.record(err)
	return err
}

func (s *PostgresStore) AuditEvents() []AuditEvent {
	ctx, cancel := s.ctx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `select id,actor,coalesce(task_id,''),coalesce(agent_id,''),action,coalesce(resource,''),decision,coalesce(approval_id,''),result,created_at from audit_events order by created_at desc`)
	if err != nil {
		s.record(err)
		return nil
	}
	defer rows.Close()
	out := []AuditEvent{}
	for rows.Next() {
		var e AuditEvent
		if err := rows.Scan(&e.ID, &e.Actor, &e.TaskID, &e.AgentID, &e.Action, &e.Resource, &e.Decision, &e.ApprovalID, &e.Result, &e.CreatedAt); err != nil {
			s.record(err)
			return nil
		}
		out = append(out, e)
	}
	return out
}

// AuditEventsForTaskTree returns a chronological bounded window of audit
// events belonging only to the selected root conversation.
func (s *PostgresStore) AuditEventsForTaskTree(ctx context.Context, rootTaskID string, limit int) ([]AuditEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rootTaskID) == "" {
		return nil, errors.New("root task identifier is required")
	}
	if limit <= 0 || limit > 10000 {
		limit = 5001
	}
	rows, err := s.pool.Query(ctx, `
		with recursive tree(id) as (
			select id from tasks where id=$1 and parent_task_id is null
			union all
			select child.id from tasks child join tree parent on child.parent_task_id=parent.id
		), recent as (
			select e.id,e.actor,coalesce(e.task_id,'') as task_id,coalesce(e.agent_id,'') as agent_id,e.action,coalesce(e.resource,'') as resource,e.decision,
			       coalesce(e.approval_id,'') as approval_id,e.result,e.created_at
			from audit_events e join tree on tree.id=e.task_id
			order by e.created_at desc,e.id desc limit $2
		)
		select id,actor,coalesce(task_id,''),coalesce(agent_id,''),action,coalesce(resource,''),decision,coalesce(approval_id,''),result,created_at
		from recent order by created_at,id`, rootTaskID, limit)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	events := make([]AuditEvent, 0)
	for rows.Next() {
		var event AuditEvent
		if err := rows.Scan(&event.ID, &event.Actor, &event.TaskID, &event.AgentID, &event.Action, &event.Resource, &event.Decision, &event.ApprovalID, &event.Result, &event.CreatedAt); err != nil {
			s.record(err)
			return nil, err
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	if len(events) == 0 {
		var exists bool
		var parentID string
		if err := s.pool.QueryRow(ctx, `select exists(select 1 from tasks where id=$1),coalesce((select parent_task_id from tasks where id=$1),'')`, rootTaskID).Scan(&exists, &parentID); err != nil {
			s.record(err)
			return nil, err
		}
		if !exists {
			return nil, ErrNotFound
		}
		if parentID != "" {
			return nil, errors.New("conversation must be requested for a root task")
		}
	}
	s.record(nil)
	return events, nil
}

// TaskOutputsForTaskTree returns the newest active private output per task
// with one query, rather than issuing one database round trip per child.
func (s *PostgresStore) TaskOutputsForTaskTree(ctx context.Context, rootTaskID string, limit int) ([]MemoryRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rootTaskID) == "" {
		return nil, errors.New("root task identifier is required")
	}
	if limit <= 0 || limit > 2000 {
		limit = 1001
	}
	rows, err := s.pool.Query(ctx, `
		with recursive tree(id) as (
			select id from tasks where id=$1 and parent_task_id is null
			union all
			select child.id from tasks child join tree parent on child.parent_task_id=parent.id
		), latest as (
			select distinct on (m.source_task) m.id,m.scope,m.category,m.content,m.creator,coalesce(m.source_task,'') as source_task,m.confidence,m.version,
			       coalesce(m.provenance,'') as provenance,m.status,m.created_at,m.updated_at
			from memory_records m join tree on tree.id=m.source_task
			where m.scope='task-private' and m.category='agent-output' and m.status='active'
			order by m.source_task,m.updated_at desc,m.id desc
		)
		select id,scope,category,content,creator,source_task,confidence,version,provenance,status,created_at,updated_at
		from latest order by updated_at,id limit $2`, rootTaskID, limit)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	outputs := make([]MemoryRecord, 0)
	for rows.Next() {
		var record MemoryRecord
		if err := rows.Scan(&record.ID, &record.Scope, &record.Category, &record.Content, &record.Creator, &record.SourceTask, &record.Confidence, &record.Version, &record.Provenance, &record.Status, &record.CreatedAt, &record.UpdatedAt); err != nil {
			s.record(err)
			return nil, err
		}
		outputs = append(outputs, record)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	if len(outputs) == 0 {
		var exists bool
		var parentID string
		if err := s.pool.QueryRow(ctx, `select exists(select 1 from tasks where id=$1),coalesce((select parent_task_id from tasks where id=$1),'')`, rootTaskID).Scan(&exists, &parentID); err != nil {
			s.record(err)
			return nil, err
		}
		if !exists {
			return nil, ErrNotFound
		}
		if parentID != "" {
			return nil, errors.New("conversation must be requested for a root task")
		}
	}
	s.record(nil)
	return outputs, nil
}

func (s *PostgresStore) AppendAudit(e AuditEvent) {
	if e.ID == "" {
		e.ID = newID()
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	ctx, cancel := s.ctx()
	defer cancel()
	_, err := s.pool.Exec(ctx, `insert into audit_events(id,actor,task_id,agent_id,action,resource,decision,approval_id,result,created_at) values($1,$2,nullif($3,''),nullif($4,''),$5,nullif($6,''),$7,nullif($8,''),$9,$10)`, e.ID, e.Actor, e.TaskID, e.AgentID, e.Action, e.Resource, e.Decision, e.ApprovalID, e.Result, e.CreatedAt)
	s.record(err)
}

func (s *PostgresStore) AppendAuditContext(ctx context.Context, e AuditEvent) error {
	if e.ID == "" {
		e.ID = newID()
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	_, err := s.pool.Exec(ctx, `insert into audit_events(id,actor,task_id,agent_id,action,resource,decision,approval_id,result,created_at) values($1,$2,nullif($3,''),nullif($4,''),$5,nullif($6,''),$7,nullif($8,''),$9,$10)`, e.ID, e.Actor, e.TaskID, e.AgentID, e.Action, e.Resource, e.Decision, e.ApprovalID, e.Result, e.CreatedAt)
	s.record(err)
	return err
}

func (s *PostgresStore) AppendAuditOnceContext(ctx context.Context, e AuditEvent) error {
	if e.ID == "" {
		return errors.New("idempotent audit event requires an ID")
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	_, err := s.pool.Exec(ctx, `insert into audit_events(id,actor,task_id,agent_id,action,resource,decision,approval_id,result,created_at) values($1,$2,nullif($3,''),nullif($4,''),$5,nullif($6,''),$7,nullif($8,''),$9,$10) on conflict(id) do nothing`, e.ID, e.Actor, e.TaskID, e.AgentID, e.Action, e.Resource, e.Decision, e.ApprovalID, e.Result, e.CreatedAt)
	s.record(err)
	return err
}

func (s *PostgresStore) ListEvidenceSources(ctx context.Context, limit, offset int) ([]evidence.Source, error) {
	rows, err := s.pool.Query(ctx, `select id,query,url,provider,title,passage,content_hash,retrieved_at,claims from evidence_sources order by retrieved_at desc,id limit $1 offset $2`, limit, offset)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	out := make([]evidence.Source, 0)
	for rows.Next() {
		var source evidence.Source
		var claims []byte
		if err := rows.Scan(&source.ID, &source.Query, &source.URL, &source.Provider, &source.Title, &source.Passage, &source.ContentHash, &source.RetrievedAt, &claims); err != nil {
			s.record(err)
			return nil, err
		}
		if err := json.Unmarshal(claims, &source.Claims); err != nil {
			s.record(err)
			return nil, err
		}
		out = append(out, source)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	return out, nil
}

func (s *PostgresStore) PutEvidenceSource(ctx context.Context, source evidence.Source) error {
	claims, err := json.Marshal(source.Claims)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `insert into evidence_sources(id,query,url,provider,title,passage,content_hash,retrieved_at,claims) values($1,$2,$3,$4,$5,$6,$7,$8,$9) on conflict(id) do nothing`, source.ID, source.Query, source.URL, source.Provider, source.Title, source.Passage, source.ContentHash, source.RetrievedAt, claims)
	s.record(err)
	return err
}

func (s *PostgresStore) PutEvidenceSourceWithAudit(ctx context.Context, source evidence.Source, event evidence.AuditEvent) error {
	claims, err := json.Marshal(source.Claims)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `insert into evidence_sources(id,query,url,provider,title,passage,content_hash,retrieved_at,claims) values($1,$2,$3,$4,$5,$6,$7,$8,$9) on conflict(id) do nothing`, source.ID, source.Query, source.URL, source.Provider, source.Title, source.Passage, source.ContentHash, source.RetrievedAt, claims)
	if err != nil {
		s.record(err)
		return err
	}
	audit := AuditEvent{ID: newID(), Actor: event.Actor, Action: event.Action, Resource: event.Resource, Decision: event.Decision, Result: event.Result, CreatedAt: time.Now().UTC()}
	_, err = tx.Exec(ctx, `insert into audit_events(id,actor,action,resource,decision,result,created_at) values($1,$2,$3,nullif($4,''),$5,$6,$7)`, audit.ID, audit.Actor, audit.Action, audit.Resource, audit.Decision, audit.Result, audit.CreatedAt)
	if err != nil {
		s.record(err)
		return err
	}
	err = tx.Commit(ctx)
	s.record(err)
	return err
}

func (s *PostgresStore) GetEvidenceSource(ctx context.Context, id string) (evidence.Source, bool, error) {
	var source evidence.Source
	var claims []byte
	err := s.pool.QueryRow(ctx, `select id,query,url,provider,title,passage,content_hash,retrieved_at,claims from evidence_sources where id=$1`, id).Scan(&source.ID, &source.Query, &source.URL, &source.Provider, &source.Title, &source.Passage, &source.ContentHash, &source.RetrievedAt, &claims)
	if errors.Is(err, pgx.ErrNoRows) {
		return evidence.Source{}, false, nil
	}
	if err != nil {
		s.record(err)
		return evidence.Source{}, false, err
	}
	if err := json.Unmarshal(claims, &source.Claims); err != nil {
		s.record(err)
		return evidence.Source{}, false, err
	}
	return source, true, nil
}

func (s *PostgresStore) DeleteEvidenceSource(ctx context.Context, id string) (bool, error) {
	var deletedID string
	err := s.pool.QueryRow(ctx, `delete from evidence_sources where id=$1 returning id`, id).Scan(&deletedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		s.record(err)
		return false, err
	}
	return true, nil
}

func (s *PostgresStore) DeleteEvidenceSourceWithAudit(ctx context.Context, id string, event AuditEvent) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var deletedID string
	if err := tx.QueryRow(ctx, `delete from evidence_sources where id=$1 returning id`, id).Scan(&deletedID); errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	} else if err != nil {
		s.record(err)
		return false, err
	}
	if event.ID == "" {
		event.ID = newID()
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}
	_, err = tx.Exec(ctx, `insert into audit_events(id,actor,task_id,agent_id,action,resource,decision,approval_id,result,created_at) values($1,$2,nullif($3,''),nullif($4,''),$5,nullif($6,''),$7,nullif($8,''),$9,$10)`, event.ID, event.Actor, event.TaskID, event.AgentID, event.Action, event.Resource, event.Decision, event.ApprovalID, event.Result, event.CreatedAt)
	if err != nil {
		s.record(err)
		return false, err
	}
	err = tx.Commit(ctx)
	s.record(err)
	if err != nil {
		return false, err
	}
	return true, nil
}

var _ Repository = (*PostgresStore)(nil)
