-- Durable owner-audited ownership for detached task worktrees.
CREATE TABLE IF NOT EXISTS task_worktrees (
  task_id text PRIMARY KEY REFERENCES tasks(id),
  agent_id text NOT NULL REFERENCES agents(id),
  path text NOT NULL UNIQUE CHECK (length(path) BETWEEN 1 AND 4096),
  repository_root text NOT NULL CHECK (length(repository_root) BETWEEN 1 AND 4096),
  base_commit char(40) NOT NULL CHECK (base_commit ~ '^[a-f0-9]{40}$'),
  status text NOT NULL CHECK (status IN ('active','removed')),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE task_worktrees ENABLE ROW LEVEL SECURITY;
ALTER TABLE task_worktrees FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS task_worktrees_runtime ON task_worktrees;
CREATE POLICY task_worktrees_runtime ON task_worktrees TO kavachflow_runtime,kavachflow_migrator USING (true) WITH CHECK (true);
GRANT SELECT,INSERT ON task_worktrees TO kavachflow_runtime;
GRANT UPDATE (status, updated_at) ON task_worktrees TO kavachflow_runtime;
GRANT ALL ON task_worktrees TO kavachflow_migrator;

INSERT INTO schema_migrations(version)
VALUES ('019-task-worktrees')
ON CONFLICT (version) DO NOTHING;
