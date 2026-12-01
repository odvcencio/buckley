package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/durability/jobrunner"
)

// DBRole aliases jobrunner.DBRole so control-plane and runner role constants
// are shared consistently across durability packages.
type DBRole = jobrunner.DBRole

const (
	DBRoleControlPlane DBRole = jobrunner.DBRoleControlPlane
	DBRoleRunner       DBRole = jobrunner.DBRoleRunner
)

var (
	// ErrNotFound indicates a requested record does not exist in PostgreSQL.
	ErrNotFound = errors.New("postgres durability record not found")

	// ErrRoleNotPermitted indicates the store's configured DBRole is not allowed
	// to perform the requested operation (e.g. DDL or pin deletion by a runner).
	ErrRoleNotPermitted = errors.New("operation not permitted for database role")

	// ErrRoleMismatch indicates the active PostgreSQL session current_user does
	// not match the Store's required role.
	ErrRoleMismatch = errors.New("active PostgreSQL role mismatch")
)

// AgentRun mirrors the agent_runs table row.
type AgentRun struct {
	RunID       string
	SessionID   string
	ParentRunID string
	TaskID      string
	AgentID     string
	ModelID     string
	ProviderID  string
	Backend     string
	Status      string
	StartedAt   time.Time
	EndedAt     *time.Time
	BudgetJSON  string
	OutcomeJSON string
}

// RunEvent mirrors the run_events table row.
type RunEvent struct {
	EventID          string
	RunID            string
	Sequence         int64
	EventType        string
	Timestamp        time.Time
	TaskID           string
	AgentID          string
	ModelID          string
	ProviderID       string
	Backend          string
	SnapshotID       string
	PayloadJSON      string
	EvidenceIDsJSON  string
	ReceiptIDsJSON   string
	RedactionVersion string
}

// ExecutionStep mirrors the execution_steps table row.
type ExecutionStep struct {
	RunID            string
	TaskID           string
	StepID           string
	Kind             string
	IdempotencyKey   string
	Status           string
	Attempt          int
	ClaimGeneration  int
	InputDigest      string
	OutputDigest     string
	OutputEvidenceID string
	ErrorText        string
	DispatchState    string
	StartedAt        time.Time
	CompletedAt      *time.Time
}

// EvidencePin mirrors the evidence_pins table row.
type EvidencePin struct {
	EvidenceID string
	Reason     string
	CreatedAt  time.Time
}

// Store provides role-enforced PostgreSQL persistence over stdlib database/sql.
type Store struct {
	db   *sql.DB
	role DBRole
}

// NewStore creates a PostgreSQL durable Store pinned to role.
func NewStore(db *sql.DB, role DBRole) (*Store, error) {
	if db == nil {
		return nil, errors.New("postgres store: db is required")
	}
	if !role.Valid() {
		return nil, fmt.Errorf("postgres store: unsupported role %q (expected %q or %q)", role, DBRoleControlPlane, DBRoleRunner)
	}
	return &Store{
		db:   db,
		role: role,
	}, nil
}

// Role returns the database role enforced by this Store.
func (s *Store) Role() DBRole {
	return s.role
}

// EnsureRole verifies that the active PostgreSQL session's current_user matches
// the Store's expected role, failing closed on any privilege mismatch.
func (s *Store) EnsureRole(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var currentUser string
	if err := s.db.QueryRowContext(ctx, `SELECT current_user`).Scan(&currentUser); err != nil {
		return fmt.Errorf("query current_user: %w", err)
	}
	normalized := strings.ToLower(strings.TrimSpace(currentUser))
	expected := strings.ToLower(string(s.role))
	if normalized == "" {
		return fmt.Errorf("%w: empty current_user", ErrRoleMismatch)
	}
	if s.role == DBRoleRunner {
		if err := jobrunner.StrictRunnerRolePolicy().ValidateRunnerDSN("postgres://" + normalized + "@localhost/buckley"); err != nil {
			return fmt.Errorf("%w: runner session connected as %q: %v", ErrRoleMismatch, currentUser, err)
		}
	}
	if normalized != expected {
		return fmt.Errorf("%w: expected %q, connected as %q", ErrRoleMismatch, expected, currentUser)
	}
	return nil
}

