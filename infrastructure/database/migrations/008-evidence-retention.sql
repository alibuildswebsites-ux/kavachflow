-- SELECT ... FOR UPDATE requires UPDATE privilege on at least one column.
-- The runtime role only receives column-level UPDATE on the immutable source ID
-- so bounded SKIP LOCKED retention can coordinate batches without granting
-- permission to alter evidence passages, URLs, provenance, or retention age.
GRANT UPDATE (id) ON evidence_sources TO kavachflow_runtime;

INSERT INTO schema_migrations(version)
VALUES ('008-evidence-retention')
ON CONFLICT (version) DO NOTHING;
