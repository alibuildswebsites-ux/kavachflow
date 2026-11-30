-- Append-only signed communication between agents that share one task tree.
CREATE TABLE IF NOT EXISTS agent_messages (
  id text PRIMARY KEY,
  task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  sender_agent_id text NOT NULL REFERENCES agents(id),
  recipient_agent_id text NOT NULL REFERENCES agents(id),
  nonce text NOT NULL UNIQUE,
  key_id text NOT NULL,
  content text NOT NULL CHECK (length(content) BETWEEN 1 AND 4000),
  content_sha256 char(64) NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
  signature bytea NOT NULL CHECK (octet_length(signature) = 64),
  created_at timestamptz NOT NULL DEFAULT now(),
  CHECK (sender_agent_id <> recipient_agent_id)
);
CREATE INDEX IF NOT EXISTS agent_messages_inbox_idx
  ON agent_messages(recipient_agent_id, task_id, created_at, id);
CREATE INDEX IF NOT EXISTS agent_messages_task_idx
  ON agent_messages(task_id, created_at, id);

ALTER TABLE agent_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_messages FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS agent_messages_runtime_read ON agent_messages;
CREATE POLICY agent_messages_runtime_read ON agent_messages
  FOR SELECT TO kavachflow_runtime, kavachflow_migrator USING (true);
DROP POLICY IF EXISTS agent_messages_runtime_append ON agent_messages;
CREATE POLICY agent_messages_runtime_append ON agent_messages
  FOR INSERT TO kavachflow_runtime, kavachflow_migrator WITH CHECK (true);
GRANT SELECT, INSERT ON agent_messages TO kavachflow_runtime;
GRANT ALL ON agent_messages TO kavachflow_migrator;

INSERT INTO schema_migrations(version)
VALUES ('012-signed-agent-messages')
ON CONFLICT (version) DO NOTHING;
