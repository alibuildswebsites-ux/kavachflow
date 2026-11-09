-- Keep provider source passages and provenance across API/worker restarts.
CREATE TABLE IF NOT EXISTS evidence_sources (
  id text PRIMARY KEY,
  query text NOT NULL DEFAULT '',
  url text NOT NULL,
  provider text NOT NULL,
  title text NOT NULL DEFAULT '',
  passage text NOT NULL,
  content_hash text NOT NULL,
  retrieved_at timestamptz NOT NULL,
  claims jsonb NOT NULL DEFAULT '[]'::jsonb
);
CREATE INDEX IF NOT EXISTS evidence_sources_retrieved_idx
  ON evidence_sources(retrieved_at DESC);

ALTER TABLE evidence_sources ENABLE ROW LEVEL SECURITY;
ALTER TABLE evidence_sources FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS evidence_sources_runtime ON evidence_sources;
CREATE POLICY evidence_sources_runtime ON evidence_sources
  TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);

GRANT SELECT, INSERT ON evidence_sources TO kavachflow_runtime;
GRANT ALL ON evidence_sources TO kavachflow_migrator;

INSERT INTO schema_migrations(version)
VALUES ('005-evidence-sources')
ON CONFLICT (version) DO NOTHING;
