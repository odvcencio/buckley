package storage

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"m31labs.dev/buckley/internal/sqlitepath"
	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

const defaultObserverBufferSize = 256

type observerSubscription struct {
	observer Observer
	ch       chan Event
	done     chan struct{}

	// Only invalidations survive overflow, never raw event payloads.
	resync   func(string)
	wake     chan struct{}
	missedMu sync.Mutex
	missed   map[string]struct{}
}

// Store manages SQLite database operations
type Store struct {
	db                    *sql.DB
	observers             []*observerSubscription
	observerMu            sync.RWMutex
	observerClosed        bool
	droppedObserverEvents atomic.Uint64
	stmtCache             stmtCache

	// sessionExecClock, when non-nil, overrides the database clock used by
	// session execution reads and writes. Nil uses SQLite time. The hook must
	// be installed before concurrent use of the store.
	sessionExecClock func() int64
}

// ErrStoreClosed indicates the underlying database connection is unavailable.
var ErrStoreClosed = errors.New("storage: closed")

// New creates a new Store backed by SQLite at the given path, initializing WAL mode, foreign keys, and all required tables.
func New(dbPath string) (*Store, error) {
	filePath, onDisk := sqlitepath.FromDSN(dbPath)
	if onDisk {
		// Ensure parent directory exists for on-disk databases. (SQLite state can
		// include sensitive prompts/artifacts; default to private permissions.)
		if dir := filepath.Dir(filePath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("failed to create database directory: %w", err)
			}
		}
		if err := ensurePrivateSQLiteFile(filePath); err != nil {
			return nil, err
		}
	}

	// _txlock=immediate acquires the write lock at BEGIN rather than at the
	// first write statement, avoiding SQLite read->write upgrade SQLITE_BUSY
	// errors that busy_timeout alone cannot resolve.
	pragmas := "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-32000)&_pragma=mmap_size(268435456)&_txlock=immediate"
	if strings.Contains(dbPath, "?") {
		dbPath += "&" + pragmas
	} else {
		dbPath += "?" + pragmas
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(0)
	if err := EnableSQLiteIncrementalVacuum(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("enable incremental vacuum: %w", err)
	}

	if err := EnableSQLiteWAL(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("failed to enable WAL mode: %w", err)
	}

	// Run migrations
	if err := runMigrations(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("failed to run migrations: %w", err)
	}

	return &Store{db: db}, nil
}

func ensurePrivateSQLiteFile(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("db path cannot be empty")
	}

	if info, err := os.Stat(path); err == nil {
		if info.Mode().IsRegular() && info.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(path, 0o600); err != nil {
				return fmt.Errorf("restrict db file permissions: %w", err)
			}
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat db path: %w", err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil
		}
		return fmt.Errorf("create db file: %w", err)
	}
	return f.Close()
}