// ApplyMigrations applies the embedded ADR-0014 PostgreSQL migrations inside a
// transaction. Only DBRoleControlPlane is permitted to apply DDL migrations.
func (s *Store) ApplyMigrations(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.role != DBRoleControlPlane {
		return fmt.Errorf("%w: ApplyMigrations requires %q, store has %q", ErrRoleNotPermitted, DBRoleControlPlane, s.role)
	}
	if err := s.EnsureRole(ctx); err != nil {
		return fmt.Errorf("apply migrations role check: %w", err)
	}

	stmts := MigrationStatements()
	if len(stmts) == 0 {
		return errors.New("apply migrations: no migration statements embedded")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	for i, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply migration statement %d: %w", i+1, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migrations: %w", err)
	}
	return nil
}

// CreateRun inserts a new agent_runs row.
func (s *Store) CreateRun(ctx context.Context, run AgentRun) error {
	if strings.TrimSpace(run.RunID) == "" {
		return errors.New("create run: run_id is required")
	}
	if strings.TrimSpace(run.SessionID) == "" {
		return errors.New("create run: session_id is required")
	}
	if strings.TrimSpace(run.Status) == "" {
		return errors.New("create run: status is required")
	}
	startedAt := run.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}

	const query = `
INSERT INTO agent_runs (
	run_id, session_id, parent_run_id, task_id, agent_id,
	model_id, provider_id, backend, status, started_at,
	ended_at, budget_json, outcome_json
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`

	_, err := s.db.ExecContext(ctx, query,
		run.RunID,
		run.SessionID,
		nullableString(run.ParentRunID),
		nullableString(run.TaskID),
		nullableString(run.AgentID),
		nullableString(run.ModelID),
		nullableString(run.ProviderID),
		nullableString(run.Backend),
		run.Status,
		startedAt.UTC(),
		nullableTime(run.EndedAt),
		nullableString(run.BudgetJSON),
		nullableString(run.OutcomeJSON),
	)
	if err != nil {
		return fmt.Errorf("create run %s: %w", run.RunID, err)
	}
	return nil
}

// GetRun retrieves an agent_runs row by run_id.
func (s *Store) GetRun(ctx context.Context, runID string) (AgentRun, error) {
	if strings.TrimSpace(runID) == "" {
		return AgentRun{}, errors.New("get run: run_id is required")
	}

	const query = `
SELECT run_id, session_id, parent_run_id, task_id, agent_id,
       model_id, provider_id, backend, status, started_at,
       ended_at, budget_json, outcome_json
FROM agent_runs
WHERE run_id = $1`

	var (
		run                                                     AgentRun
		parentRunID, taskID, agentID, modelID, providerID       sql.NullString
		backend, budgetJSON, outcomeJSON                        sql.NullString
		endedAt                                                 sql.NullTime
	)
	err := s.db.QueryRowContext(ctx, query, runID).Scan(
		&run.RunID,
		&run.SessionID,
		&parentRunID,
		&taskID,
		&agentID,
		&modelID,
		&providerID,
		&backend,
		&run.Status,
		&run.StartedAt,
		&endedAt,
		&budgetJSON,
		&outcomeJSON,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentRun{}, fmt.Errorf("%w: run %s", ErrNotFound, runID)
	}
	if err != nil {
		return AgentRun{}, fmt.Errorf("get run %s: %w", runID, err)
	}
	run.ParentRunID = parentRunID.String
	run.TaskID = taskID.String
	run.AgentID = agentID.String
	run.ModelID = modelID.String
	run.ProviderID = providerID.String
	run.Backend = backend.String
	run.BudgetJSON = budgetJSON.String
	run.OutcomeJSON = outcomeJSON.String
	if endedAt.Valid {
		ts := endedAt.Time.UTC()
		run.EndedAt = &ts
	}
	return run, nil
}

// UpdateRunStatus updates status, ended_at, and outcome_json for a run.
func (s *Store) UpdateRunStatus(ctx context.Context, runID, status string, endedAt *time.Time, outcomeJSON string) error {
	if strings.TrimSpace(runID) == "" {
		return errors.New("update run status: run_id is required")
	}
	if strings.TrimSpace(status) == "" {
		return errors.New("update run status: status is required")
	}

	const query = `
UPDATE agent_runs
SET status = $2, ended_at = $3, outcome_json = $4
WHERE run_id = $1`

	res, err := s.db.ExecContext(ctx, query, runID, status, nullableTime(endedAt), nullableString(outcomeJSON))
	if err != nil {
		return fmt.Errorf("update run status %s: %w", runID, err)
	}
	if rows, err := res.RowsAffected(); err == nil && rows == 0 {
		return fmt.Errorf("%w: run %s", ErrNotFound, runID)
	}
	return nil
}

