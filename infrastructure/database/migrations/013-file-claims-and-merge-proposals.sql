-- Expiring path leases and owner-reviewed, content-addressed project merges.
CREATE TABLE IF NOT EXISTS file_claims (
  id text PRIMARY KEY,
  root_task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  agent_id text NOT NULL REFERENCES agents(id),
  path text NOT NULL CHECK (length(path) BETWEEN 1 AND 512),
  status text NOT NULL CHECK (status IN ('active','released')),
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  released_at timestamptz
);
CREATE INDEX IF NOT EXISTS file_claims_root_expiry_idx ON file_claims(root_task_id,status,expires_at);
CREATE INDEX IF NOT EXISTS file_claims_agent_task_idx ON file_claims(agent_id,task_id,created_at);

CREATE TABLE IF NOT EXISTS merge_proposals (
  id text PRIMARY KEY,
  root_task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  agent_id text NOT NULL REFERENCES agents(id),
  claim_id text NOT NULL REFERENCES file_claims(id),
  target_path text NOT NULL CHECK (length(target_path) BETWEEN 1 AND 512),
  artifact_id text NOT NULL CHECK (artifact_id ~ '^sha256:[a-f0-9]{64}$'),
  content_sha256 char(64) NOT NULL CHECK (content_sha256 ~ '^[a-f0-9]{64}$'),
  base_sha256 char(64) CHECK (base_sha256 IS NULL OR base_sha256 ~ '^[a-f0-9]{64}$'),
  status text NOT NULL CHECK (status IN ('pending','approved','rejected','applied')),
  review_note text,
  created_at timestamptz NOT NULL DEFAULT now(),
  reviewed_at timestamptz,
  applied_at timestamptz,
  CHECK (artifact_id = 'sha256:' || content_sha256)
);
CREATE INDEX IF NOT EXISTS merge_proposals_root_status_idx ON merge_proposals(root_task_id,status,created_at);
CREATE INDEX IF NOT EXISTS merge_proposals_claim_idx ON merge_proposals(claim_id,created_at);
CREATE UNIQUE INDEX IF NOT EXISTS merge_proposals_one_pending_per_claim_idx ON merge_proposals(claim_id) WHERE status='pending';

ALTER TABLE file_claims ENABLE ROW LEVEL SECURITY;
ALTER TABLE file_claims FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS file_claims_runtime ON file_claims;
CREATE POLICY file_claims_runtime ON file_claims TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
GRANT SELECT, INSERT, UPDATE ON file_claims TO kavachflow_runtime;
GRANT ALL ON file_claims TO kavachflow_migrator;

ALTER TABLE merge_proposals ENABLE ROW LEVEL SECURITY;
ALTER TABLE merge_proposals FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS merge_proposals_runtime ON merge_proposals;
CREATE POLICY merge_proposals_runtime ON merge_proposals TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
GRANT SELECT, INSERT, UPDATE ON merge_proposals TO kavachflow_runtime;
GRANT ALL ON merge_proposals TO kavachflow_migrator;

INSERT INTO schema_migrations(version)
VALUES ('013-file-claims-and-merge-proposals')
ON CONFLICT (version) DO NOTHING;

-- Make the workspace collaboration tools discoverable to the parent agent.
-- This expands only its owner-configured tool allowlist; it does not create
-- any gateway permission grants.
UPDATE agents AS a
SET config = jsonb_set(
  CASE WHEN jsonb_typeof(a.config) = 'object' THEN a.config ELSE '{}'::jsonb END,
  '{tools}',
  (
    SELECT jsonb_agg(to_jsonb(tool_name) ORDER BY tool_name)
    FROM (
      SELECT DISTINCT existing.tool_name
      FROM jsonb_array_elements_text(
        CASE WHEN jsonb_typeof(a.config->'tools') = 'array' THEN a.config->'tools' ELSE '[]'::jsonb END
      ) AS existing(tool_name)
      UNION SELECT 'claim_workspace_file'
      UNION SELECT 'release_workspace_file'
      UNION SELECT 'propose_artifact_merge'
    ) AS normalized
  ),
  true
)
WHERE a.role = 'orchestrator';
