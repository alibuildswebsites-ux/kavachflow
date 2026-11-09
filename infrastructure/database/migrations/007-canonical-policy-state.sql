-- PostgreSQL is the durable source of truth for execution kill switches.
-- Redis is a cache/coordination service and may be rebuilt from this table.
CREATE TABLE IF NOT EXISTS control_policy_state (
  state_key text PRIMARY KEY,
  enabled boolean NOT NULL,
  version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
  updated_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO control_policy_state(state_key, enabled, version)
VALUES ('global-kill', false, 1)
ON CONFLICT (state_key) DO NOTHING;

INSERT INTO control_policy_state(state_key, enabled, version)
SELECT 'agent-revoked:' || id, false, 1 FROM agents
ON CONFLICT (state_key) DO NOTHING;

ALTER TABLE control_policy_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE control_policy_state FORCE ROW LEVEL SECURITY;
GRANT SELECT, INSERT, UPDATE ON control_policy_state TO kavachflow_runtime;
GRANT ALL ON control_policy_state TO kavachflow_migrator;
DROP POLICY IF EXISTS control_policy_state_runtime ON control_policy_state;
CREATE POLICY control_policy_state_runtime ON control_policy_state
  TO kavachflow_runtime, kavachflow_migrator USING (true) WITH CHECK (true);

INSERT INTO schema_migrations(version)
VALUES ('007-canonical-policy-state')
ON CONFLICT (version) DO NOTHING;
