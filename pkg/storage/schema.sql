-- Buckley Database Schema
-- Phase 3: Memory & Sessions
--
-- Recommended indexes for message queries (added for performance):
--   CREATE INDEX idx_messages_session_time ON messages(session_id, timestamp);
--   CREATE INDEX idx_messages_session_role ON messages(session_id, role);
-- These indexes optimize:
--   - Cursor-based pagination (GetMessagesWithCursor)
--   - Batch loading (GetMessagesWithSessions)
--   - Session statistics (GetSessionStats)
--   - Role-based filtering

-- Schema migrations tracking
CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- Sessions table: tracks conversation sessions
CREATE TABLE IF NOT EXISTS sessions (
    session_id TEXT PRIMARY KEY,
    principal TEXT,
    project_path TEXT,
    git_repo TEXT,
    git_branch TEXT,
    model TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    last_active TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    message_count INT DEFAULT 0,
    total_tokens INT DEFAULT 0,
    total_cost REAL DEFAULT 0.0,
    status TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','paused','completed')),
    completed_at TIMESTAMP,
    -- Pause state for workflow continuity across restarts
    pause_reason TEXT,
    pause_question TEXT,
    paused_at TIMESTAMP
);

-- Messages table: stores conversation messages
CREATE TABLE IF NOT EXISTS messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    role TEXT NOT NULL,
    content TEXT NOT NULL,
    content_json TEXT,
    content_type TEXT NOT NULL DEFAULT 'text',
    tool_calls TEXT,
    tool_call_id TEXT,
    name TEXT,
    reasoning TEXT,
    reasoning_details TEXT,
    embedding BLOB,
    timestamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    tokens INT DEFAULT 0,
    is_summary BOOLEAN DEFAULT FALSE,
    is_truncated BOOLEAN DEFAULT FALSE,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id);
CREATE INDEX IF NOT EXISTS idx_messages_timestamp ON messages(timestamp);

-- Performance indexes for message retrieval and pagination
-- Supports legacy timestamp cursors and GetSessionStats. Append-order reads
-- use idx_messages_session, whose entries include the INTEGER PRIMARY KEY id.
CREATE INDEX IF NOT EXISTS idx_messages_session_time ON messages(session_id, timestamp);

-- Performance index for role-based queries
-- Supports GetSessionStats role distribution and role-based filtering
CREATE INDEX IF NOT EXISTS idx_messages_session_role ON messages(session_id, role);

-- Message full-text search (Phase 6)
CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
    content,
    content='messages',
    content_rowid='id'
);

CREATE TRIGGER IF NOT EXISTS messages_ai AFTER INSERT ON messages BEGIN
    INSERT INTO messages_fts(rowid, content) VALUES (new.id, COALESCE(new.content, ''));
END;

CREATE TRIGGER IF NOT EXISTS messages_ad AFTER DELETE ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, content) VALUES ('delete', old.id, COALESCE(old.content, ''));
END;

CREATE TRIGGER IF NOT EXISTS messages_au AFTER UPDATE ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, content) VALUES ('delete', old.id, COALESCE(old.content, ''));
    INSERT INTO messages_fts(rowid, content) VALUES (new.id, COALESCE(new.content, ''));
END;

