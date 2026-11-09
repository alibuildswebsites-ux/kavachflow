-- Persist task dispatch intent in the same transaction as the task itself.
CREATE TABLE IF NOT EXISTS task_outbox (
  id text PRIMARY KEY,
  event_type text NOT NULL,
  task_id text NOT NULL REFERENCES tasks(id),
  payload jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  published_at timestamptz,
  queue_id text
);
CREATE INDEX IF NOT EXISTS task_outbox_pending_idx
  ON task_outbox(created_at,id) WHERE published_at IS NULL;

ALTER TABLE task_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE task_outbox FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS task_outbox_runtime ON task_outbox;
CREATE POLICY task_outbox_runtime ON task_outbox
  TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);

GRANT SELECT, INSERT, UPDATE ON task_outbox TO kavachflow_runtime;
GRANT ALL ON task_outbox TO kavachflow_migrator;

INSERT INTO schema_migrations(version)
VALUES ('004-task-outbox')
ON CONFLICT (version) DO NOTHING;