// Close closes the database connection and stops observer workers.
func (s *Store) Close() error {
	s.observerMu.Lock()
	if !s.observerClosed {
		s.observerClosed = true
		for _, sub := range s.observers {
			close(sub.done)
		}
		s.observers = nil
	}
	s.observerMu.Unlock()

	s.clearStmtCache()
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB returns the underlying database connection
func (s *Store) DB() *sql.DB {
	return s.db
}

// AddObserver registers a new observer that will receive storage events in FIFO
// order on a dedicated bounded worker goroutine.
func (s *Store) AddObserver(observer Observer) {
	s.AddObserverWithResync(observer, nil)
}

// AddObserverWithResync also schedules a session refresh on the same worker
// when a committed change could not be queued. Repeated drops coalesce by ID.
func (s *Store) AddObserverWithResync(observer Observer, resync func(string)) {
	if observer == nil {
		return
	}
	s.observerMu.Lock()
	if s.observerClosed {
		s.observerMu.Unlock()
		return
	}
	sub := &observerSubscription{
		observer: observer,
		ch:       make(chan Event, defaultObserverBufferSize),
		done:     make(chan struct{}),
	}
	if resync != nil {
		sub.resync = resync
		sub.wake = make(chan struct{}, 1)
	}
	s.observers = append(s.observers, sub)
	s.observerMu.Unlock()

	go runObserverWorker(sub)
}

func runObserverWorker(sub *observerSubscription) {
	for {
		select {
		case <-sub.done:
			return
		case event := <-sub.ch:
			sub.observer.HandleStorageEvent(event)
		case <-sub.wake:
			sub.missedMu.Lock()
			missed := sub.missed
			sub.missed = nil
			sub.missedMu.Unlock()
			for id := range missed {
				sub.resync(id)
			}
		}
	}
}

// DroppedObserverEvents returns the number of storage events dropped because an
// observer's bounded queue was full.
func (s *Store) DroppedObserverEvents() uint64 {
	return s.droppedObserverEvents.Load()
}

// notify fans out events to observers without blocking the writer.
// Each observer has a single dedicated worker goroutine backed by a bounded
// channel so high-frequency writes cannot spawn unbounded goroutines or deliver
// out-of-order storms.
func (s *Store) notify(event Event) {
	s.observerMu.RLock()
	defer s.observerMu.RUnlock()
	if s.observerClosed {
		return
	}

	for _, sub := range s.observers {
		select {
		case sub.ch <- event:
		default:
			s.droppedObserverEvents.Add(1)
			// Message creation is always followed by the committed session update.
			if sub.resync != nil && event.SessionID != "" && event.Type != EventMessageCreated {
				sub.missedMu.Lock()
				if sub.missed == nil {
					sub.missed = make(map[string]struct{})
				}
				sub.missed[event.SessionID] = struct{}{}
				sub.missedMu.Unlock()
				select {
				case sub.wake <- struct{}{}:
				default:
				}
			}
		}
	}
}

// migrations is the ordered list of all migrations
var migrations = []SQLiteMigration{
	{1, "initial_schema", func(db MigrationDB) error { return nil }}, // Base schema from schemaSQL
	{2, "session_columns", ensureSessionSchema},
	{3, "message_columns", ensureMessagesSchema},
	{4, "memories_columns", ensureMemoriesSchema},
	{5, "embeddings_columns", ensureEmbeddingsSchema},
	{6, "pending_approvals_reason", ensurePendingApprovalsSchema},
	{7, "session_principal", ensureSessionsPrincipalSchema},
	{8, "session_principal_backfill", backfillSessionsPrincipal},
	{9, "rlm_scratchpad_entries", ensureScratchpadSchema},
	{10, "messages_search", ensureMessagesSearchSchema},
	{11, "memories_project_path", ensureMemoriesSchema},
	{12, "message_tool_turns", ensureMessagesSchema},
	{13, "provider_threads", ensureProviderThreadsSchema},
	{14, "session_model", ensureSessionSchema},
	{15, "ipc_events", ensureIPCEventsSchema},
	{16, "normalize_legacy_timestamps", normalizeLegacyTimestamps},
	{17, "normalize_session_lifecycle_timestamps", normalizeLegacyTimestamps},
	{18, "provider_continuations", ensureProviderContinuationsSchema},
	{19, "model_behavior_profiles", ensureModelBehaviorProfilesSchema},
	{20, "normalize_fixed_width_timestamps", normalizeLegacyTimestamps},
	{21, "session_command_journal", ensureSessionExecSchema},
	{22, "session_execution_state", ensureSessionExecutionStateSchema},
	{23, "session_effect_permits", ensureSessionEffectPermitSchema},
	{24, "web_session_token_index", ensureWebSessionTokenIndex},
	{25, "model_behavior_profile_promotions", ensureModelBehaviorProfilePromotionsSchema},
	{26, "session_command_task_intent", ensureSessionCommandTaskIntentSchema},
	{27, "experiment_run_input_manifest", ensureExperimentRunInputManifestSchema},
	{28, "experiment_run_model_executions", ensureExperimentRunModelExecutionsSchema},
	{29, "experiment_run_usage_evidence", ensureExperimentRunUsageEvidenceSchema},
	{30, "message_summary_index", func(db MigrationDB) error {
		_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_messages_summary ON messages(session_id, id) WHERE is_summary = 1`)
		return err
	}},
	{31, "experiment_run_edit_metrics", ensureExperimentEditMetrics},
}

func ensureExperimentEditMetrics(db MigrationDB) error {
	if !tableExists(db, "experiment_runs") {
		return nil
	}
	for _, column := range []struct{ name, definition string }{
		{"edit_attempts", "INTEGER NOT NULL DEFAULT 0"},
		{"edit_failures", "INTEGER NOT NULL DEFAULT 0"},
		{"edit_formats_json", "TEXT NOT NULL DEFAULT ''"},
	} {
		name := column.name
		var count int
		if err := db.QueryRow("SELECT count(*) FROM pragma_table_info('experiment_runs') WHERE name=?", name).Scan(&count); err != nil {
			return fmt.Errorf("inspect experiment metrics: %w", err)
		}
		if count == 0 {
			if _, err := db.Exec("ALTER TABLE experiment_runs ADD COLUMN " + name + " " + column.definition); err != nil {
				return fmt.Errorf("add experiment_runs.%s: %w", name, err)
			}
		}
	}
	return nil
}

// sqliteTimestampLayout keeps every fractional second at nine digits.
//
// Timestamps are stored as TEXT and ordered as TEXT. time.RFC3339Nano removes
// trailing zeros, so a time whose nanoseconds end in zero serializes shorter
// than its neighbours: ".0174334Z" sorts after ".017433497Z" because "Z" is
// above "9" in ASCII. Rows then come back out of chronological order, and
// LIMIT/OFFSET paging over that order can repeat or skip a row. A fixed width
// makes the lexicographic order match the chronological one.
const sqliteTimestampLayout = "2006-01-02T15:04:05.000000000Z07:00"

func sqliteTimestamp(value time.Time) string {
	return value.UTC().Format(sqliteTimestampLayout)
}

func normalizeLegacyTimestamps(db MigrationDB) error {
	for _, target := range []struct{ table, column string }{
		{"sessions", "created_at"}, {"sessions", "last_active"},
		{"sessions", "completed_at"},
		{"messages", "timestamp"}, {"api_calls", "timestamp"}, {"ipc_events", "created_at"},
	} {
		rows, err := db.Query("SELECT rowid, " + target.column + " FROM " + target.table + " WHERE " + target.column + " IS NOT NULL")
		if err != nil {
			return fmt.Errorf("read legacy %s.%s: %w", target.table, target.column, err)
		}
		type timestampRow struct {
			id  int64
			raw string
		}
		var values []timestampRow
		for rows.Next() {
			var id int64
			var raw string
			if err := rows.Scan(&id, &raw); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan legacy %s.%s: %w", target.table, target.column, err)
			}
			values = append(values, timestampRow{id: id, raw: raw})
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, value := range values {
			if parsed := parseSQLiteTimestamp(value.raw); !parsed.IsZero() && value.raw != sqliteTimestamp(parsed) {
				if _, err := db.Exec("UPDATE "+target.table+" SET "+target.column+" = ? WHERE rowid = ?", sqliteTimestamp(parsed), value.id); err != nil {
					return fmt.Errorf("normalize %s.%s: %w", target.table, target.column, err)
				}
			}
		}
	}
	return nil
}

func ensureIPCEventsSchema(db MigrationDB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS ipc_events (
		event_id TEXT PRIMARY KEY,
		session_id TEXT,
		event_type TEXT NOT NULL,
		payload_json TEXT,
		created_at TIMESTAMP NOT NULL
	)`); err != nil {
		return fmt.Errorf("create ipc_events: %w", err)
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_ipc_events_session_id ON ipc_events(session_id, event_id)`); err != nil {
		return fmt.Errorf("index ipc_events: %w", err)
	}
	return nil
}

func ensureProviderThreadsSchema(db MigrationDB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS provider_threads (
		session_id TEXT NOT NULL,
		provider_id TEXT NOT NULL,
		thread_id TEXT NOT NULL,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (session_id, provider_id),
		FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
	)`)
	if err != nil {
		return fmt.Errorf("create provider_threads: %w", err)
	}
	return nil
}

func ensureProviderContinuationsSchema(db MigrationDB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS provider_continuations (
		session_id TEXT NOT NULL,
		provider_id TEXT NOT NULL,
		model_id TEXT NOT NULL,
		state TEXT NOT NULL,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (session_id, provider_id, model_id),
		FOREIGN KEY (session_id) REFERENCES sessions(session_id) ON DELETE CASCADE
	)`)
	if err != nil {
		return fmt.Errorf("create provider_continuations: %w", err)
	}
	return nil
}

func ensureModelBehaviorProfilesSchema(db MigrationDB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS model_behavior_profiles (
		model_id TEXT NOT NULL,
		profile_version TEXT NOT NULL,
		profile_digest TEXT NOT NULL,
		profile_json TEXT NOT NULL,
		measured_at TIMESTAMP,
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (model_id, profile_version)
	)`); err != nil {
		return fmt.Errorf("create model_behavior_profiles: %w", err)
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_model_behavior_profiles_latest ON model_behavior_profiles(model_id, measured_at, profile_version)`); err != nil {
		return fmt.Errorf("index model_behavior_profiles: %w", err)
	}
	return nil
}

func ensureModelBehaviorProfilePromotionsSchema(db MigrationDB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS model_behavior_profile_promotions (
		model_id TEXT PRIMARY KEY,
		profile_version TEXT NOT NULL,
		promoted_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (model_id, profile_version)
			REFERENCES model_behavior_profiles(model_id, profile_version)
			ON DELETE RESTRICT
	)`); err != nil {
		return fmt.Errorf("create model_behavior_profile_promotions: %w", err)
	}
	return nil
}

func ensureWebSessionTokenIndex(db MigrationDB) error {
	if _, err := db.Exec(`
		DELETE FROM web_sessions
		WHERE COALESCE(token_id, '') <> ''
		  AND NOT EXISTS (
			SELECT 1
			FROM api_tokens source
			WHERE source.id = web_sessions.token_id AND source.revoked = 0
		  )
	`); err != nil {
		return fmt.Errorf("remove inactive-token web sessions: %w", err)
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_web_sessions_token_id ON web_sessions(token_id)`); err != nil {
		return fmt.Errorf("index web sessions by token: %w", err)
	}
	return nil
}

func ensureExperimentRunInputManifestSchema(db MigrationDB) error {
	if !tableExists(db, "experiment_runs") {
		return nil
	}
	rows, err := db.Query(`PRAGMA table_info(experiment_runs)`)
	if err != nil {
		return fmt.Errorf("inspect experiment_runs columns: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan experiment_runs column: %w", err)
		}
		if name == "input_manifest_json" {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE experiment_runs ADD COLUMN input_manifest_json TEXT`); err != nil {
		return fmt.Errorf("add experiment_runs.input_manifest_json: %w", err)
	}
	return nil
}

func ensureExperimentRunModelExecutionsSchema(db MigrationDB) error {
	if !tableExists(db, "experiment_runs") {
		return nil
	}
	rows, err := db.Query(`PRAGMA table_info(experiment_runs)`)
	if err != nil {
		return fmt.Errorf("inspect experiment_runs columns: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan experiment_runs column: %w", err)
		}
		if name == "model_executions_json" {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE experiment_runs ADD COLUMN model_executions_json TEXT`); err != nil {
		return fmt.Errorf("add experiment_runs.model_executions_json: %w", err)
	}
	return nil
}

func ensureExperimentRunUsageEvidenceSchema(db MigrationDB) error {
	if !tableExists(db, "experiment_runs") {
		return nil
	}
	rows, err := db.Query(`PRAGMA table_info(experiment_runs)`)
	if err != nil {
		return fmt.Errorf("inspect experiment_runs columns: %w", err)
	}
	defer rows.Close()
	columns := map[string]struct{}{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan experiment_runs column: %w", err)
		}
		columns[name] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, ok := columns["usage_json"]; !ok {
		if _, err := db.Exec(`ALTER TABLE experiment_runs ADD COLUMN usage_json TEXT`); err != nil {
			return fmt.Errorf("add experiment_runs.usage_json: %w", err)
		}
	}
	if _, ok := columns["cost_unknown"]; !ok {
		if _, err := db.Exec(`ALTER TABLE experiment_runs ADD COLUMN cost_unknown INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add experiment_runs.cost_unknown: %w", err)
		}
	}
	return nil
}

