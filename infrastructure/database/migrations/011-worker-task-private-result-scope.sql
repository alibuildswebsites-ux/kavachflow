-- Every worker must have an isolated task-private scope because worker results
-- are durably persisted there. Never grant owner-global/project/workspace scope
-- as part of this migration; preserve other explicitly configured scopes.
UPDATE agents AS a
SET config = jsonb_set(
  CASE WHEN jsonb_typeof(a.config) = 'object' THEN a.config ELSE '{}'::jsonb END,
  '{memory_scopes}',
  (
    SELECT jsonb_agg(to_jsonb(scope) ORDER BY scope)
    FROM (
      SELECT DISTINCT existing.scope
      FROM jsonb_array_elements_text(
        CASE WHEN jsonb_typeof(a.config->'memory_scopes') = 'array'
             THEN a.config->'memory_scopes' ELSE '[]'::jsonb END
      ) AS existing(scope)
      UNION SELECT 'task-private'
    ) AS normalized
  ),
  true
)
WHERE a.role = 'worker';

INSERT INTO schema_migrations(version)
VALUES ('011-worker-task-private-result-scope')
ON CONFLICT (version) DO NOTHING;