// AppendEvent appends an event row to run_events.
func (s *Store) AppendEvent(ctx context.Context, event RunEvent) error {
	if strings.TrimSpace(event.EventID) == "" {
		return errors.New("append event: event_id is required")
	}
	if strings.TrimSpace(event.RunID) == "" {
		return errors.New("append event: run_id is required")
	}
	if strings.TrimSpace(event.EventType) == "" {
		return errors.New("append event: event_type is required")
	}
	ts := event.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	redaction := event.RedactionVersion
	if strings.TrimSpace(redaction) == "" {
		redaction = "v1"
	}

	const query = `
INSERT INTO run_events (
	event_id, run_id, sequence, event_type, timestamp,
	task_id, agent_id, model_id, provider_id, backend,
	snapshot_id, payload_json, evidence_ids_json, receipt_ids_json, redaction_version
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`

	_, err := s.db.ExecContext(ctx, query,
		event.EventID,
		event.RunID,
		event.Sequence,
		event.EventType,
		ts.UTC(),
		nullableString(event.TaskID),
		nullableString(event.AgentID),
		nullableString(event.ModelID),
		nullableString(event.ProviderID),
		nullableString(event.Backend),
		nullableString(event.SnapshotID),
		nullableString(event.PayloadJSON),
		nullableString(event.EvidenceIDsJSON),
		nullableString(event.ReceiptIDsJSON),
		redaction,
	)
	if err != nil {
		return fmt.Errorf("append event %s: %w", event.EventID, err)
	}
	return nil
}

// ListEvents returns ordered run_events for runID with sequence > afterSequence.
func (s *Store) ListEvents(ctx context.Context, runID string, afterSequence int64) ([]RunEvent, error) {
	if strings.TrimSpace(runID) == "" {
		return nil, errors.New("list events: run_id is required")
	}

	const query = `
SELECT event_id, run_id, sequence, event_type, timestamp,
       task_id, agent_id, model_id, provider_id, backend,
       snapshot_id, payload_json, evidence_ids_json, receipt_ids_json, redaction_version
FROM run_events
WHERE run_id = $1 AND sequence > $2
ORDER BY sequence ASC`

	rows, err := s.db.QueryContext(ctx, query, runID, afterSequence)
	if err != nil {
		return nil, fmt.Errorf("list events for run %s: %w", runID, err)
	}
	defer rows.Close()

	var events []RunEvent
	for rows.Next() {
		var (
			ev                                                 RunEvent
			taskID, agentID, modelID, providerID, backend      sql.NullString
			snapshotID, payloadJSON, evidenceIDs, receiptIDs   sql.NullString
		)
		if err := rows.Scan(
			&ev.EventID,
			&ev.RunID,
			&ev.Sequence,
			&ev.EventType,
			&ev.Timestamp,
			&taskID,
			&agentID,
			&modelID,
			&providerID,
			&backend,
			&snapshotID,
			&payloadJSON,
			&evidenceIDs,
			&receiptIDs,
			&ev.RedactionVersion,
		); err != nil {
			return nil, fmt.Errorf("scan run event: %w", err)
		}
		ev.TaskID = taskID.String
		ev.AgentID = agentID.String
		ev.ModelID = modelID.String
		ev.ProviderID = providerID.String
		ev.Backend = backend.String
		ev.SnapshotID = snapshotID.String
		ev.PayloadJSON = payloadJSON.String
		ev.EvidenceIDsJSON = evidenceIDs.String
		ev.ReceiptIDsJSON = receiptIDs.String
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate run events: %w", err)
	}
	return events, nil
}

