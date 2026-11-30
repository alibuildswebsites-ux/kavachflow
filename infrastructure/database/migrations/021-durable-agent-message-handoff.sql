-- Durable, race-free agent request/reply handoff. A waiter transitions its
-- running task to awaiting_message in the same transaction that verifies no
-- reply exists. A reply transaction appends the reply and, when a matching
-- waiter exists, requeues the task and inserts its resume event atomically.
ALTER TABLE agent_messages
  ADD COLUMN IF NOT EXISTS in_reply_to text REFERENCES agent_messages(id);
ALTER TABLE agent_messages
  DROP CONSTRAINT IF EXISTS agent_messages_kind_check;
ALTER TABLE agent_messages
  ADD CONSTRAINT agent_messages_kind_check
  CHECK (kind IN ('coordination','result','blocker','review_request','request','reply'));
ALTER TABLE agent_messages
  DROP CONSTRAINT IF EXISTS agent_messages_reply_reference_check;
ALTER TABLE agent_messages
  ADD CONSTRAINT agent_messages_reply_reference_check
  CHECK ((kind = 'reply' AND in_reply_to IS NOT NULL) OR (kind <> 'reply' AND in_reply_to IS NULL));
CREATE UNIQUE INDEX IF NOT EXISTS agent_messages_one_reply_per_request_idx
  ON agent_messages(in_reply_to) WHERE kind='reply';

ALTER TABLE tasks
  ADD COLUMN IF NOT EXISTS waiting_for_message_id text REFERENCES agent_messages(id),
  ADD COLUMN IF NOT EXISTS resume_message_id text REFERENCES agent_messages(id),
  ADD COLUMN IF NOT EXISTS claim_generation bigint NOT NULL DEFAULT 0;
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_claim_generation_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_claim_generation_check CHECK (claim_generation >= 0);
ALTER TABLE tasks
  DROP CONSTRAINT IF EXISTS tasks_wait_status_check;
ALTER TABLE tasks
  ADD CONSTRAINT tasks_wait_status_check
  CHECK ((status = 'awaiting_message' AND waiting_for_message_id IS NOT NULL) OR (status <> 'awaiting_message' AND waiting_for_message_id IS NULL));
CREATE INDEX IF NOT EXISTS tasks_waiting_message_idx
  ON tasks(waiting_for_message_id) WHERE status='awaiting_message';

UPDATE agents
SET config = jsonb_set(
  coalesce(config, '{}'::jsonb),
  '{tools}',
  (
    SELECT to_jsonb(array_agg(DISTINCT tool_name ORDER BY tool_name))
    FROM jsonb_array_elements_text(
      coalesce(config->'tools', '[]'::jsonb) ||
      '["send_agent_message","read_agent_messages","wait_agent_reply"]'::jsonb
    ) AS tools(tool_name)
  ),
  true
), updated_at=now()
WHERE id='parent-orchestrator';

INSERT INTO permissions(agent_id,tool,resource,operation,effect,approval_required)
VALUES
  ('parent-orchestrator','send_agent_message','agent:*','send','allow',false),
  ('parent-orchestrator','read_agent_messages','task:*','read','allow',false),
  ('parent-orchestrator','wait_agent_reply','agent:*','wait','allow',false)
ON CONFLICT (agent_id,tool,resource,operation) DO NOTHING;

INSERT INTO schema_migrations(version)
VALUES ('021-durable-agent-message-handoff')
ON CONFLICT (version) DO NOTHING;