// runMigrations runs the schema migrations with version tracking
func runMigrations(db *sql.DB) error {
	return MigrateSQLiteWithSetup(db, "schema_migrations", migrations, func(migrationDB MigrationDB) error {
		// Legacy column repair must precede base schema because schema.sql has
		// indexes over columns older databases may not yet carry.
		if err := runPreSchemaMigrations(migrationDB); err != nil {
			return fmt.Errorf("pre-schema migrations: %w", err)
		}
		if _, err := migrationDB.Exec(schemaSQL); err != nil {
			return fmt.Errorf("apply base schema: %w", err)
		}
		return nil
	})
}

// runPreSchemaMigrations adds missing columns to existing tables before the
// base schema is applied. This prevents failures when schema.sql references
// columns that don't exist in old databases.
func runPreSchemaMigrations(db MigrationDB) error {
	// Check if sessions table exists and add missing columns
	if tableExists(db, "sessions") {
		if err := ensureSessionSchema(db); err != nil {
			return fmt.Errorf("ensure session schema: %w", err)
		}
	}

	// Check if memories table exists and add missing columns
	if tableExists(db, "memories") {
		if err := ensureMemoriesSchema(db); err != nil {
			return fmt.Errorf("ensure memories schema: %w", err)
		}
	}
	if tableExists(db, "messages") {
		if err := ensureMessagesSchema(db); err != nil {
			return fmt.Errorf("ensure messages schema: %w", err)
		}
	}

	return nil
}

