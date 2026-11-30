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
  dependencies jsonb NOT NULL DEFAULT '[]', created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT tasks_dependencies_array_check CHECK (jsonb_typeof(dependencies) = 'array')
);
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

INSERT INTO agents(id,name,role,status,model,policy_version,config)
VALUES
  ('owner','Owner','owner','active','human',1,'{}'::jsonb),
  ('parent-orchestrator','Parent Orchestrator','orchestrator','paused','configurable',1,
   '{"tools":["search_web","open_url","extract_page"],"memory_scopes":["owner-global","workspace"]}'::jsonb)
ON CONFLICT (id) DO NOTHING;
INSERT INTO control_policy_state(state_key, enabled, version)
VALUES ('global-kill', false, 1)
ON CONFLICT (state_key) DO NOTHING;
INSERT INTO control_policy_state(state_key, enabled, version)
SELECT 'agent-revoked:' || id, false, 1 FROM agents
ON CONFLICT (state_key) DO NOTHING;
INSERT INTO permissions(agent_id,tool,resource,operation,effect,approval_required)
VALUES
  ('parent-orchestrator','search_web','public-web','read','allow',false),
  ('parent-orchestrator','open_url','public-web','read','allow',false)
ON CONFLICT (agent_id,tool,resource,operation) DO NOTHING;

-- Policies use database role membership rather than a user-settable GUC.
ALTER TABLE agents ENABLE ROW LEVEL SECURITY;
ALTER TABLE tasks ENABLE ROW LEVEL SECURITY;
ALTER TABLE permissions ENABLE ROW LEVEL SECURITY;
ALTER TABLE approvals ENABLE ROW LEVEL SECURITY;
ALTER TABLE memory_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE skills ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE agents FORCE ROW LEVEL SECURITY;
ALTER TABLE tasks FORCE ROW LEVEL SECURITY;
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
GRANT USAGE ON SCHEMA public TO kavachflow_runtime, kavachflow_migrator;
GRANT SELECT, INSERT, UPDATE, DELETE ON agents, tasks, permissions, approvals, memory_records, skills TO kavachflow_runtime;
GRANT SELECT, INSERT ON audit_events TO kavachflow_runtime;
GRANT SELECT ON schema_migrations TO kavachflow_runtime;
GRANT SELECT, INSERT, UPDATE ON task_outbox TO kavachflow_runtime;
GRANT SELECT, INSERT, DELETE ON evidence_sources TO kavachflow_runtime;
GRANT UPDATE (id) ON evidence_sources TO kavachflow_runtime;
GRANT SELECT, INSERT, UPDATE ON control_policy_state TO kavachflow_runtime;
GRANT ALL ON agents, tasks, permissions, approvals, memory_records, skills, audit_events, schema_migrations, task_outbox, evidence_sources, control_policy_state TO kavachflow_migrator;
