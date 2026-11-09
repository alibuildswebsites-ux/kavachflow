-- Permit owner-mediated removal of retained web evidence.
GRANT DELETE ON evidence_sources TO kavachflow_runtime;

INSERT INTO schema_migrations(version)
VALUES ('006-evidence-deletion')
ON CONFLICT (version) DO NOTHING;
