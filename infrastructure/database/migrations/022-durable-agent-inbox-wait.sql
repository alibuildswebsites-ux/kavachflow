-- Durable recipient-side inbox waits. A responder can atomically check for an
-- unanswered request and park its task; a request transaction wakes that task.
ALTER TABLE tasks
  ADD COLUMN IF NOT EXISTS waiting_for_agent_message boolean NOT NULL DEFAULT false;

ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_wait_status_check;
ALTER TABLE tasks
  ADD CONSTRAINT tasks_wait_status_check CHECK (
    (status = 'awaiting_message' AND (
      (waiting_for_message_id IS NOT NULL AND waiting_for_agent_message = false) OR
      (waiting_for_message_id IS NULL AND waiting_for_agent_message = true)
    )) OR
    (status <> 'awaiting_message' AND waiting_for_message_id IS NULL AND waiting_for_agent_message = false)
  );

CREATE INDEX IF NOT EXISTS tasks_inbox_waiter_idx
  ON tasks(agent_id,updated_at) WHERE status='awaiting_message' AND waiting_for_agent_message=true;

GRANT UPDATE (waiting_for_agent_message) ON tasks TO kavachflow_runtime;

UPDATE agents
SET config = jsonb_set(
  coalesce(config, '{}'::jsonb),
  '{tools}',
  (
    SELECT to_jsonb(array_agg(DISTINCT tool_name ORDER BY tool_name))
    FROM jsonb_array_elements_text(
      (case when jsonb_typeof(config->'tools')='array' then config->'tools' else '[]'::jsonb end) || '["wait_agent_message"]'::jsonb
    ) AS tools(tool_name)
  ),
  true
), updated_at=now()
WHERE id='parent-orchestrator';

INSERT INTO permissions(agent_id,tool,resource,operation,effect,approval_required)
VALUES ('parent-orchestrator','wait_agent_message','agent:*','wait','allow',false)
ON CONFLICT (agent_id,tool,resource,operation) DO NOTHING;

INSERT INTO schema_migrations(version)
VALUES ('022-durable-agent-inbox-wait')
ON CONFLICT (version) DO NOTHING;
