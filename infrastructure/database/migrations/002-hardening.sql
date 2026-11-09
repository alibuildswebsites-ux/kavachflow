-- Apply after the initial schema on an existing database.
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
ALTER TABLE approvals ADD COLUMN IF NOT EXISTS operation text NOT NULL DEFAULT 'execute';
ALTER TABLE approvals ADD COLUMN IF NOT EXISTS used_at timestamptz;
CREATE UNIQUE INDEX IF NOT EXISTS permissions_scope_unique ON permissions(agent_id, tool, resource, operation);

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

DROP POLICY IF EXISTS agents_control_plane ON agents;
DROP POLICY IF EXISTS agents_runtime ON agents;
CREATE POLICY agents_runtime ON agents TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS tasks_control_plane ON tasks;
DROP POLICY IF EXISTS tasks_runtime ON tasks;
CREATE POLICY tasks_runtime ON tasks TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS permissions_control_plane ON permissions;
DROP POLICY IF EXISTS permissions_runtime ON permissions;
CREATE POLICY permissions_runtime ON permissions TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS approvals_control_plane ON approvals;
DROP POLICY IF EXISTS approvals_runtime ON approvals;
CREATE POLICY approvals_runtime ON approvals TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS memory_control_plane ON memory_records;
DROP POLICY IF EXISTS memory_runtime ON memory_records;
CREATE POLICY memory_runtime ON memory_records TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS skills_control_plane ON skills;
DROP POLICY IF EXISTS skills_runtime ON skills;
CREATE POLICY skills_runtime ON skills TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS audit_read_insert ON audit_events;
DROP POLICY IF EXISTS audit_append ON audit_events;
DROP POLICY IF EXISTS audit_runtime_read ON audit_events;
DROP POLICY IF EXISTS audit_runtime_append ON audit_events;
CREATE POLICY audit_runtime_read ON audit_events FOR SELECT TO kavachflow_runtime, kavachflow_migrator USING (true);
CREATE POLICY audit_runtime_append ON audit_events FOR INSERT TO kavachflow_runtime, kavachflow_migrator WITH CHECK (true);
DROP POLICY IF EXISTS schema_migrations_runtime ON schema_migrations;
DROP POLICY IF EXISTS schema_migrations_control_plane ON schema_migrations;
CREATE POLICY schema_migrations_runtime ON schema_migrations TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
GRANT USAGE ON SCHEMA public TO kavachflow_runtime, kavachflow_migrator;
GRANT SELECT, INSERT, UPDATE, DELETE ON agents, tasks, permissions, approvals, memory_records, skills TO kavachflow_runtime;
GRANT SELECT, INSERT ON audit_events TO kavachflow_runtime;
GRANT SELECT ON schema_migrations TO kavachflow_runtime;
GRANT ALL ON agents, tasks, permissions, approvals, memory_records, skills, audit_events, schema_migrations TO kavachflow_migrator;

INSERT INTO agents(id,name,role,status,model,policy_version,config)
VALUES
  ('owner','Owner','owner','active','human',1,'{}'::jsonb),
  ('parent-orchestrator','Parent Orchestrator','orchestrator','paused','configurable',1,
   '{"tools":["search_web","open_url","extract_page"],"memory_scopes":["owner-global","workspace"]}'::jsonb)
ON CONFLICT (id) DO NOTHING;
INSERT INTO permissions(agent_id,tool,resource,operation,effect,approval_required)
VALUES
  ('parent-orchestrator','search_web','public-web','read','allow',false),
  ('parent-orchestrator','open_url','public-web','read','allow',false)
ON CONFLICT (agent_id,tool,resource,operation) DO NOTHING;

INSERT INTO schema_migrations(version) VALUES ('002-hardening') ON CONFLICT (version) DO NOTHING;
