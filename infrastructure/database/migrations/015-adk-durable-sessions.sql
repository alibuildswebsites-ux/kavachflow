-- ADK's PostgreSQL session store schema for the pinned ADK Go release.
-- Runtime processes must use these pre-created tables and must not AutoMigrate.
CREATE TABLE IF NOT EXISTS sessions (
  app_name text NOT NULL,
  user_id text NOT NULL,
  id text NOT NULL,
  state jsonb,
  create_time timestamptz(6),
  update_time timestamptz(6),
  PRIMARY KEY (app_name, user_id, id)
);

CREATE TABLE IF NOT EXISTS events (
  id text NOT NULL,
  app_name text NOT NULL,
  user_id text NOT NULL,
  session_id text NOT NULL,
  invocation_id text,
  author text,
  actions bytea,
  long_running_tool_ids_json jsonb,
  routes_json jsonb,
  output_json jsonb,
  node_info_json jsonb,
  requested_input_json jsonb,
  branch text,
  isolation_scope text,
  timestamp timestamptz(6),
  content jsonb,
  grounding_metadata jsonb,
  custom_metadata jsonb,
  usage_metadata jsonb,
  citation_metadata jsonb,
  input_transcription jsonb,
  output_transcription jsonb,
  partial boolean,
  turn_complete boolean,
  error_code text,
  error_message text,
  interrupted boolean,
  PRIMARY KEY (id, app_name, user_id, session_id),
  CONSTRAINT events_session_fk FOREIGN KEY (app_name, user_id, session_id)
    REFERENCES sessions (app_name, user_id, id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS app_states (
  app_name text PRIMARY KEY,
  state jsonb,
  update_time timestamptz(6)
);

CREATE TABLE IF NOT EXISTS user_states (
  app_name text NOT NULL,
  user_id text NOT NULL,
  state jsonb,
  update_time timestamptz(6),
  PRIMARY KEY (app_name, user_id)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON sessions, events, app_states, user_states TO kavachflow_runtime;
GRANT ALL ON sessions, events, app_states, user_states TO kavachflow_migrator;

INSERT INTO schema_migrations(version)
VALUES ('015-adk-durable-sessions')
ON CONFLICT (version) DO NOTHING;