-- Durable foreground-command journal. Command bodies remain transcript
-- material and are projected only when a worker claims the command.
CREATE TABLE IF NOT EXISTS session_execution_state (
    session_id TEXT PRIMARY KEY,
    mode TEXT NOT NULL CHECK(mode IN ('headless','detached','adopted')),
    generation INTEGER NOT NULL DEFAULT 0 CHECK(generation >= 0 AND generation <= 1000000000000),
    reason_code TEXT,
    updated_at_ms INTEGER NOT NULL CHECK(updated_at_ms >= 0),
    CHECK(length(CAST(session_id AS BLOB)) BETWEEN 1 AND 256),
    CHECK(reason_code IS NULL OR length(CAST(reason_code AS BLOB)) <= 64),
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS session_commands (
    session_id TEXT NOT NULL,
    command_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    task_id TEXT NOT NULL CHECK(task_id = 'foreground'),
    turn_id TEXT NOT NULL,
    generation INTEGER NOT NULL DEFAULT 0 CHECK(generation >= 0),
    sequence INTEGER NOT NULL CHECK(sequence > 0 AND sequence <= 1000000000000),
    lane TEXT NOT NULL CHECK(lane IN ('work','control')),
    command_type TEXT NOT NULL,
    content TEXT NOT NULL,
    task_intent TEXT NOT NULL DEFAULT '' CHECK(task_intent IN ('','unknown','read_only','mutation')),
    input_digest TEXT NOT NULL CHECK(length(input_digest) = 64),
    accepted_by TEXT NOT NULL,
    target_command_id TEXT,
    state TEXT NOT NULL CHECK(state IN ('accepted','running','succeeded','failed','blocked','interrupted','cancelled')),
    attempt INTEGER NOT NULL DEFAULT 0 CHECK(attempt >= 0 AND attempt <= 1000000),
    lease_generation INTEGER NOT NULL DEFAULT 0 CHECK(lease_generation >= 0 AND lease_generation <= 1000000),
    lease_owner TEXT,
    lease_expires_at_ms INTEGER,
    accepted_at_ms INTEGER NOT NULL CHECK(accepted_at_ms >= 0),
    started_at_ms INTEGER,
    heartbeat_at_ms INTEGER,
    completed_at_ms INTEGER,
    error_code TEXT,
    error_text TEXT,
    outcome_json TEXT,
    completion_digest TEXT,
    completed_by TEXT,
    completion_lease_generation INTEGER,
    PRIMARY KEY(session_id, command_id),
    UNIQUE(session_id, sequence),
    UNIQUE(run_id, turn_id),
    CHECK(length(CAST(session_id AS BLOB)) BETWEEN 1 AND 256),
    CHECK(length(CAST(command_id AS BLOB)) BETWEEN 1 AND 128),
    CHECK(length(CAST(run_id AS BLOB)) BETWEEN 1 AND 128),
    CHECK(length(CAST(turn_id AS BLOB)) BETWEEN 1 AND 192),
    CHECK(length(CAST(command_type AS BLOB)) BETWEEN 1 AND 32),
    CHECK(length(CAST(content AS BLOB)) <= 1048576),
    CHECK(length(CAST(task_intent AS BLOB)) <= 32),
    CHECK(length(CAST(accepted_by AS BLOB)) BETWEEN 1 AND 128),
    CHECK(target_command_id IS NULL OR length(CAST(target_command_id AS BLOB)) BETWEEN 1 AND 128),
    CHECK(lease_owner IS NULL OR length(CAST(lease_owner AS BLOB)) BETWEEN 1 AND 128),
    CHECK(error_code IS NULL OR length(CAST(error_code AS BLOB)) <= 64),
    CHECK(error_text IS NULL OR length(CAST(error_text AS BLOB)) <= 512),
    CHECK(outcome_json IS NULL OR length(CAST(outcome_json AS BLOB)) <= 32768),
    CHECK(completion_digest IS NULL OR length(completion_digest) = 64),
    CHECK(completed_by IS NULL OR length(CAST(completed_by AS BLOB)) BETWEEN 1 AND 128),
    CHECK(lease_expires_at_ms IS NULL OR lease_expires_at_ms >= 0),
    CHECK(started_at_ms IS NULL OR started_at_ms >= 0),
    CHECK(heartbeat_at_ms IS NULL OR heartbeat_at_ms >= 0),
    CHECK(completed_at_ms IS NULL OR completed_at_ms >= 0),
    CHECK(completion_lease_generation IS NULL OR completion_lease_generation > 0),
    CHECK((state = 'running' AND lease_owner IS NOT NULL AND lease_expires_at_ms IS NOT NULL)
       OR (state <> 'running' AND lease_owner IS NULL AND lease_expires_at_ms IS NULL)),
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_session_commands_ready
    ON session_commands(session_id, lane, state, sequence);
CREATE INDEX IF NOT EXISTS idx_session_commands_lease
    ON session_commands(state, lease_expires_at_ms);
CREATE UNIQUE INDEX IF NOT EXISTS idx_session_commands_one_running_lane
    ON session_commands(session_id, lane) WHERE state = 'running';

CREATE TABLE IF NOT EXISTS session_effect_permits (
    session_id TEXT NOT NULL,
    command_id TEXT NOT NULL,
    generation INTEGER NOT NULL CHECK(generation >= 0),
    effect_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('model','tool')),
    lease_owner TEXT NOT NULL,
    lease_generation INTEGER NOT NULL CHECK(lease_generation > 0 AND lease_generation <= 1000000),
    state TEXT NOT NULL CHECK(state IN ('active','ambiguous','ended','resolved')),
    expires_at_ms INTEGER NOT NULL CHECK(expires_at_ms >= 0),
    created_at_ms INTEGER NOT NULL CHECK(created_at_ms >= 0),
    ambiguous_at_ms INTEGER CHECK(ambiguous_at_ms IS NULL OR ambiguous_at_ms >= 0),
    ended_at_ms INTEGER CHECK(ended_at_ms IS NULL OR ended_at_ms >= 0),
    resolved_at_ms INTEGER CHECK(resolved_at_ms IS NULL OR resolved_at_ms >= 0),
    resolved_by TEXT,
    resolution_reason TEXT,
    PRIMARY KEY(session_id, command_id, generation, effect_id),
    CHECK(length(CAST(session_id AS BLOB)) BETWEEN 1 AND 256),
    CHECK(length(CAST(command_id AS BLOB)) BETWEEN 1 AND 128),
    CHECK(length(CAST(effect_id AS BLOB)) BETWEEN 1 AND 512),
    CHECK(length(CAST(lease_owner AS BLOB)) BETWEEN 1 AND 128),
    CHECK(resolved_by IS NULL OR length(CAST(resolved_by AS BLOB)) BETWEEN 1 AND 128),
    CHECK(resolution_reason IS NULL OR length(CAST(resolution_reason AS BLOB)) BETWEEN 1 AND 512),
    CHECK((state = 'active' AND ambiguous_at_ms IS NULL AND ended_at_ms IS NULL
            AND resolved_at_ms IS NULL AND resolved_by IS NULL AND resolution_reason IS NULL)
       OR (state = 'ambiguous' AND ambiguous_at_ms IS NOT NULL AND ended_at_ms IS NULL
            AND resolved_at_ms IS NULL AND resolved_by IS NULL AND resolution_reason IS NULL)
       OR (state = 'ended' AND ended_at_ms IS NOT NULL
            AND resolved_at_ms IS NULL AND resolved_by IS NULL AND resolution_reason IS NULL)
       OR (state = 'resolved' AND ambiguous_at_ms IS NOT NULL AND ended_at_ms IS NULL
            AND resolved_at_ms IS NOT NULL AND resolved_by IS NOT NULL AND resolution_reason IS NOT NULL)),
    FOREIGN KEY (session_id, command_id)
        REFERENCES session_commands(session_id, command_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_session_effect_permits_active
    ON session_effect_permits(session_id, state, expires_at_ms, effect_id);

CREATE TABLE IF NOT EXISTS session_command_transcript (
    session_id TEXT NOT NULL,
    command_id TEXT NOT NULL,
    generation INTEGER NOT NULL CHECK(generation >= 0),
    ordinal INTEGER NOT NULL CHECK(ordinal >= 0 AND ordinal <= 1000000),
    message_id INTEGER UNIQUE,
    entry_json TEXT NOT NULL CHECK(length(CAST(entry_json AS BLOB)) BETWEEN 1 AND 8388608),
    entry_digest TEXT NOT NULL CHECK(length(entry_digest) = 64),
    PRIMARY KEY(session_id, command_id, generation, ordinal),
    FOREIGN KEY (session_id, command_id)
        REFERENCES session_commands(session_id, command_id) ON DELETE CASCADE,
    FOREIGN KEY (message_id) REFERENCES messages(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_session_command_transcript_message
    ON session_command_transcript(message_id);

-- Episodic memories: compacted summaries / decisions for retrieval
CREATE TABLE IF NOT EXISTS memories (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    project_path TEXT,
    kind TEXT NOT NULL,
    content TEXT NOT NULL,
    embedding BLOB NOT NULL,
    metadata TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_memories_session ON memories(session_id);
CREATE INDEX IF NOT EXISTS idx_memories_created ON memories(created_at);
CREATE INDEX IF NOT EXISTS idx_memories_project ON memories(project_path);

-- Embeddings table: vector embeddings for semantic search (Phase 6)
CREATE TABLE IF NOT EXISTS embeddings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    file_path TEXT NOT NULL UNIQUE,
    content_hash TEXT NOT NULL,
    content TEXT NOT NULL,
    embedding BLOB NOT NULL,
    metadata TEXT,
    source_mod_time TIMESTAMP,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- API calls table: tracks API usage and costs
CREATE TABLE IF NOT EXISTS api_calls (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    model TEXT NOT NULL,
    prompt_tokens INT NOT NULL,
    completion_tokens INT NOT NULL,
    cost REAL NOT NULL,
    timestamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_api_calls_session ON api_calls(session_id);
CREATE INDEX IF NOT EXISTS idx_api_calls_timestamp ON api_calls(timestamp);

-- Durable IPC event log: reconnecting clients can resume progress streams.
CREATE TABLE IF NOT EXISTS ipc_events (
    event_id TEXT PRIMARY KEY,
    session_id TEXT,
    event_type TEXT NOT NULL,
    payload_json TEXT,
    created_at TIMESTAMP NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_ipc_events_session_id ON ipc_events(session_id, event_id);

-- Feature sessions table: links sessions to feature development plans and worktrees (Phase 4)
CREATE TABLE IF NOT EXISTS feature_sessions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    plan_id TEXT NOT NULL,
    task_id TEXT,
    worktree_path TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_feature_sessions_session ON feature_sessions(session_id);
CREATE INDEX IF NOT EXISTS idx_feature_sessions_plan ON feature_sessions(plan_id);

-- Todos table: task lists for systematic plan execution
CREATE TABLE IF NOT EXISTS todos (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    content TEXT NOT NULL,
    active_form TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('pending', 'in_progress', 'completed', 'failed')),
    order_index INT NOT NULL,
    parent_id INTEGER,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    completed_at TIMESTAMP,
    error_message TEXT,
    metadata TEXT,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE,
    FOREIGN KEY (parent_id) REFERENCES todos(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_todos_session ON todos(session_id);
CREATE INDEX IF NOT EXISTS idx_todos_status ON todos(status);
CREATE INDEX IF NOT EXISTS idx_todos_order ON todos(session_id, order_index);
CREATE INDEX IF NOT EXISTS idx_todos_parent ON todos(parent_id);

-- Todo checkpoints: periodic snapshots for recovery
CREATE TABLE IF NOT EXISTS todo_checkpoints (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    checkpoint_type TEXT NOT NULL CHECK(checkpoint_type IN ('auto', 'manual', 'compaction')),
    todo_count INT NOT NULL,
    completed_count INT NOT NULL,
    conversation_summary TEXT,
    conversation_tokens INT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    metadata TEXT,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_checkpoints_session ON todo_checkpoints(session_id);
CREATE INDEX IF NOT EXISTS idx_checkpoints_created ON todo_checkpoints(created_at);

-- Session skills table: tracks active skills per session for resumability
CREATE TABLE IF NOT EXISTS session_skills (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    skill_name TEXT NOT NULL,
    activated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    activated_by TEXT NOT NULL CHECK(activated_by IN ('model', 'user', 'phase')),
    scope TEXT NOT NULL,
    is_active BOOLEAN DEFAULT TRUE,
    deactivated_at TIMESTAMP,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE,
    UNIQUE(session_id, skill_name)
);

CREATE INDEX IF NOT EXISTS idx_session_skills_session ON session_skills(session_id);
CREATE INDEX IF NOT EXISTS idx_session_skills_active ON session_skills(session_id, is_active);

-- Native provider conversation IDs for durable chat resumption.
CREATE TABLE IF NOT EXISTS provider_threads (
    session_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    thread_id TEXT NOT NULL,
    updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (session_id, provider_id),
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

-- Executions table: tracks orchestrator execution metadata
CREATE TABLE IF NOT EXISTS executions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    plan_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    session_id TEXT,
    status TEXT NOT NULL,
    validation_errors TEXT,
    verification_results TEXT,
    artifacts TEXT,
    started_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    completed_at TIMESTAMP,
    execution_time_ms INTEGER,
    retry_count INTEGER DEFAULT 0,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_executions_plan ON executions(plan_id);
CREATE INDEX IF NOT EXISTS idx_executions_task ON executions(task_id);
CREATE INDEX IF NOT EXISTS idx_executions_status ON executions(status);
CREATE INDEX IF NOT EXISTS idx_executions_session ON executions(session_id);

-- RLM scratchpad entries
CREATE TABLE IF NOT EXISTS rlm_scratchpad_entries (
    key TEXT PRIMARY KEY,
    entry_type TEXT NOT NULL,
    raw BLOB,
    summary TEXT,
    metadata TEXT,
    created_by TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_rlm_scratchpad_type ON rlm_scratchpad_entries(entry_type);
CREATE INDEX IF NOT EXISTS idx_rlm_scratchpad_created ON rlm_scratchpad_entries(created_at);

-- File search index (Phase 5)
CREATE TABLE IF NOT EXISTS fs_files (
    path TEXT PRIMARY KEY,
    checksum TEXT,
    language TEXT,
    size_bytes INTEGER,
    summary TEXT,
    updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS fs_symbols (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    file_path TEXT NOT NULL,
    name TEXT NOT NULL,
    kind TEXT NOT NULL,
    signature TEXT,
    start_line INTEGER,
    end_line INTEGER,
    FOREIGN KEY (file_path) REFERENCES fs_files(path) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS fs_imports (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    file_path TEXT NOT NULL,
    import_path TEXT NOT NULL,
    FOREIGN KEY (file_path) REFERENCES fs_files(path) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_fs_symbols_file ON fs_symbols(file_path);
CREATE INDEX IF NOT EXISTS idx_fs_symbols_name ON fs_symbols(name);
CREATE INDEX IF NOT EXISTS idx_fs_imports_file ON fs_imports(file_path);

-- API tokens for remote CLI access
CREATE TABLE IF NOT EXISTS api_tokens (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    token_hash TEXT NOT NULL,
    token_prefix TEXT NOT NULL,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    last_used_at TIMESTAMP,
    revoked INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_api_tokens_hash ON api_tokens(token_hash);

CREATE TABLE IF NOT EXISTS api_token_metadata (
    token_id TEXT PRIMARY KEY,
    owner TEXT,
    scope TEXT NOT NULL DEFAULT 'member',
    FOREIGN KEY (token_id) REFERENCES api_tokens(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS audit_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    actor TEXT,
    scope TEXT,
    action TEXT NOT NULL,
    payload TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- Operator-configurable settings (e.g., remote metadata)
CREATE TABLE IF NOT EXISTS settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- Web auth sessions for hosted UI / CLI
CREATE TABLE IF NOT EXISTS web_sessions (
    id TEXT PRIMARY KEY,
    principal TEXT NOT NULL,
    scope TEXT NOT NULL,
    token_id TEXT,
    expires_at TIMESTAMP NOT NULL,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    last_seen_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_web_sessions_expires ON web_sessions(expires_at);
CREATE INDEX IF NOT EXISTS idx_web_sessions_token_id ON web_sessions(token_id);

-- CLI tickets approved in browser (for remote login)
CREATE TABLE IF NOT EXISTS cli_tickets (
    id TEXT PRIMARY KEY,
    secret_hash TEXT NOT NULL,
    label TEXT,
    approved INTEGER NOT NULL DEFAULT 0,
    principal TEXT,
    scope TEXT,
    token_id TEXT,
    session_token TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    expires_at TIMESTAMP NOT NULL,
    consumed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_cli_tickets_expires ON cli_tickets(expires_at);

-- Session tokens for remote attach (per workflow session)
CREATE TABLE IF NOT EXISTS session_tokens (
    session_id TEXT PRIMARY KEY,
    token_hash TEXT NOT NULL,
    updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

-- Mission Control: Pending changes for approval (diff workflow)
CREATE TABLE IF NOT EXISTS pending_changes (
    id TEXT PRIMARY KEY,
    agent_id TEXT NOT NULL,
    session_id TEXT NOT NULL,
    file_path TEXT NOT NULL,
    diff TEXT NOT NULL,
    reason TEXT,
    status TEXT DEFAULT 'pending' CHECK(status IN ('pending', 'approved', 'rejected')),
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    reviewed_at TIMESTAMP,
    reviewed_by TEXT,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_pending_changes_session ON pending_changes(session_id);
CREATE INDEX IF NOT EXISTS idx_pending_changes_status ON pending_changes(status);
CREATE INDEX IF NOT EXISTS idx_pending_changes_agent ON pending_changes(agent_id);

-- Mission Control: Agent activity tracking
CREATE TABLE IF NOT EXISTS agent_activity (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    agent_id TEXT NOT NULL,
    session_id TEXT NOT NULL,
    agent_type TEXT,
    action TEXT NOT NULL,
    details TEXT,
    status TEXT DEFAULT 'active' CHECK(status IN ('active', 'idle', 'working', 'waiting', 'error', 'stopped')),
    timestamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_agent_activity_agent ON agent_activity(agent_id);
CREATE INDEX IF NOT EXISTS idx_agent_activity_session ON agent_activity(session_id);
CREATE INDEX IF NOT EXISTS idx_agent_activity_timestamp ON agent_activity(timestamp);
CREATE INDEX IF NOT EXISTS idx_agent_activity_status ON agent_activity(status);
CREATE INDEX IF NOT EXISTS idx_agent_activity_agent_timestamp_id ON agent_activity(agent_id, timestamp DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_pending_changes_agent_status ON pending_changes(agent_id, status);

-- Push notification subscriptions
CREATE TABLE IF NOT EXISTS push_subscriptions (
    id TEXT PRIMARY KEY,
    endpoint TEXT NOT NULL UNIQUE,
    p256dh TEXT NOT NULL,
    auth TEXT NOT NULL,
    principal TEXT NOT NULL,
    user_agent TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_push_subscriptions_principal ON push_subscriptions(principal);
CREATE INDEX IF NOT EXISTS idx_push_subscriptions_endpoint ON push_subscriptions(endpoint);

-- VAPID keys storage (single row)
CREATE TABLE IF NOT EXISTS vapid_keys (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    public_key TEXT NOT NULL,
    private_key TEXT NOT NULL,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- Approval policies: configurable rules for tool execution
CREATE TABLE IF NOT EXISTS approval_policies (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    is_active INTEGER NOT NULL DEFAULT 0,
    config TEXT NOT NULL,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_approval_policies_active ON approval_policies(is_active);

-- Persisted approval allowlist rules
CREATE TABLE IF NOT EXISTS approval_allowlist (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_path TEXT NOT NULL DEFAULT '',
    tool_name TEXT NOT NULL DEFAULT '',
    operation TEXT NOT NULL DEFAULT '',
    command TEXT NOT NULL DEFAULT '',
    file_path TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_approval_allowlist_unique ON approval_allowlist(
    project_path, tool_name, operation, command, file_path
);

CREATE INDEX IF NOT EXISTS idx_approval_allowlist_project ON approval_allowlist(project_path);

-- Pending tool approvals queue
CREATE TABLE IF NOT EXISTS pending_approvals (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    tool_name TEXT NOT NULL,
    tool_input TEXT NOT NULL,
    risk_score INTEGER NOT NULL DEFAULT 0,
    risk_reasons TEXT,
    status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending', 'approved', 'rejected', 'expired', 'auto')),
    decided_by TEXT,
    decided_at TIMESTAMP,
    decision_reason TEXT,
    expires_at TIMESTAMP NOT NULL,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_pending_approvals_session ON pending_approvals(session_id, status);
CREATE INDEX IF NOT EXISTS idx_pending_approvals_expires ON pending_approvals(expires_at);
CREATE INDEX IF NOT EXISTS idx_pending_approvals_status ON pending_approvals(status);

-- Tool execution audit log
CREATE TABLE IF NOT EXISTS tool_audit_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    approval_id TEXT,
    tool_name TEXT NOT NULL,
    tool_input TEXT NOT NULL,
    tool_output TEXT,
    risk_score INTEGER,
    decision TEXT NOT NULL CHECK(decision IN ('auto', 'approved', 'rejected')),
    decided_by TEXT,
    executed_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    duration_ms INTEGER,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE,
    FOREIGN KEY (approval_id) REFERENCES pending_approvals(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_tool_audit_session ON tool_audit_log(session_id);
CREATE INDEX IF NOT EXISTS idx_tool_audit_time ON tool_audit_log(executed_at);
CREATE INDEX IF NOT EXISTS idx_tool_audit_tool ON tool_audit_log(tool_name);

-- Experiments table: groups related variant runs
CREATE TABLE IF NOT EXISTS experiments (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    description TEXT,
    hypothesis TEXT,
    task_prompt TEXT NOT NULL,
    task_context TEXT,
    task_working_dir TEXT,
    task_timeout_ms INTEGER,
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK(status IN ('pending', 'running', 'completed', 'failed', 'cancelled')),
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    completed_at TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_experiments_status ON experiments(status);
CREATE INDEX IF NOT EXISTS idx_experiments_created ON experiments(created_at);

-- Experiment variants: different configurations to test
CREATE TABLE IF NOT EXISTS experiment_variants (
    id TEXT PRIMARY KEY,
    experiment_id TEXT NOT NULL,
    name TEXT NOT NULL,
    model_id TEXT NOT NULL,
    provider_id TEXT,
    system_prompt TEXT,
    temperature REAL,
    max_tokens INTEGER,
    tools_allowed TEXT,
    custom_config TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (experiment_id) REFERENCES experiments(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_variants_experiment ON experiment_variants(experiment_id);

-- Experiment runs: individual executions of variants
CREATE TABLE IF NOT EXISTS experiment_runs (
    id TEXT PRIMARY KEY,
    experiment_id TEXT NOT NULL,
    variant_id TEXT NOT NULL,
    session_id TEXT,
    branch TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK(status IN ('pending', 'running', 'completed', 'failed', 'cancelled')),
    output TEXT,
    files_changed TEXT,
    error TEXT,
    duration_ms INTEGER,
    prompt_tokens INTEGER,
    completion_tokens INTEGER,
    total_cost REAL,
    usage_json TEXT,
    cost_unknown INTEGER NOT NULL DEFAULT 0,
    tool_calls INTEGER,
    tool_successes INTEGER,
    tool_failures INTEGER,
    edit_attempts INTEGER NOT NULL DEFAULT 0,
    edit_failures INTEGER NOT NULL DEFAULT 0,
    edit_formats_json TEXT NOT NULL DEFAULT '',
    files_modified INTEGER,
    lines_changed INTEGER,
    started_at TIMESTAMP,
    completed_at TIMESTAMP,
    input_manifest_json TEXT,
    model_executions_json TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (experiment_id) REFERENCES experiments(id) ON DELETE CASCADE,
    FOREIGN KEY (variant_id) REFERENCES experiment_variants(id) ON DELETE CASCADE,
    FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_runs_experiment ON experiment_runs(experiment_id);
CREATE INDEX IF NOT EXISTS idx_runs_variant ON experiment_runs(variant_id);
CREATE INDEX IF NOT EXISTS idx_runs_status ON experiment_runs(status);

-- Success criteria definitions
CREATE TABLE IF NOT EXISTS experiment_criteria (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    experiment_id TEXT NOT NULL,
    name TEXT NOT NULL,
    criterion_type TEXT NOT NULL
        CHECK(criterion_type IN ('test_pass', 'file_exists', 'contains', 'command', 'manual')),
    target TEXT NOT NULL,
    weight REAL DEFAULT 1.0,
    FOREIGN KEY (experiment_id) REFERENCES experiments(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_criteria_experiment ON experiment_criteria(experiment_id);

-- Criterion evaluations per run
CREATE TABLE IF NOT EXISTS experiment_evaluations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id TEXT NOT NULL,
    criterion_id INTEGER NOT NULL,
    passed INTEGER NOT NULL,
    score REAL,
    details TEXT,
    evaluated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (run_id) REFERENCES experiment_runs(id) ON DELETE CASCADE,
    FOREIGN KEY (criterion_id) REFERENCES experiment_criteria(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_evaluations_run ON experiment_evaluations(run_id);
