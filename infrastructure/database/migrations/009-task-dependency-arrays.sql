-- Task dependencies are persisted as JSON arrays. Older adapter versions
-- encoded a nil Go slice as JSON null, which is not iterable by the claim gate.
UPDATE tasks
SET dependencies = '[]'::jsonb
WHERE jsonb_typeof(dependencies) IS DISTINCT FROM 'array';

DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conrelid = 'tasks'::regclass
      AND conname = 'tasks_dependencies_array_check'
  ) THEN
    ALTER TABLE tasks
      ADD CONSTRAINT tasks_dependencies_array_check
      CHECK (jsonb_typeof(dependencies) = 'array');
  END IF;
END
$$;

INSERT INTO schema_migrations(version)
VALUES ('009-task-dependency-arrays')
ON CONFLICT (version) DO NOTHING;
