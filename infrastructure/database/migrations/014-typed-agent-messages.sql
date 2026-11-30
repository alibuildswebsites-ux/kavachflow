-- Give task-tree messages an authenticated, machine-readable purpose.
ALTER TABLE agent_messages
  ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT 'coordination';
ALTER TABLE agent_messages
  DROP CONSTRAINT IF EXISTS agent_messages_kind_check;
ALTER TABLE agent_messages
  ADD CONSTRAINT agent_messages_kind_check
  CHECK (kind IN ('coordination','result','blocker','review_request'));

INSERT INTO schema_migrations(version)
VALUES ('014-typed-agent-messages')
ON CONFLICT (version) DO NOTHING;