// tableExists checks if a table exists in the database
func tableExists(db MigrationDB, tableName string) bool {
	var count int
	err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", tableName).Scan(&count)
	return err == nil && count > 0
}

// getSchemaVersion returns the current schema version (0 if no migrations applied)
func getSchemaVersion(db *sql.DB) (int, error) {
	var version int
	err := db.QueryRow("SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&version)
	if err != nil {
		// Table might not exist yet (first run before schemaSQL applied)
		if strings.Contains(err.Error(), "no such table") {
			return 0, nil
		}
		return 0, fmt.Errorf("querying schema version: %w", err)
	}
	return version, nil
}

// GetSchemaVersion returns the current schema version for external use
func (s *Store) GetSchemaVersion() (int, error) {
	return getSchemaVersion(s.db)
}

// GetMigrationHistory returns the list of applied migrations
func (s *Store) GetMigrationHistory() ([]struct {
	Version   int
	Name      string
	AppliedAt string
}, error) {
	rows, err := s.db.Query("SELECT version, name, applied_at FROM schema_migrations ORDER BY version")
	if err != nil {
		return nil, fmt.Errorf("querying migration history: %w", err)
	}
	defer rows.Close()

	var history []struct {
		Version   int
		Name      string
		AppliedAt string
	}
	for rows.Next() {
		var h struct {
			Version   int
			Name      string
			AppliedAt string
		}
		if err := rows.Scan(&h.Version, &h.Name, &h.AppliedAt); err != nil {
			return nil, fmt.Errorf("scanning migration history: %w", err)
		}
		history = append(history, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating migration history: %w", err)
	}
	return history, nil
}

func ensureSessionSchema(db MigrationDB) error {
	rows, err := db.Query(`PRAGMA table_info(sessions)`)
	if err != nil {
		return fmt.Errorf("session pragma: %w", err)
	}
	defer rows.Close()

	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan session pragma: %w", err)
		}
		cols[strings.ToLower(name)] = true
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterating session columns: %w", err)
	}

	if !cols["status"] {
		if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN status TEXT NOT NULL DEFAULT 'active'`); err != nil {
			return fmt.Errorf("add session status: %w", err)
		}
		if _, err := db.Exec(`UPDATE sessions SET status = 'active' WHERE status IS NULL OR status = ''`); err != nil {
			return fmt.Errorf("backfill session status: %w", err)
		}
	}

	if !cols["completed_at"] {
		if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN completed_at TIMESTAMP`); err != nil {
			return fmt.Errorf("add session completed_at: %w", err)
		}
	}

	if !cols["project_path"] {
		if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN project_path TEXT`); err != nil {
			return fmt.Errorf("add session project_path: %w", err)
		}
	}

	if !cols["git_repo"] {
		if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN git_repo TEXT`); err != nil {
			return fmt.Errorf("add session git_repo: %w", err)
		}
	}

	if !cols["git_branch"] {
		if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN git_branch TEXT`); err != nil {
			return fmt.Errorf("add session git_branch: %w", err)
		}
	}

	if !cols["model"] {
		if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN model TEXT`); err != nil {
			return fmt.Errorf("add session model: %w", err)
		}
	}

	return nil
}

