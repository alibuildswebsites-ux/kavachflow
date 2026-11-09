-- Run once as a database administrator before production migrations. Login
-- roles are created and their passwords are provisioned separately through
-- the database secret manager; never place credentials in this file.
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kavachflow_runtime') THEN
    EXECUTE 'CREATE ROLE kavachflow_runtime NOLOGIN NOSUPERUSER NOBYPASSRLS';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kavachflow_migrator') THEN
    EXECUTE 'CREATE ROLE kavachflow_migrator NOLOGIN NOSUPERUSER NOBYPASSRLS';
  END IF;
END
$$;

DO $$
BEGIN
  EXECUTE format('GRANT CONNECT ON DATABASE %I TO kavachflow_runtime', current_database());
  EXECUTE format('GRANT CONNECT, CREATE ON DATABASE %I TO kavachflow_migrator', current_database());
END
$$;
GRANT USAGE ON SCHEMA public TO kavachflow_runtime;
GRANT USAGE, CREATE ON SCHEMA public TO kavachflow_migrator;
