-- Enable the built-in single-owner parent to discover and install Agent Skills
-- and create bounded child workers. This grants capabilities only to the
-- reserved parent identity; the gateway still enforces its execution lease,
-- policy, quota and global kill switch on every invocation.
UPDATE agents
SET model = 'gemini-3.5-flash-lite',
    config = jsonb_set(
      coalesce(config, '{}'::jsonb),
      '{tools}',
      (
        SELECT to_jsonb(array_agg(DISTINCT tool_name ORDER BY tool_name))
        FROM jsonb_array_elements_text(
          coalesce(config->'tools', '[]'::jsonb) ||
          '["discover_skills","install_skill"]'::jsonb
        ) AS tools(tool_name)
      ),
      true
    ),
    updated_at = now()
WHERE id = 'parent-orchestrator';

INSERT INTO permissions(agent_id, tool, resource, operation, effect, approval_required)
VALUES
  ('parent-orchestrator', 'discover_skills', 'github-skills', 'discover', 'allow', false),
  ('parent-orchestrator', 'install_skill', 'github-skills', 'install', 'allow', false),
  ('parent-orchestrator', 'delegate_task', 'task:*', 'delegate', 'allow', false)
ON CONFLICT (agent_id, tool, resource, operation)
DO UPDATE SET effect = EXCLUDED.effect,
              approval_required = EXCLUDED.approval_required,
              policy_version = permissions.policy_version + 1;

INSERT INTO schema_migrations(version)
VALUES ('020-parent-skill-orchestration')
ON CONFLICT (version) DO NOTHING;