// UpsertStep inserts or updates an execution_steps journal entry.
func (s *Store) UpsertStep(ctx context.Context, step ExecutionStep) error {
	if strings.TrimSpace(step.RunID) == "" || strings.TrimSpace(step.StepID) == "" {
		return errors.New("upsert step: run_id and step_id are required")
	}
	if strings.TrimSpace(step.Kind) == "" || strings.TrimSpace(step.IdempotencyKey) == "" {
		return errors.New("upsert step: kind and idempotency_key are required")
	}
	if strings.TrimSpace(step.Status) == "" {
		return errors.New("upsert step: status is required")
	}
	if step.Attempt <= 0 {
		step.Attempt = 1
	}
	if step.ClaimGeneration <= 0 {
		step.ClaimGeneration = 1
	}
	startedAt := step.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}

	const query = `
INSERT INTO execution_steps (
	run_id, task_id, step_id, kind, idempotency_key,
	status, attempt, claim_generation, input_digest, output_digest,
	output_evidence_id, error_text, dispatch_state, started_at, completed_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
ON CONFLICT (run_id, step_id) DO UPDATE SET
	status = EXCLUDED.status,
	attempt = EXCLUDED.attempt,
	claim_generation = EXCLUDED.claim_generation,
	output_digest = EXCLUDED.output_digest,
	output_evidence_id = EXCLUDED.output_evidence_id,
	error_text = EXCLUDED.error_text,
	dispatch_state = EXCLUDED.dispatch_state,
	completed_at = EXCLUDED.completed_at`

	_, err := s.db.ExecContext(ctx, query,
		step.RunID,
		nullableString(step.TaskID),
		step.StepID,
		step.Kind,
		step.IdempotencyKey,
		step.Status,
		step.Attempt,
		step.ClaimGeneration,
		nullableString(step.InputDigest),
		nullableString(step.OutputDigest),
		nullableString(step.OutputEvidenceID),
		nullableString(step.ErrorText),
		nullableString(step.DispatchState),
		startedAt.UTC(),
		nullableTime(step.CompletedAt),
	)
	if err != nil {
		return fmt.Errorf("upsert step %s/%s: %w", step.RunID, step.StepID, err)
	}
	return nil
}

// GetStep loads a single execution_steps row by (run_id, step_id).
func (s *Store) GetStep(ctx context.Context, runID, stepID string) (ExecutionStep, error) {
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(stepID) == "" {
		return ExecutionStep{}, errors.New("get step: run_id and step_id are required")
	}

	const query = `
SELECT run_id, task_id, step_id, kind, idempotency_key,
       status, attempt, claim_generation, input_digest, output_digest,
       output_evidence_id, error_text, dispatch_state, started_at, completed_at
FROM execution_steps
WHERE run_id = $1 AND step_id = $2`

	var (
		step                                                     ExecutionStep
		taskID, inputDigest, outputDigest, outputEvidenceID      sql.NullString
		errorText, dispatchState                                 sql.NullString
		completedAt                                              sql.NullTime
	)
	err := s.db.QueryRowContext(ctx, query, runID, stepID).Scan(
		&step.RunID,
		&taskID,
		&step.StepID,
		&step.Kind,
		&step.IdempotencyKey,
		&step.Status,
		&step.Attempt,
		&step.ClaimGeneration,
		&inputDigest,
		&outputDigest,
		&outputEvidenceID,
		&errorText,
		&dispatchState,
		&step.StartedAt,
		&completedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ExecutionStep{}, fmt.Errorf("%w: step %s/%s", ErrNotFound, runID, stepID)
	}
	if err != nil {
		return ExecutionStep{}, fmt.Errorf("get step %s/%s: %w", runID, stepID, err)
	}
	step.TaskID = taskID.String
	step.InputDigest = inputDigest.String
	step.OutputDigest = outputDigest.String
	step.OutputEvidenceID = outputEvidenceID.String
	step.ErrorText = errorText.String
	step.DispatchState = dispatchState.String
	if completedAt.Valid {
		ts := completedAt.Time.UTC()
		step.CompletedAt = &ts
	}
	return step, nil
}

