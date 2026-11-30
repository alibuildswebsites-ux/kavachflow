-- PostgreSQL production schema. The local binary uses an in-memory store until
-- a DATABASE_URL is explicitly configured and migrations are run.
CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Runtime and migrator identities are group roles. Production login roles are
-- provisioned separately and granted membership by the database operator.
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kavachflow_runtime') THEN
    EXECUTE 'CREATE ROLE kavachflow_runtime NOLOGIN NOSUPERUSER NOBYPASSRLS';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kavachflow_migrator') THEN
    EXECUTE 'CREATE ROLE kavachflow_migrator NOLOGIN NOSUPERUSER NOBYPASSRLS';
  END IF;
END
$$;

CREATE TABLE IF NOT EXISTS schema_migrations (
  version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS agents (
  id text PRIMARY KEY, name text NOT NULL, role text NOT NULL,
  status text NOT NULL, model text NOT NULL, policy_version bigint NOT NULL DEFAULT 1,
  config jsonb NOT NULL DEFAULT '{}'::jsonb, created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS tasks (
  id text PRIMARY KEY, objective text NOT NULL, status text NOT NULL,
  agent_id text REFERENCES agents(id), workspace text, acceptance jsonb NOT NULL DEFAULT '[]',
  dependencies jsonb NOT NULL DEFAULT '[]',
  parent_task_id text REFERENCES tasks(id), delegation_depth integer NOT NULL DEFAULT 0,
  waiting_for_message_id text, waiting_for_agent_message boolean NOT NULL DEFAULT false, resume_message_id text,
  claim_generation bigint NOT NULL DEFAULT 0 CHECK (claim_generation >= 0),
  created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT tasks_dependencies_array_check CHECK (jsonb_typeof(dependencies) = 'array'),
  CONSTRAINT tasks_delegation_depth_check CHECK (delegation_depth BETWEEN 0 AND 2),
  CONSTRAINT tasks_parent_depth_check CHECK ((parent_task_id IS NULL AND delegation_depth = 0) OR (parent_task_id IS NOT NULL AND delegation_depth > 0))
);
CREATE INDEX IF NOT EXISTS tasks_parent_task_idx ON tasks(parent_task_id,created_at) WHERE parent_task_id IS NOT NULL;
CREATE TABLE IF NOT EXISTS agent_manifests (
  task_id text PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
  parent_task_id text NOT NULL REFERENCES tasks(id),
  agent_id text NOT NULL REFERENCES agents(id),
  issuer_agent_id text NOT NULL REFERENCES agents(id),
  key_id text NOT NULL,
  nonce text NOT NULL UNIQUE,
  manifest jsonb NOT NULL,
  signature bytea NOT NULL CHECK (octet_length(signature) = 64),
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS agent_messages (
  id text PRIMARY KEY, task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  sender_agent_id text NOT NULL REFERENCES agents(id), recipient_agent_id text NOT NULL REFERENCES agents(id),
  nonce text NOT NULL UNIQUE, key_id text NOT NULL,
  kind text NOT NULL DEFAULT 'coordination' CHECK (kind IN ('coordination','result','blocker','review_request','request','reply')),
  in_reply_to text REFERENCES agent_messages(id),
  content text NOT NULL CHECK (length(content) BETWEEN 1 AND 4000),
  content_sha256 char(64) NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
  signature bytea NOT NULL CHECK (octet_length(signature) = 64), created_at timestamptz NOT NULL DEFAULT now(),
  CHECK (sender_agent_id <> recipient_agent_id),
  CHECK ((kind = 'reply' AND in_reply_to IS NOT NULL) OR (kind <> 'reply' AND in_reply_to IS NULL))
);
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='tasks'::regclass AND conname='tasks_waiting_message_fk') THEN
    ALTER TABLE tasks ADD CONSTRAINT tasks_waiting_message_fk FOREIGN KEY (waiting_for_message_id) REFERENCES agent_messages(id);
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='tasks'::regclass AND conname='tasks_resume_message_fk') THEN
    ALTER TABLE tasks ADD CONSTRAINT tasks_resume_message_fk FOREIGN KEY (resume_message_id) REFERENCES agent_messages(id);
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='tasks'::regclass AND conname='tasks_wait_status_check') THEN
    ALTER TABLE tasks ADD CONSTRAINT tasks_wait_status_check CHECK ((status = 'awaiting_message' AND ((waiting_for_message_id IS NOT NULL AND waiting_for_agent_message = false) OR (waiting_for_message_id IS NULL AND waiting_for_agent_message = true))) OR (status <> 'awaiting_message' AND waiting_for_message_id IS NULL AND waiting_for_agent_message = false));
  END IF;
