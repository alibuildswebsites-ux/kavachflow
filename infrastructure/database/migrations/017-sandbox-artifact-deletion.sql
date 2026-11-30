-- Durable tombstones make database/filesystem deletion recoverable after a crash.
ALTER TABLE sandbox_artifacts DROP CONSTRAINT IF EXISTS sandbox_artifacts_status_check;
ALTER TABLE sandbox_artifacts ADD CONSTRAINT sandbox_artifacts_status_check
  CHECK (status IN ('active','deleting','deleted'));
CREATE INDEX IF NOT EXISTS sandbox_artifacts_lifecycle_idx ON sandbox_artifacts(created_at,id) WHERE status IN ('active','deleting');
GRANT UPDATE (status) ON sandbox_artifacts TO kavachflow_runtime;

INSERT INTO schema_migrations(version)
VALUES ('017-sandbox-artifact-deletion')
ON CONFLICT (version) DO NOTHING;
