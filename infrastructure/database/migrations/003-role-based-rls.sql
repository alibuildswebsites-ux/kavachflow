-- Replace the user-settable kavachflow.role GUC policy with database-role
-- membership. A runtime login cannot grant itself access by setting a custom
-- PostgreSQL variable. The migration login must be a member of
-- kavachflow_migrator before running this migration.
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

GRANT USAGE ON SCHEMA public TO kavachflow_runtime, kavachflow_migrator;
GRANT SELECT, INSERT, UPDATE, DELETE ON agents, tasks, permissions, approvals,
  memory_records, skills TO kavachflow_runtime;
GRANT SELECT, INSERT ON audit_events TO kavachflow_runtime;
GRANT SELECT ON schema_migrations TO kavachflow_runtime;
GRANT ALL ON agents, tasks, permissions, approvals, memory_records, skills,
  audit_events, schema_migrations TO kavachflow_migrator;

ALTER TABLE schema_migrations ENABLE ROW LEVEL SECURITY;
ALTER TABLE schema_migrations FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS agents_control_plane ON agents;
DROP POLICY IF EXISTS agents_runtime ON agents;
CREATE POLICY agents_runtime ON agents TO kavachflow_runtime, kavachflow_migrator
  USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS tasks_control_plane ON tasks;
DROP POLICY IF EXISTS tasks_runtime ON tasks;
CREATE POLICY tasks_runtime ON tasks TO kavachflow_runtime, kavachflow_migrator
  USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS permissions_control_plane ON permissions;
DROP POLICY IF EXISTS permissions_runtime ON permissions;
CREATE POLICY permissions_runtime ON permissions TO kavachflow_runtime, kavachflow_migrator
  USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS approvals_control_plane ON approvals;
DROP POLICY IF EXISTS approvals_runtime ON approvals;
CREATE POLICY approvals_runtime ON approvals TO kavachflow_runtime, kavachflow_migrator
  USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS memory_control_plane ON memory_records;
DROP POLICY IF EXISTS memory_runtime ON memory_records;
CREATE POLICY memory_runtime ON memory_records TO kavachflow_runtime, kavachflow_migrator
  USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS skills_control_plane ON skills;
DROP POLICY IF EXISTS skills_runtime ON skills;
CREATE POLICY skills_runtime ON skills TO kavachflow_runtime, kavachflow_migrator
  USING (true) WITH CHECK (true);
DROP POLICY IF EXISTS audit_read_insert ON audit_events;
DROP POLICY IF EXISTS audit_append ON audit_events;
DROP POLICY IF EXISTS audit_runtime_read ON audit_events;
DROP POLICY IF EXISTS audit_runtime_append ON audit_events;
CREATE POLICY audit_runtime_read ON audit_events FOR SELECT
  TO kavachflow_runtime, kavachflow_migrator USING (true);
CREATE POLICY audit_runtime_append ON audit_events FOR INSERT
  TO kavachflow_runtime, kavachflow_migrator WITH CHECK (true);
DROP POLICY IF EXISTS schema_migrations_runtime ON schema_migrations;
DROP POLICY IF EXISTS schema_migrations_control_plane ON schema_migrations;
CREATE POLICY schema_migrations_runtime ON schema_migrations
  TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);

INSERT INTO schema_migrations(version)
VALUES ('003-role-based-rls')
ON CONFLICT (version) DO NOTHING;
