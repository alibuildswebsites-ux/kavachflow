-- Durable tombstones for legacy content-addressed objects without task inventory.
CREATE TABLE IF NOT EXISTS sandbox_orphan_artifact_deletions (
  artifact_id text PRIMARY KEY CHECK (artifact_id ~ '^sha256:[a-f0-9]{64}$'),
  size bigint NOT NULL CHECK (size BETWEEN 0 AND 1073741824),
  status text NOT NULL CHECK (status IN ('deleting','deleted','preserved')),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE sandbox_orphan_artifact_deletions ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox_orphan_artifact_deletions FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS sandbox_orphan_artifact_deletions_runtime ON sandbox_orphan_artifact_deletions;
CREATE POLICY sandbox_orphan_artifact_deletions_runtime ON sandbox_orphan_artifact_deletions
  TO kavachflow_runtime,kavachflow_migrator USING (true) WITH CHECK (true);
GRANT SELECT,INSERT ON sandbox_orphan_artifact_deletions TO kavachflow_runtime;
GRANT UPDATE (status,updated_at) ON sandbox_orphan_artifact_deletions TO kavachflow_runtime;
GRANT ALL ON sandbox_orphan_artifact_deletions TO kavachflow_migrator;

INSERT INTO schema_migrations(version)
VALUES ('018-orphan-artifact-reconciliation')
ON CONFLICT (version) DO NOTHING;