func ensureSessionsPrincipalSchema(db MigrationDB) error {
	rows, err := db.Query(`PRAGMA table_info(sessions)`)
	if err != nil {
		return fmt.Errorf("session pragma: %w", err)
	}
	defer rows.Close()

	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan session pragma: %w", err)
		}
		cols[strings.ToLower(name)] = true
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterating session principal columns: %w", err)
	}

	if cols["principal"] {
		return nil
	}

	if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN principal TEXT`); err != nil {
		return fmt.Errorf("add sessions principal: %w", err)
	}

	return nil
}

func backfillSessionsPrincipal(db MigrationDB) error {
	if _, err := db.Exec(`UPDATE sessions SET principal = 'anonymous' WHERE principal IS NULL OR TRIM(principal) = ''`); err != nil {
		return fmt.Errorf("backfill sessions principal: %w", err)
	}
	return nil
}

func ensureMessagesSchema(db MigrationDB) error {
	rows, err := db.Query(`PRAGMA table_info(messages)`)
	if err != nil {
		return fmt.Errorf("messages pragma: %w", err)
	}
	defer rows.Close()

	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notNull int
			dflt    any
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan messages pragma: %w", err)
		}
		cols[strings.ToLower(name)] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterating message columns: %w", err)
	}

	if !cols["content_json"] {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN content_json TEXT`); err != nil {
			return fmt.Errorf("add messages.content_json: %w", err)
		}
	}
	if !cols["content_type"] {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN content_type TEXT NOT NULL DEFAULT 'text'`); err != nil {
			return fmt.Errorf("add messages.content_type: %w", err)
		}
	}
	if !cols["tool_calls"] {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN tool_calls TEXT`); err != nil {
			return fmt.Errorf("add messages.tool_calls: %w", err)
		}
	}
	if !cols["tool_call_id"] {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN tool_call_id TEXT`); err != nil {
			return fmt.Errorf("add messages.tool_call_id: %w", err)
		}
	}
	if !cols["name"] {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN name TEXT`); err != nil {
			return fmt.Errorf("add messages.name: %w", err)
		}
	}
	if !cols["reasoning"] {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN reasoning TEXT`); err != nil {
			return fmt.Errorf("add messages.reasoning: %w", err)
		}
	}
	if !cols["reasoning_details"] {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN reasoning_details TEXT`); err != nil {
			return fmt.Errorf("add messages.reasoning_details: %w", err)
		}
	}
	if !cols["is_truncated"] {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN is_truncated BOOLEAN DEFAULT FALSE`); err != nil {
			return fmt.Errorf("add messages.is_truncated: %w", err)
		}
	}
	return nil
}