END
$$;
CREATE INDEX IF NOT EXISTS tasks_waiting_message_idx ON tasks(waiting_for_message_id) WHERE status='awaiting_message';
CREATE INDEX IF NOT EXISTS tasks_inbox_waiter_idx ON tasks(agent_id,updated_at) WHERE status='awaiting_message' AND waiting_for_agent_message=true;
CREATE UNIQUE INDEX IF NOT EXISTS agent_messages_one_reply_per_request_idx ON agent_messages(in_reply_to) WHERE kind='reply';
CREATE INDEX IF NOT EXISTS agent_messages_inbox_idx ON agent_messages(recipient_agent_id,task_id,created_at,id);
CREATE INDEX IF NOT EXISTS agent_messages_task_idx ON agent_messages(task_id,created_at,id);
CREATE TABLE IF NOT EXISTS file_claims (
  id text PRIMARY KEY, root_task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, agent_id text NOT NULL REFERENCES agents(id),
  path text NOT NULL CHECK (length(path) BETWEEN 1 AND 512), status text NOT NULL CHECK (status IN ('active','released')),
  expires_at timestamptz NOT NULL, created_at timestamptz NOT NULL DEFAULT now(), released_at timestamptz
);
CREATE INDEX IF NOT EXISTS file_claims_root_expiry_idx ON file_claims(root_task_id,status,expires_at);
CREATE INDEX IF NOT EXISTS file_claims_agent_task_idx ON file_claims(agent_id,task_id,created_at);
CREATE TABLE IF NOT EXISTS merge_proposals (
  id text PRIMARY KEY, root_task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, agent_id text NOT NULL REFERENCES agents(id),
  claim_id text NOT NULL REFERENCES file_claims(id), target_path text NOT NULL CHECK (length(target_path) BETWEEN 1 AND 512),
  artifact_id text NOT NULL CHECK (artifact_id ~ '^sha256:[a-f0-9]{64}$'),
  content_sha256 char(64) NOT NULL CHECK (content_sha256 ~ '^[a-f0-9]{64}$'),
  base_sha256 char(64) CHECK (base_sha256 IS NULL OR base_sha256 ~ '^[a-f0-9]{64}$'),
  status text NOT NULL CHECK (status IN ('pending','approved','rejected','applied')), review_note text,
  created_at timestamptz NOT NULL DEFAULT now(), reviewed_at timestamptz, applied_at timestamptz,
  CHECK (artifact_id = 'sha256:' || content_sha256)
);
CREATE INDEX IF NOT EXISTS merge_proposals_root_status_idx ON merge_proposals(root_task_id,status,created_at);
CREATE INDEX IF NOT EXISTS merge_proposals_claim_idx ON merge_proposals(claim_id,created_at);
CREATE UNIQUE INDEX IF NOT EXISTS merge_proposals_one_pending_per_claim_idx ON merge_proposals(claim_id) WHERE status='pending';
CREATE TABLE IF NOT EXISTS sandbox_artifacts (
  id text PRIMARY KEY, task_id text NOT NULL REFERENCES tasks(id), agent_id text NOT NULL REFERENCES agents(id),
  artifact_id text NOT NULL CHECK (artifact_id ~ '^sha256:[a-f0-9]{64}$'), name text NOT NULL CHECK (length(name) BETWEEN 1 AND 512),
  sha256 char(64) NOT NULL CHECK (sha256 ~ '^[a-f0-9]{64}$'), size bigint NOT NULL CHECK (size BETWEEN 0 AND 1073741824),
  status text NOT NULL CHECK (status IN ('active','deleting','deleted')), created_at timestamptz NOT NULL DEFAULT now(),
  CHECK (artifact_id = 'sha256:' || sha256)
);
CREATE INDEX IF NOT EXISTS sandbox_artifacts_inventory_idx ON sandbox_artifacts(created_at DESC,id DESC) WHERE status='active';
CREATE INDEX IF NOT EXISTS sandbox_artifacts_lifecycle_idx ON sandbox_artifacts(created_at,id) WHERE status IN ('active','deleting');
CREATE INDEX IF NOT EXISTS sandbox_artifacts_task_idx ON sandbox_artifacts(task_id,created_at DESC,id DESC);
CREATE TABLE IF NOT EXISTS sandbox_orphan_artifact_deletions (
  artifact_id text PRIMARY KEY CHECK (artifact_id ~ '^sha256:[a-f0-9]{64}$'),
  size bigint NOT NULL CHECK (size BETWEEN 0 AND 1073741824),
  status text NOT NULL CHECK (status IN ('deleting','deleted','preserved')),
  created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS task_worktrees (
  task_id text PRIMARY KEY REFERENCES tasks(id), agent_id text NOT NULL REFERENCES agents(id),
  path text NOT NULL UNIQUE CHECK (length(path) BETWEEN 1 AND 4096), repository_root text NOT NULL CHECK (length(repository_root) BETWEEN 1 AND 4096),
  base_commit char(40) NOT NULL CHECK (base_commit ~ '^[a-f0-9]{40}$'), status text NOT NULL CHECK (status IN ('active','removed')),
  created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS agent_manifests_parent_idx ON agent_manifests(parent_task_id,created_at);
CREATE TABLE IF NOT EXISTS task_outbox (
  id text PRIMARY KEY, event_type text NOT NULL, task_id text NOT NULL REFERENCES tasks(id),
  payload jsonb NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
  published_at timestamptz, queue_id text
);
CREATE INDEX IF NOT EXISTS task_outbox_pending_idx ON task_outbox(created_at,id) WHERE published_at IS NULL;
CREATE TABLE IF NOT EXISTS permissions (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), agent_id text NOT NULL REFERENCES agents(id),
  tool text NOT NULL, resource text NOT NULL, operation text NOT NULL,
  effect text NOT NULL CHECK (effect IN ('allow','deny')), approval_required boolean NOT NULL DEFAULT false,
  policy_version bigint NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX IF NOT EXISTS permissions_scope_unique ON permissions(agent_id, tool, resource, operation);
CREATE TABLE IF NOT EXISTS approvals (
  id text PRIMARY KEY, agent_id text NOT NULL, task_id text NOT NULL, tool text NOT NULL,
  operation text NOT NULL,
  arguments jsonb NOT NULL, resources jsonb NOT NULL DEFAULT '[]', risk text NOT NULL,
  preview text NOT NULL, action_fingerprint text NOT NULL UNIQUE, policy_version bigint NOT NULL,
  status text NOT NULL, decision_note text, expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(), decided_at timestamptz, used_at timestamptz
);
CREATE TABLE IF NOT EXISTS memory_records (
  id text PRIMARY KEY, scope text NOT NULL, category text NOT NULL, content text NOT NULL,
  creator text NOT NULL, source_task text, confidence double precision NOT NULL,
  version integer NOT NULL DEFAULT 1, provenance text, status text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS memory_records_search_idx ON memory_records USING gin (to_tsvector('simple', content));
CREATE TABLE IF NOT EXISTS skills (
  id text PRIMARY KEY, name text NOT NULL, source_url text NOT NULL, commit_sha text NOT NULL,
  version text NOT NULL, content_hash text NOT NULL, security_status text NOT NULL,
  compatibility text NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS audit_events (
  id text PRIMARY KEY, actor text NOT NULL, task_id text, agent_id text, action text NOT NULL,
  resource text, decision text NOT NULL, approval_id text, result text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS evidence_sources (
  id text PRIMARY KEY, query text NOT NULL DEFAULT '', url text NOT NULL,
  provider text NOT NULL, title text NOT NULL DEFAULT '', passage text NOT NULL,
  content_hash text NOT NULL, retrieved_at timestamptz NOT NULL,
  claims jsonb NOT NULL DEFAULT '[]'::jsonb
);
CREATE INDEX IF NOT EXISTS evidence_sources_retrieved_idx ON evidence_sources(retrieved_at DESC);
CREATE TABLE IF NOT EXISTS control_policy_state (
  state_key text PRIMARY KEY, enabled boolean NOT NULL,
  version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- ADK durable session service tables. Schema changes are versioned in
-- migrations; API/worker runtime roles do not run GORM AutoMigrate.
CREATE TABLE IF NOT EXISTS sessions (
  app_name text NOT NULL, user_id text NOT NULL, id text NOT NULL, state jsonb,
  create_time timestamptz(6), update_time timestamptz(6),
  PRIMARY KEY (app_name, user_id, id)
);
CREATE TABLE IF NOT EXISTS events (
  id text NOT NULL, app_name text NOT NULL, user_id text NOT NULL, session_id text NOT NULL,
  invocation_id text, author text, actions bytea,
  long_running_tool_ids_json jsonb, routes_json jsonb, output_json jsonb,
  node_info_json jsonb, requested_input_json jsonb, branch text, isolation_scope text,
  timestamp timestamptz(6), content jsonb, grounding_metadata jsonb,
  custom_metadata jsonb, usage_metadata jsonb, citation_metadata jsonb,
  input_transcription jsonb, output_transcription jsonb, partial boolean,
  turn_complete boolean, error_code text, error_message text, interrupted boolean,
  PRIMARY KEY (id, app_name, user_id, session_id),
  CONSTRAINT events_session_fk FOREIGN KEY (app_name, user_id, session_id)
    REFERENCES sessions (app_name, user_id, id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS app_states (
  app_name text PRIMARY KEY, state jsonb, update_time timestamptz(6)
);
CREATE TABLE IF NOT EXISTS user_states (
  app_name text NOT NULL, user_id text NOT NULL, state jsonb, update_time timestamptz(6),
  PRIMARY KEY (app_name, user_id)
);

INSERT INTO agents(id,name,role,status,model,policy_version,config)
VALUES
  ('owner','Owner','owner','active','human',1,'{}'::jsonb),
  ('parent-orchestrator','Parent Orchestrator','orchestrator','paused','gemini-3.5-flash-lite',1,
   '{"tools":["search_web","open_url","extract_page","discover_skills","install_skill","delegate_task","send_agent_message","read_agent_messages","wait_agent_reply","claim_workspace_file","release_workspace_file","propose_artifact_merge"],"memory_scopes":["owner-global","workspace"]}'::jsonb)
ON CONFLICT (id) DO NOTHING;
INSERT INTO control_policy_state(state_key, enabled, version)
VALUES ('global-kill', false, 1)
ON CONFLICT (state_key) DO NOTHING;
INSERT INTO control_policy_state(state_key, enabled, version)
SELECT 'agent-revoked:' || id, false, 1 FROM agents
ON CONFLICT (state_key) DO NOTHING;
INSERT INTO permissions(agent_id,tool,resource,operation,effect,approval_required)
VALUES
  ('parent-orchestrator','send_agent_message','agent:*','send','allow',false),
  ('parent-orchestrator','read_agent_messages','task:*','read','allow',false),
  ('parent-orchestrator','wait_agent_reply','agent:*','wait','allow',false),
  ('parent-orchestrator','search_web','public-web','read','allow',false),
  ('parent-orchestrator','open_url','public-web','read','allow',false),
  ('parent-orchestrator','discover_skills','github-skills','discover','allow',false),
  ('parent-orchestrator','install_skill','github-skills','install','allow',false),
  ('parent-orchestrator','delegate_task','task:*','delegate','allow',false)
ON CONFLICT (agent_id,tool,resource,operation) DO NOTHING;

-- Policies use database role membership rather than a user-settable GUC.
ALTER TABLE agents ENABLE ROW LEVEL SECURITY;
ALTER TABLE tasks ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_manifests ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE file_claims ENABLE ROW LEVEL SECURITY;
ALTER TABLE merge_proposals ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox_artifacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE permissions ENABLE ROW LEVEL SECURITY;
ALTER TABLE approvals ENABLE ROW LEVEL SECURITY;
ALTER TABLE memory_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE skills ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE agents FORCE ROW LEVEL SECURITY;
ALTER TABLE tasks FORCE ROW LEVEL SECURITY;
ALTER TABLE agent_manifests FORCE ROW LEVEL SECURITY;
ALTER TABLE agent_messages FORCE ROW LEVEL SECURITY;
ALTER TABLE file_claims FORCE ROW LEVEL SECURITY;
ALTER TABLE merge_proposals FORCE ROW LEVEL SECURITY;
ALTER TABLE sandbox_artifacts FORCE ROW LEVEL SECURITY;
ALTER TABLE permissions FORCE ROW LEVEL SECURITY;
ALTER TABLE approvals FORCE ROW LEVEL SECURITY;
ALTER TABLE memory_records FORCE ROW LEVEL SECURITY;
ALTER TABLE skills FORCE ROW LEVEL SECURITY;
ALTER TABLE audit_events FORCE ROW LEVEL SECURITY;
ALTER TABLE schema_migrations ENABLE ROW LEVEL SECURITY;
ALTER TABLE schema_migrations FORCE ROW LEVEL SECURITY;
ALTER TABLE task_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE task_outbox FORCE ROW LEVEL SECURITY;
ALTER TABLE evidence_sources ENABLE ROW LEVEL SECURITY;
ALTER TABLE evidence_sources FORCE ROW LEVEL SECURITY;
ALTER TABLE control_policy_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE control_policy_state FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS agents_runtime ON agents;
DROP POLICY IF EXISTS agents_control_plane ON agents;
CREATE POLICY agents_runtime ON agents TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS tasks_runtime ON tasks;
DROP POLICY IF EXISTS tasks_control_plane ON tasks;
CREATE POLICY tasks_runtime ON tasks TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS permissions_runtime ON permissions;
DROP POLICY IF EXISTS permissions_control_plane ON permissions;
CREATE POLICY permissions_runtime ON permissions TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS approvals_runtime ON approvals;
DROP POLICY IF EXISTS approvals_control_plane ON approvals;
CREATE POLICY approvals_runtime ON approvals TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS memory_runtime ON memory_records;
DROP POLICY IF EXISTS memory_control_plane ON memory_records;
CREATE POLICY memory_runtime ON memory_records TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS skills_runtime ON skills;
DROP POLICY IF EXISTS skills_control_plane ON skills;
CREATE POLICY skills_runtime ON skills TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS audit_runtime_read ON audit_events;
DROP POLICY IF EXISTS audit_read_insert ON audit_events;
CREATE POLICY audit_runtime_read ON audit_events FOR SELECT TO kavachflow_runtime, kavachflow_migrator USING (true);
DROP POLICY IF EXISTS audit_runtime_append ON audit_events;
DROP POLICY IF EXISTS audit_append ON audit_events;
CREATE POLICY audit_runtime_append ON audit_events FOR INSERT TO kavachflow_runtime, kavachflow_migrator WITH CHECK (true);
DROP POLICY IF EXISTS schema_migrations_runtime ON schema_migrations;
DROP POLICY IF EXISTS schema_migrations_control_plane ON schema_migrations;
CREATE POLICY schema_migrations_runtime ON schema_migrations TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS task_outbox_runtime ON task_outbox;
CREATE POLICY task_outbox_runtime ON task_outbox TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS evidence_sources_runtime ON evidence_sources;
CREATE POLICY evidence_sources_runtime ON evidence_sources TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS control_policy_state_runtime ON control_policy_state;
CREATE POLICY control_policy_state_runtime ON control_policy_state TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS sandbox_artifacts_runtime ON sandbox_artifacts;
CREATE POLICY sandbox_artifacts_runtime ON sandbox_artifacts TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS sandbox_orphan_artifact_deletions_runtime ON sandbox_orphan_artifact_deletions;
CREATE POLICY sandbox_orphan_artifact_deletions_runtime ON sandbox_orphan_artifact_deletions TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS task_worktrees_runtime ON task_worktrees;
CREATE POLICY task_worktrees_runtime ON task_worktrees TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
GRANT USAGE ON SCHEMA public TO kavachflow_runtime, kavachflow_migrator;
GRANT SELECT, INSERT, UPDATE, DELETE ON agents, tasks, permissions, approvals, memory_records, skills TO kavachflow_runtime;
GRANT SELECT, INSERT ON agent_manifests TO kavachflow_runtime;
GRANT SELECT, INSERT ON agent_messages TO kavachflow_runtime;
GRANT SELECT, INSERT, UPDATE ON file_claims, merge_proposals TO kavachflow_runtime;
GRANT SELECT, INSERT ON sandbox_artifacts TO kavachflow_runtime;
GRANT UPDATE (status) ON sandbox_artifacts TO kavachflow_runtime;
GRANT SELECT, INSERT ON sandbox_orphan_artifact_deletions TO kavachflow_runtime;
GRANT UPDATE (status,updated_at) ON sandbox_orphan_artifact_deletions TO kavachflow_runtime;
GRANT SELECT, INSERT ON task_worktrees TO kavachflow_runtime;
GRANT UPDATE (status, updated_at) ON task_worktrees TO kavachflow_runtime;
GRANT SELECT, INSERT ON audit_events TO kavachflow_runtime;
GRANT SELECT ON schema_migrations TO kavachflow_runtime;
GRANT SELECT, INSERT, UPDATE ON task_outbox TO kavachflow_runtime;
GRANT SELECT, INSERT, DELETE ON evidence_sources TO kavachflow_runtime;
GRANT UPDATE (id) ON evidence_sources TO kavachflow_runtime;
GRANT SELECT, INSERT, UPDATE ON control_policy_state TO kavachflow_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON sessions, events, app_states, user_states TO kavachflow_runtime;
GRANT ALL ON agents, tasks, permissions, approvals, memory_records, skills, audit_events, schema_migrations, task_outbox, evidence_sources, control_policy_state, agent_manifests, agent_messages, file_claims, merge_proposals, sandbox_artifacts, sandbox_orphan_artifact_deletions, task_worktrees TO kavachflow_migrator;
GRANT ALL ON sessions, events, app_states, user_states TO kavachflow_migrator;
