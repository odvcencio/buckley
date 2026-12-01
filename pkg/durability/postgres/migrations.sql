-- Buckley Durable Execution PostgreSQL Schema (ADR-0014)

CREATE TABLE IF NOT EXISTS durability_schema_migrations (
    version INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Durable agent run ledger.
CREATE TABLE IF NOT EXISTS agent_runs (
    run_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    parent_run_id TEXT,
    task_id TEXT,
    agent_id TEXT,
    model_id TEXT,
    provider_id TEXT,
    backend TEXT,
    status TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ended_at TIMESTAMPTZ,
    budget_json JSONB,
    outcome_json JSONB
);

CREATE INDEX IF NOT EXISTS idx_agent_runs_session ON agent_runs (session_id, started_at);
CREATE INDEX IF NOT EXISTS idx_agent_runs_task ON agent_runs (task_id, started_at);
CREATE INDEX IF NOT EXISTS idx_agent_runs_parent ON agent_runs (parent_run_id);
CREATE INDEX IF NOT EXISTS idx_agent_runs_status ON agent_runs (status, started_at);

-- Append-only run event stream.
CREATE TABLE IF NOT EXISTS run_events (
    event_id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL REFERENCES agent_runs (run_id) ON DELETE CASCADE,
    sequence BIGINT NOT NULL,
    event_type TEXT NOT NULL,
    timestamp TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    task_id TEXT,
    agent_id TEXT,
    model_id TEXT,
    provider_id TEXT,
    backend TEXT,
    snapshot_id TEXT,
    payload_json JSONB,
    evidence_ids_json JSONB,
    receipt_ids_json JSONB,
    redaction_version TEXT NOT NULL DEFAULT 'v1',
    UNIQUE (run_id, sequence)
);

CREATE INDEX IF NOT EXISTS idx_run_events_type ON run_events (event_type, timestamp);
CREATE INDEX IF NOT EXISTS idx_run_events_run ON run_events (run_id, sequence);
CREATE INDEX IF NOT EXISTS idx_run_events_task ON run_events (task_id, timestamp);

-- Idempotent execution step journal.
CREATE TABLE IF NOT EXISTS execution_steps (
    run_id TEXT NOT NULL REFERENCES agent_runs (run_id) ON DELETE CASCADE,
    task_id TEXT,
    step_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    status TEXT NOT NULL,
    attempt INTEGER NOT NULL DEFAULT 1,
    claim_generation INTEGER NOT NULL DEFAULT 1,
    input_digest TEXT,
    output_digest TEXT,
    output_evidence_id TEXT,
    error_text TEXT,
    dispatch_state TEXT,
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at TIMESTAMPTZ,
    PRIMARY KEY (run_id, step_id),
    UNIQUE (run_id, idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_execution_steps_task ON execution_steps (run_id, task_id, started_at);
CREATE INDEX IF NOT EXISTS idx_execution_steps_status ON execution_steps (run_id, status, started_at);

-- Versioned task checkpoints for resumable goal execution.
CREATE TABLE IF NOT EXISTS task_checkpoints (
    checkpoint_id TEXT PRIMARY KEY,
    parent_checkpoint_id TEXT,
    task_id TEXT NOT NULL,
    session_id TEXT NOT NULL,
    run_id TEXT REFERENCES agent_runs (run_id) ON DELETE SET NULL,
    version INTEGER NOT NULL,
    status TEXT NOT NULL,
    snapshot_id TEXT,
    reason TEXT NOT NULL,
    state_json JSONB NOT NULL,
    markdown_evidence_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (task_id, version)
);

CREATE INDEX IF NOT EXISTS idx_task_checkpoints_latest ON task_checkpoints (task_id, version DESC);

-- Content-addressed evidence objects and run-lifetime pins.
CREATE TABLE IF NOT EXISTS evidence_objects (
    evidence_id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    media_type TEXT,
    encoding TEXT,
    content_sha256 TEXT NOT NULL,
    byte_count BIGINT NOT NULL,
    estimated_tokens INTEGER,
    sensitivity TEXT NOT NULL DEFAULT 'standard',
    storage_kind TEXT NOT NULL,
    inline_body BYTEA,
    blob_path TEXT,
    metadata_json JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_evidence_dedup ON evidence_objects (kind, content_sha256);
CREATE INDEX IF NOT EXISTS idx_evidence_created_at ON evidence_objects (created_at);

CREATE TABLE IF NOT EXISTS evidence_pins (
    evidence_id TEXT NOT NULL REFERENCES evidence_objects (evidence_id) ON DELETE CASCADE,
    reason TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (evidence_id, reason)
);

CREATE INDEX IF NOT EXISTS idx_evidence_pins_reason ON evidence_pins (reason);

-- PR review records and structured findings.
CREATE TABLE IF NOT EXISTS review_records (
    review_id TEXT PRIMARY KEY,
    run_id TEXT REFERENCES agent_runs (run_id) ON DELETE SET NULL,
    repository TEXT NOT NULL,
    forge TEXT NOT NULL,
    pr_number INTEGER NOT NULL,
    base_sha TEXT,
    head_sha TEXT NOT NULL,
    incremental BOOLEAN NOT NULL DEFAULT FALSE,
    model_id TEXT,
    verdict TEXT NOT NULL,
    confidence DOUBLE PRECISION NOT NULL DEFAULT 0,
    verification_status TEXT,
    summary TEXT,
    tokens_used BIGINT NOT NULL DEFAULT 0,
    cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    duration_ms BIGINT NOT NULL DEFAULT 0,
    metadata_json JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_review_records_repo_pr ON review_records (repository, pr_number, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_review_records_head_sha ON review_records (head_sha);

CREATE TABLE IF NOT EXISTS review_findings (
    finding_id TEXT PRIMARY KEY,
    review_id TEXT NOT NULL REFERENCES review_records (review_id) ON DELETE CASCADE,
    file_path TEXT NOT NULL,
    start_line INTEGER,
    end_line INTEGER,
    severity TEXT NOT NULL,
    category TEXT,
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    suggestion TEXT,
    fingerprint TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'open',
    resolved_in_sha TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_review_findings_review ON review_findings (review_id, severity);
CREATE INDEX IF NOT EXISTS idx_review_findings_fingerprint ON review_findings (fingerprint);

-- Code/repository embeddings with optional VectorChord / pgvector native column.
CREATE TABLE IF NOT EXISTS embedding_vectors (
    vector_id TEXT PRIMARY KEY,
    repository TEXT NOT NULL,
    file_path TEXT NOT NULL,
    chunk_index INTEGER NOT NULL DEFAULT 0,
    content_sha256 TEXT NOT NULL,
    model_id TEXT NOT NULL,
    dimensions INTEGER NOT NULL,
    embedding_json JSONB,
    metadata_json JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (repository, file_path, chunk_index, model_id)
);

CREATE INDEX IF NOT EXISTS idx_embedding_vectors_repo ON embedding_vectors (repository, model_id);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = 'vector') THEN
        CREATE EXTENSION IF NOT EXISTS vector;
        IF NOT EXISTS (
            SELECT 1
            FROM information_schema.columns
            WHERE table_schema = 'public'
              AND table_name = 'embedding_vectors'
              AND column_name = 'embedding'
        ) THEN
            ALTER TABLE embedding_vectors ADD COLUMN embedding vector;
        END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = 'vchord') THEN
        CREATE EXTENSION IF NOT EXISTS vchord;
    END IF;
END
$$;
