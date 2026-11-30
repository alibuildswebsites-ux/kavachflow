-- Persist parent-child task relationships and immutable, signed agent manifests.
ALTER TABLE tasks
  ADD COLUMN IF NOT EXISTS parent_task_id text REFERENCES tasks(id),
  ADD COLUMN IF NOT EXISTS delegation_depth integer NOT NULL DEFAULT 0;

DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='tasks'::regclass AND conname='tasks_delegation_depth_check') THEN
    ALTER TABLE tasks ADD CONSTRAINT tasks_delegation_depth_check CHECK (delegation_depth BETWEEN 0 AND 2);
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='tasks'::regclass AND conname='tasks_parent_depth_check') THEN
    ALTER TABLE tasks ADD CONSTRAINT tasks_parent_depth_check
      CHECK ((parent_task_id IS NULL AND delegation_depth = 0) OR (parent_task_id IS NOT NULL AND delegation_depth > 0));
  END IF;
END
$$;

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
CREATE INDEX IF NOT EXISTS agent_manifests_parent_idx ON agent_manifests(parent_task_id,created_at);

ALTER TABLE agent_manifests ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_manifests FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS agent_manifests_runtime ON agent_manifests;
CREATE POLICY agent_manifests_runtime ON agent_manifests
  TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);
GRANT SELECT, INSERT ON agent_manifests TO kavachflow_runtime;
GRANT ALL ON agent_manifests TO kavachflow_migrator;

INSERT INTO schema_migrations(version)
VALUES ('010-signed-agent-manifests')
ON CONFLICT (version) DO NOTHING;

ALTER TABLE agent_manifests ADD COLUMN IF NOT EXISTS nonce text;
UPDATE agent_manifests SET nonce = md5(random()::text || clock_timestamp()::text || task_id) WHERE nonce IS NULL;
ALTER TABLE agent_manifests ALTER COLUMN nonce SET NOT NULL;
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='agent_manifests'::regclass AND conname='agent_manifests_nonce_key') THEN
    ALTER TABLE agent_manifests ADD CONSTRAINT agent_manifests_nonce_key UNIQUE (nonce);
  END IF;
END
$$;