// ListSteps lists all execution_steps rows for runID ordered by started_at.
func (s *Store) ListSteps(ctx context.Context, runID string) ([]ExecutionStep, error) {
	if strings.TrimSpace(runID) == "" {
		return nil, errors.New("list steps: run_id is required")
	}

	const query = `
SELECT run_id, task_id, step_id, kind, idempotency_key,
       status, attempt, claim_generation, input_digest, output_digest,
       output_evidence_id, error_text, dispatch_state, started_at, completed_at
FROM execution_steps
WHERE run_id = $1
ORDER BY started_at ASC, step_id ASC`

	rows, err := s.db.QueryContext(ctx, query, runID)
	if err != nil {
		return nil, fmt.Errorf("list steps for run %s: %w", runID, err)
	}
	defer rows.Close()

	var steps []ExecutionStep
	for rows.Next() {
		var (
			step                                                ExecutionStep
			taskID, inputDigest, outputDigest, outputEvidenceID sql.NullString
			errorText, dispatchState                            sql.NullString
			completedAt                                         sql.NullTime
		)
		if err := rows.Scan(
			&step.RunID,
			&taskID,
			&step.StepID,
			&step.Kind,
			&step.IdempotencyKey,
			&step.Status,
			&step.Attempt,
			&step.ClaimGeneration,
			&inputDigest,
			&outputDigest,
			&outputEvidenceID,
			&errorText,
			&dispatchState,
			&step.StartedAt,
			&completedAt,
		); err != nil {
			return nil, fmt.Errorf("scan execution step: %w", err)
		}
		step.TaskID = taskID.String
		step.InputDigest = inputDigest.String
		step.OutputDigest = outputDigest.String
		step.OutputEvidenceID = outputEvidenceID.String
		step.ErrorText = errorText.String
		step.DispatchState = dispatchState.String
		if completedAt.Valid {
			ts := completedAt.Time.UTC()
			step.CompletedAt = &ts
		}
		steps = append(steps, step)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate execution steps: %w", err)
	}
	return steps, nil
}

// PinEvidence idempotently pins an evidence object for a run-lifetime reason.
func (s *Store) PinEvidence(ctx context.Context, pin EvidencePin) error {
	if strings.TrimSpace(pin.EvidenceID) == "" || strings.TrimSpace(pin.Reason) == "" {
		return errors.New("pin evidence: evidence_id and reason are required")
	}
	createdAt := pin.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}

	const query = `
INSERT INTO evidence_pins (evidence_id, reason, created_at)
VALUES ($1, $2, $3)
ON CONFLICT (evidence_id, reason) DO NOTHING`

	if _, err := s.db.ExecContext(ctx, query, pin.EvidenceID, pin.Reason, createdAt.UTC()); err != nil {
		return fmt.Errorf("pin evidence %s: %w", pin.EvidenceID, err)
	}
	return nil
}

// ListEvidencePins returns all pins for evidenceID.
func (s *Store) ListEvidencePins(ctx context.Context, evidenceID string) ([]EvidencePin, error) {
	if strings.TrimSpace(evidenceID) == "" {
		return nil, errors.New("list evidence pins: evidence_id is required")
	}

	const query = `
SELECT evidence_id, reason, created_at
FROM evidence_pins
WHERE evidence_id = $1
ORDER BY created_at ASC, reason ASC`

	rows, err := s.db.QueryContext(ctx, query, evidenceID)
	if err != nil {
		return nil, fmt.Errorf("list evidence pins %s: %w", evidenceID, err)
	}
	defer rows.Close()

	var pins []EvidencePin
	for rows.Next() {
		var pin EvidencePin
		if err := rows.Scan(&pin.EvidenceID, &pin.Reason, &pin.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan evidence pin: %w", err)
		}
		pins = append(pins, pin)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate evidence pins: %w", err)
	}
	return pins, nil
}

// UnpinEvidence deletes an evidence pin. Only DBRoleControlPlane may remove pins;
// ephemeral runners have no DELETE privilege on evidence_pins.
func (s *Store) UnpinEvidence(ctx context.Context, evidenceID, reason string) error {
	if s.role != DBRoleControlPlane {
		return fmt.Errorf("%w: UnpinEvidence requires %q, store has %q", ErrRoleNotPermitted, DBRoleControlPlane, s.role)
	}
	if strings.TrimSpace(evidenceID) == "" || strings.TrimSpace(reason) == "" {
		return errors.New("unpin evidence: evidence_id and reason are required")
	}

	const query = `DELETE FROM evidence_pins WHERE evidence_id = $1 AND reason = $2`
	if _, err := s.db.ExecContext(ctx, query, evidenceID, reason); err != nil {
		return fmt.Errorf("unpin evidence %s (%s): %w", evidenceID, reason, err)
	}
	return nil
}

func nullableString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func nullableTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC()
}
