-- Buckley PostgreSQL Least-Privilege Dual-Role DDL (ADR-0014)
--
-- Two non-superuser roles enforce strict privilege separation:
--   * buckley_control : control plane (schema migrations, cleanup, auth/control tables)
--   * buckley_runner  : ephemeral job pods (explicit SELECT/INSERT/UPDATE on run/review
--                       tables only; NO DROP/TRUNCATE/ALTER/DELETE and NO access to
--                       auth, token, or control-plane tables)

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'buckley_control') THEN
        CREATE ROLE buckley_control LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'buckley_runner') THEN
        CREATE ROLE buckley_runner LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION;
    END IF;
END
$$;

-- Lock down default PUBLIC privileges.
REVOKE ALL ON SCHEMA public FROM PUBLIC;
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM PUBLIC;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM PUBLIC;

-- Control-plane privileges (non-superuser; owns migrations and retention/cleanup).
GRANT USAGE, CREATE ON SCHEMA public TO buckley_control;
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
    durability_schema_migrations,
    agent_runs,
    run_events,
    execution_steps,
    task_checkpoints,
    evidence_objects,
    evidence_pins,
    review_records,
    review_findings,
    embedding_vectors
TO buckley_control;

-- Ephemeral job-runner privileges: USAGE only on schema, explicit per-table grants only.
REVOKE ALL ON SCHEMA public FROM buckley_runner;
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM buckley_runner;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM buckley_runner;

GRANT USAGE ON SCHEMA public TO buckley_runner;

-- Run ledger & durable execution tables.
GRANT SELECT, INSERT, UPDATE ON TABLE agent_runs TO buckley_runner;
GRANT SELECT, INSERT ON TABLE run_events TO buckley_runner;
GRANT SELECT, INSERT, UPDATE ON TABLE execution_steps TO buckley_runner;
GRANT SELECT, INSERT, UPDATE ON TABLE task_checkpoints TO buckley_runner;

-- Evidence store (append + pin only; unpinning and GC belong to buckley_control).
GRANT SELECT, INSERT ON TABLE evidence_objects TO buckley_runner;
GRANT SELECT, INSERT ON TABLE evidence_pins TO buckley_runner;

-- Review records, findings, and code embeddings written by review/index jobs.
GRANT SELECT, INSERT, UPDATE ON TABLE review_records TO buckley_runner;
GRANT SELECT, INSERT, UPDATE ON TABLE review_findings TO buckley_runner;
GRANT SELECT, INSERT, UPDATE ON TABLE embedding_vectors TO buckley_runner;

-- Explicitly ensure runner has zero access to migration metadata or auth/token/control tables.
DO $$
DECLARE
    restricted_table TEXT;
BEGIN
    FOREACH restricted_table IN ARRAY ARRAY[
        'durability_schema_migrations',
        'schema_migrations',
        'api_tokens',
        'api_token_metadata',
        'session_tokens',
        'web_sessions',
        'cli_tickets',
        'vapid_keys',
        'approval_policies',
        'approval_allowlist',
        'settings',
        'audit_logs'
    ]
    LOOP
        IF to_regclass(format('public.%I', restricted_table)) IS NOT NULL THEN
            EXECUTE format('REVOKE ALL ON TABLE public.%I FROM buckley_runner', restricted_table);
        END IF;
    END LOOP;
END
$$;
