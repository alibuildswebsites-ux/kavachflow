-- Durable task/agent ownership and audit inventory for immutable sandbox objects.
CREATE TABLE IF NOT EXISTS sandbox_artifacts (
  id text PRIMARY KEY,
  task_id text NOT NULL REFERENCES tasks(id),
  agent_id text NOT NULL REFERENCES agents(id),
  artifact_id text NOT NULL CHECK (artifact_id ~ '^sha256:[a-f0-9]{64}$'),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 512),
  sha256 char(64) NOT NULL CHECK (sha256 ~ '^[a-f0-9]{64}$'),
  size bigint NOT NULL CHECK (size BETWEEN 0 AND 1073741824),
  status text NOT NULL CHECK (status = 'active'),
  created_at timestamptz NOT NULL DEFAULT now(),
  CHECK (artifact_id = 'sha256:' || sha256)
);
CREATE INDEX IF NOT EXISTS sandbox_artifacts_inventory_idx ON sandbox_artifacts(created_at DESC,id DESC) WHERE status='active';
CREATE INDEX IF NOT EXISTS sandbox_artifacts_task_idx ON sandbox_artifacts(task_id,created_at DESC,id DESC);

ALTER TABLE sandbox_artifacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox_artifacts FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS sandbox_artifacts_runtime ON sandbox_artifacts;
CREATE POLICY sandbox_artifacts_runtime ON sandbox_artifacts TO kavachflow_runtime,kavachflow_migrator USING (true) WITH CHECK (true);
GRANT SELECT,INSERT ON sandbox_artifacts TO kavachflow_runtime;
GRANT ALL ON sandbox_artifacts TO kavachflow_migrator;

INSERT INTO schema_migrations(version)
VALUES ('016-sandbox-artifact-inventory')
ON CONFLICT (version) DO NOTHING;
