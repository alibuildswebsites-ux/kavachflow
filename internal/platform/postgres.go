package platform

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kavachflow/kavachflow/internal/evidence"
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
			('memory_records'), ('skills'), ('audit_events'), ('task_outbox'), ('evidence_sources'), ('control_policy_state')
		)
		select count(*) filter (where c.oid is not null) = 10
		   and count(*) filter (where c.relrowsecurity and c.relforcerowsecurity) = 10
		   and to_regclass('public.task_outbox') is not null
		   and to_regclass('public.evidence_sources') is not null
		   and to_regclass('public.control_policy_state') is not null
		   and exists (select 1 from schema_migrations where version = '007-canonical-policy-state')
			   and exists (select 1 from schema_migrations where version = '009-task-dependency-arrays')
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
	var runtimeMember, migratorMember, databaseCreate, schemaCreate, ownsAppObjects bool
	err := s.pool.QueryRow(ctx, `select current_user, r.rolsuper, r.rolbypassrls,
		r.rolcreaterole, r.rolcreatedb, r.rolreplication,
		pg_has_role(current_user, 'kavachflow_runtime', 'USAGE'),
		pg_has_role(current_user, 'kavachflow_migrator', 'USAGE'),
		has_database_privilege(current_user, current_database(), 'CREATE'),
		has_schema_privilege(current_user, 'public', 'CREATE'),
		exists (
			select 1 from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname = 'public'
			  and c.relname = any(array['agents','tasks','permissions','approvals','memory_records','skills','audit_events','schema_migrations','task_outbox','evidence_sources','control_policy_state'])
			  and (c.relowner = r.oid or pg_has_role(current_user, c.relowner, 'MEMBER'))
		)
		from pg_roles r where r.rolname = current_user`).Scan(&username, &superuser, &bypassRLS, &createRole, &createDB, &replication, &runtimeMember, &migratorMember, &databaseCreate, &schemaCreate, &ownsAppObjects)
	s.record(err)
	if err != nil {
		return err
	}
	if superuser || bypassRLS || createRole || createDB || replication {
		return errors.New("database runtime role has privileged PostgreSQL attributes")
	}
	if !runtimeMember || migratorMember {
		return errors.New("database runtime role must inherit kavachflow_runtime and not kavachflow_migrator")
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
			Tools        []string `json:"tools"`
			MemoryScopes []string `json:"memory_scopes"`
		}
		_ = json.Unmarshal(config, &extra)
		a.Tools = extra.Tools
		a.MemoryScopes = extra.MemoryScopes
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
	}
	return out
}
func (s *PostgresStore) CreateAgent(a Agent) Agent {
	a.ID = newID()
	a.Status = "paused"
	a.CreatedAt = time.Now().UTC()
	a.UpdatedAt = a.CreatedAt
	config, _ := json.Marshal(map[string]any{"tools": a.Tools, "memory_scopes": a.MemoryScopes})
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
	a.ID = newID()
	a.Status = "paused"
	a.CreatedAt = time.Now().UTC()
	a.UpdatedAt = a.CreatedAt
	config, err := json.Marshal(map[string]any{"tools": a.Tools, "memory_scopes": a.MemoryScopes})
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
	rows, err := s.pool.Query(ctx, `select id,objective,status,coalesce(agent_id,''),coalesce(workspace,''),acceptance,dependencies,created_at,updated_at from tasks order by created_at desc`)
	if err != nil {
		s.record(err)
		return nil
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		var t Task
		var acceptance, dependencies []byte
		if err := rows.Scan(&t.ID, &t.Objective, &t.Status, &t.AgentID, &t.Workspace, &acceptance, &dependencies, &t.CreatedAt, &t.UpdatedAt); err != nil {
			s.record(err)
			return nil
		}
		_ = json.Unmarshal(acceptance, &t.Acceptance)
		_ = json.Unmarshal(dependencies, &t.Dependencies)
		out = append(out, t)
	}
	return out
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
	_, err := s.pool.Exec(ctx, `insert into tasks(id,objective,status,agent_id,workspace,acceptance,dependencies,created_at,updated_at) values($1,$2,$3,nullif($4,''),nullif($5,''),$6,$7,$8,$9)`, t.ID, t.Objective, t.Status, t.AgentID, t.Workspace, acceptance, dependencies, t.CreatedAt, t.UpdatedAt)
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
	_, err = tx.Exec(ctx, `insert into tasks(id,objective,status,agent_id,workspace,acceptance,dependencies,created_at,updated_at) values($1,$2,$3,nullif($4,''),nullif($5,''),$6,$7,$8,$9)`, t.ID, t.Objective, t.Status, t.AgentID, t.Workspace, acceptance, dependencies, t.CreatedAt, t.UpdatedAt)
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
	err := s.pool.QueryRow(ctx, `select id,objective,status,coalesce(agent_id,''),coalesce(workspace,''),acceptance,dependencies,created_at,updated_at from tasks where id=$1`, id).Scan(&task.ID, &task.Objective, &task.Status, &task.AgentID, &task.Workspace, &acceptance, &dependencies, &task.CreatedAt, &task.UpdatedAt)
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
	var satisfied bool
	err := s.pool.QueryRow(ctx, `
		select exists(select 1 from tasks t where t.id=$1)
		   and not exists (
			select 1
			from tasks t
			cross join lateral jsonb_array_elements_text(t.dependencies) dep(dependency_id)
			left join tasks d on d.id=dep.dependency_id
			where t.id=$1 and (d.id is null or d.status <> 'completed')
		   )`, id).Scan(&satisfied)
	if err != nil {
		s.record(err)
		return false, err
	}
	return satisfied, nil
}

func (s *PostgresStore) ClaimTask(id string, staleBefore time.Time) bool {
	ctx, cancel := s.ctx()
	defer cancel()
	result, err := s.pool.Exec(ctx, `
		update tasks t set status='running', updated_at=now()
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
	if memory.Scope != "task-private" || memory.SourceTask != id {
		return errors.New("task result memory must be scoped to its source task")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `insert into memory_records(id,scope,category,content,creator,source_task,confidence,version,provenance,status,created_at,updated_at) values($1,$2,$3,$4,$5,nullif($6,''),$7,$8,$9,$10,$11,$12)`, memory.ID, memory.Scope, memory.Category, memory.Content, memory.Creator, memory.SourceTask, memory.Confidence, memory.Version, memory.Provenance, memory.Status, memory.CreatedAt, memory.UpdatedAt)
	if err != nil {
		s.record(err)
		return err
	}
	result, err := tx.Exec(ctx, `update tasks set status='awaiting_verification',updated_at=now() where id=$1 and status='running'`, id)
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
