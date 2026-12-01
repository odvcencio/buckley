package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// stubPGState is an in-process PostgreSQL wire stub backing a lightweight
// database/sql/driver so Store CRUD, transactions, and role enforcement can
// be tested with zero external dependencies.
type stubPGState struct {
	mu          sync.Mutex
	currentUser string
	queries     []string
	txCommits   int
	txRollbacks int
	runs        map[string]AgentRun
	events      []RunEvent
	steps       map[string]ExecutionStep // key: runID + "\x00" + stepID
	pins        map[string]EvidencePin   // key: evidenceID + "\x00" + reason
}

func newStubPGState(currentUser string) *stubPGState {
	return &stubPGState{
		currentUser: currentUser,
		runs:        make(map[string]AgentRun),
		steps:       make(map[string]ExecutionStep),
		pins:        make(map[string]EvidencePin),
	}
}

type stubPGDriver struct {
	mu     sync.Mutex
	states map[string]*stubPGState
}

var (
	stubDriverOnce sync.Once
	globalStubDrv  *stubPGDriver
)

func openStubPG(t *testing.T, currentUser string) (*sql.DB, *stubPGState) {
	t.Helper()
	stubDriverOnce.Do(func() {
		globalStubDrv = &stubPGDriver{
			states: make(map[string]*stubPGState),
		}
		sql.Register("buckley_pg_stub", globalStubDrv)
	})

	state := newStubPGState(currentUser)
	dsn := fmt.Sprintf("stub-%s-%d", t.Name(), time.Now().UnixNano())
	globalStubDrv.mu.Lock()
	globalStubDrv.states[dsn] = state
	globalStubDrv.mu.Unlock()

	db, err := sql.Open("buckley_pg_stub", dsn)
	if err != nil {
		t.Fatalf("open stub pg db: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		globalStubDrv.mu.Lock()
		delete(globalStubDrv.states, dsn)
		globalStubDrv.mu.Unlock()
	})
	return db, state
}

func (d *stubPGDriver) Open(name string) (driver.Conn, error) {
	d.mu.Lock()
	state, ok := d.states[name]
	d.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("stub pg state not found for %q", name)
	}
	return &stubPGConn{state: state}, nil
}

type stubPGConn struct {
	state *stubPGState
}

func (c *stubPGConn) Prepare(query string) (driver.Stmt, error) {
	return nil, errors.New("prepare not used by stub")
}

func (c *stubPGConn) Close() error { return nil }

func (c *stubPGConn) Begin() (driver.Tx, error) {
	return &stubPGTx{state: c.state}, nil
}

func (c *stubPGConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return &stubPGTx{state: c.state}, nil
}

type stubPGTx struct {
	state *stubPGState
	done  bool
}

func (tx *stubPGTx) Commit() error {
	if tx.done {
		return nil
	}
	tx.done = true
	tx.state.mu.Lock()
	tx.state.txCommits++
	tx.state.mu.Unlock()
	return nil
}

func (tx *stubPGTx) Rollback() error {
	if tx.done {
		return nil
	}
	tx.done = true
	tx.state.mu.Lock()
	tx.state.txRollbacks++
	tx.state.mu.Unlock()
	return nil
}

func (c *stubPGConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	normalized := strings.TrimSpace(query)
	c.state.queries = append(c.state.queries, normalized)

	switch {
	case strings.HasPrefix(normalized, "CREATE TABLE"),
		strings.HasPrefix(normalized, "CREATE INDEX"),
		strings.HasPrefix(normalized, "CREATE UNIQUE INDEX"),
		strings.HasPrefix(normalized, "DO $$"):
		return driver.RowsAffected(0), nil

	case strings.HasPrefix(normalized, "INSERT INTO agent_runs"):
		run := AgentRun{
			RunID:       asString(args[0].Value),
			SessionID:   asString(args[1].Value),
			ParentRunID: asString(args[2].Value),
			TaskID:      asString(args[3].Value),
			AgentID:     asString(args[4].Value),
			ModelID:     asString(args[5].Value),
			ProviderID:  asString(args[6].Value),
			Backend:     asString(args[7].Value),
			Status:      asString(args[8].Value),
			StartedAt:   asTime(args[9].Value),
			EndedAt:     asTimePtr(args[10].Value),
			BudgetJSON:  asString(args[11].Value),
			OutcomeJSON: asString(args[12].Value),
		}
		c.state.runs[run.RunID] = run
		return driver.RowsAffected(1), nil

	case strings.HasPrefix(normalized, "UPDATE agent_runs"):
		runID := asString(args[0].Value)
		run, ok := c.state.runs[runID]
		if !ok {
			return driver.RowsAffected(0), nil
		}
		run.Status = asString(args[1].Value)
		run.EndedAt = asTimePtr(args[2].Value)
		run.OutcomeJSON = asString(args[3].Value)
		c.state.runs[runID] = run
		return driver.RowsAffected(1), nil

	case strings.HasPrefix(normalized, "INSERT INTO run_events"):
		ev := RunEvent{
			EventID:          asString(args[0].Value),
			RunID:            asString(args[1].Value),
			Sequence:         asInt64(args[2].Value),
			EventType:        asString(args[3].Value),
			Timestamp:        asTime(args[4].Value),
			TaskID:           asString(args[5].Value),
			AgentID:          asString(args[6].Value),
			ModelID:          asString(args[7].Value),
			ProviderID:       asString(args[8].Value),
			Backend:          asString(args[9].Value),
			SnapshotID:       asString(args[10].Value),
			PayloadJSON:      asString(args[11].Value),
			EvidenceIDsJSON:  asString(args[12].Value),
			ReceiptIDsJSON:   asString(args[13].Value),
			RedactionVersion: asString(args[14].Value),
		}
		c.state.events = append(c.state.events, ev)
		return driver.RowsAffected(1), nil

	case strings.HasPrefix(normalized, "INSERT INTO execution_steps"):
		step := ExecutionStep{
			RunID:            asString(args[0].Value),
			TaskID:           asString(args[1].Value),
			StepID:           asString(args[2].Value),
			Kind:             asString(args[3].Value),
			IdempotencyKey:   asString(args[4].Value),
			Status:           asString(args[5].Value),
			Attempt:          int(asInt64(args[6].Value)),
			ClaimGeneration:  int(asInt64(args[7].Value)),
			InputDigest:      asString(args[8].Value),
			OutputDigest:     asString(args[9].Value),
			OutputEvidenceID: asString(args[10].Value),
			ErrorText:        asString(args[11].Value),
			DispatchState:    asString(args[12].Value),
			StartedAt:        asTime(args[13].Value),
			CompletedAt:      asTimePtr(args[14].Value),
		}
		key := step.RunID + "\x00" + step.StepID
		if prev, exists := c.state.steps[key]; exists {
			prev.Status = step.Status
			prev.Attempt = step.Attempt
			prev.ClaimGeneration = step.ClaimGeneration
			prev.OutputDigest = step.OutputDigest
			prev.OutputEvidenceID = step.OutputEvidenceID
			prev.ErrorText = step.ErrorText
			prev.DispatchState = step.DispatchState
			prev.CompletedAt = step.CompletedAt
			c.state.steps[key] = prev
		} else {
			c.state.steps[key] = step
		}
		return driver.RowsAffected(1), nil

	case strings.HasPrefix(normalized, "INSERT INTO evidence_pins"):
		pin := EvidencePin{
			EvidenceID: asString(args[0].Value),
			Reason:     asString(args[1].Value),
			CreatedAt:  asTime(args[2].Value),
		}
		key := pin.EvidenceID + "\x00" + pin.Reason
		if _, exists := c.state.pins[key]; !exists {
			c.state.pins[key] = pin
		}
		return driver.RowsAffected(1), nil

	case strings.HasPrefix(normalized, "DELETE FROM evidence_pins"):
		key := asString(args[0].Value) + "\x00" + asString(args[1].Value)
		if _, exists := c.state.pins[key]; exists {
			delete(c.state.pins, key)
			return driver.RowsAffected(1), nil
		}
		return driver.RowsAffected(0), nil
	}

	return nil, fmt.Errorf("unexpected exec query in stub: %s", normalized)
}

func (c *stubPGConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	normalized := strings.TrimSpace(query)
	c.state.queries = append(c.state.queries, normalized)

	switch {
	case normalized == "SELECT current_user":
		return &stubRows{
			cols: []string{"current_user"},
			data: [][]driver.Value{{c.state.currentUser}},
		}, nil

	case strings.Contains(normalized, "FROM agent_runs"):
		runID := asString(args[0].Value)
		run, ok := c.state.runs[runID]
		if !ok {
			return &stubRows{cols: []string{"run_id"}}, nil
		}
		return &stubRows{
			cols: []string{
				"run_id", "session_id", "parent_run_id", "task_id", "agent_id",
				"model_id", "provider_id", "backend", "status", "started_at",
				"ended_at", "budget_json", "outcome_json",
			},
			data: [][]driver.Value{{
				run.RunID, run.SessionID, nilIfEmpty(run.ParentRunID), nilIfEmpty(run.TaskID), nilIfEmpty(run.AgentID),
				nilIfEmpty(run.ModelID), nilIfEmpty(run.ProviderID), nilIfEmpty(run.Backend), run.Status, run.StartedAt,
				nilTimePtr(run.EndedAt), nilIfEmpty(run.BudgetJSON), nilIfEmpty(run.OutcomeJSON),
			}},
		}, nil

	case strings.Contains(normalized, "FROM run_events"):
		runID := asString(args[0].Value)
		afterSeq := asInt64(args[1].Value)
		var matched []RunEvent
		for _, ev := range c.state.events {
			if ev.RunID == runID && ev.Sequence > afterSeq {
				matched = append(matched, ev)
			}
		}
		sort.Slice(matched, func(i, j int) bool { return matched[i].Sequence < matched[j].Sequence })
		rows := make([][]driver.Value, 0, len(matched))
		for _, ev := range matched {
			rows = append(rows, []driver.Value{
				ev.EventID, ev.RunID, ev.Sequence, ev.EventType, ev.Timestamp,
				nilIfEmpty(ev.TaskID), nilIfEmpty(ev.AgentID), nilIfEmpty(ev.ModelID), nilIfEmpty(ev.ProviderID), nilIfEmpty(ev.Backend),
				nilIfEmpty(ev.SnapshotID), nilIfEmpty(ev.PayloadJSON), nilIfEmpty(ev.EvidenceIDsJSON), nilIfEmpty(ev.ReceiptIDsJSON), ev.RedactionVersion,
			})
		}
		return &stubRows{
			cols: []string{
				"event_id", "run_id", "sequence", "event_type", "timestamp",
				"task_id", "agent_id", "model_id", "provider_id", "backend",
				"snapshot_id", "payload_json", "evidence_ids_json", "receipt_ids_json", "redaction_version",
			},
			data: rows,
		}, nil

	case strings.Contains(normalized, "FROM execution_steps") && strings.Contains(normalized, "step_id = $2"):
		key := asString(args[0].Value) + "\x00" + asString(args[1].Value)
		step, ok := c.state.steps[key]
		if !ok {
			return &stubRows{cols: []string{"run_id"}}, nil
		}
		return &stubRows{
			cols: []string{
				"run_id", "task_id", "step_id", "kind", "idempotency_key",
				"status", "attempt", "claim_generation", "input_digest", "output_digest",
				"output_evidence_id", "error_text", "dispatch_state", "started_at", "completed_at",
			},
			data: [][]driver.Value{{
				step.RunID, nilIfEmpty(step.TaskID), step.StepID, step.Kind, step.IdempotencyKey,
				step.Status, int64(step.Attempt), int64(step.ClaimGeneration), nilIfEmpty(step.InputDigest), nilIfEmpty(step.OutputDigest),
				nilIfEmpty(step.OutputEvidenceID), nilIfEmpty(step.ErrorText), nilIfEmpty(step.DispatchState), step.StartedAt, nilTimePtr(step.CompletedAt),
			}},
		}, nil

	case strings.Contains(normalized, "FROM execution_steps"):
		runID := asString(args[0].Value)
		var matched []ExecutionStep
		for _, step := range c.state.steps {
			if step.RunID == runID {
				matched = append(matched, step)
			}
		}
		sort.Slice(matched, func(i, j int) bool {
			if matched[i].StartedAt.Equal(matched[j].StartedAt) {
				return matched[i].StepID < matched[j].StepID
			}
			return matched[i].StartedAt.Before(matched[j].StartedAt)
		})
		rows := make([][]driver.Value, 0, len(matched))
		for _, step := range matched {
			rows = append(rows, []driver.Value{
				step.RunID, nilIfEmpty(step.TaskID), step.StepID, step.Kind, step.IdempotencyKey,
				step.Status, int64(step.Attempt), int64(step.ClaimGeneration), nilIfEmpty(step.InputDigest), nilIfEmpty(step.OutputDigest),
				nilIfEmpty(step.OutputEvidenceID), nilIfEmpty(step.ErrorText), nilIfEmpty(step.DispatchState), step.StartedAt, nilTimePtr(step.CompletedAt),
			})
		}
		return &stubRows{
			cols: []string{
				"run_id", "task_id", "step_id", "kind", "idempotency_key",
				"status", "attempt", "claim_generation", "input_digest", "output_digest",
				"output_evidence_id", "error_text", "dispatch_state", "started_at", "completed_at",
			},
			data: rows,
		}, nil

	case strings.Contains(normalized, "FROM evidence_pins"):
		evidenceID := asString(args[0].Value)
		var matched []EvidencePin
		for _, pin := range c.state.pins {
			if pin.EvidenceID == evidenceID {
				matched = append(matched, pin)
			}
		}
		sort.Slice(matched, func(i, j int) bool { return matched[i].Reason < matched[j].Reason })
		rows := make([][]driver.Value, 0, len(matched))
		for _, pin := range matched {
			rows = append(rows, []driver.Value{pin.EvidenceID, pin.Reason, pin.CreatedAt})
		}
		return &stubRows{
			cols: []string{"evidence_id", "reason", "created_at"},
			data: rows,
		}, nil
	}

	return nil, fmt.Errorf("unexpected query in stub: %s", normalized)
}

type stubRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func asInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	default:
		return 0
	}
}

func asTime(v any) time.Time {
	t, _ := v.(time.Time)
	return t
}

func asTimePtr(v any) *time.Time {
	if v == nil {
		return nil
	}
	t, ok := v.(time.Time)
	if !ok {
		return nil
	}
	return &t
}

func nilIfEmpty(s string) driver.Value {
	if s == "" {
		return nil
	}
	return s
}

func nilTimePtr(t *time.Time) driver.Value {
	if t == nil {
		return nil
	}
	return *t
}

func TestEmbeddedDDL_RolesAndMigrations(t *testing.T) {
	roles := RolesDDL()
	if strings.TrimSpace(roles) == "" {
		t.Fatal("RolesDDL returned empty string")
	}
	for _, want := range []string{
		"CREATE ROLE buckley_control",
		"CREATE ROLE buckley_runner",
		"NOSUPERUSER",
		"GRANT USAGE ON SCHEMA public TO buckley_runner",
		"GRANT SELECT, INSERT, UPDATE ON TABLE agent_runs TO buckley_runner",
		"GRANT SELECT, INSERT ON TABLE run_events TO buckley_runner",
		"GRANT SELECT, INSERT, UPDATE ON TABLE execution_steps TO buckley_runner",
		"GRANT SELECT, INSERT, UPDATE ON TABLE task_checkpoints TO buckley_runner",
		"GRANT SELECT, INSERT ON TABLE evidence_objects TO buckley_runner",
		"GRANT SELECT, INSERT ON TABLE evidence_pins TO buckley_runner",
		"GRANT SELECT, INSERT, UPDATE ON TABLE review_records TO buckley_runner",
		"GRANT SELECT, INSERT, UPDATE ON TABLE review_findings TO buckley_runner",
		"GRANT SELECT, INSERT, UPDATE ON TABLE embedding_vectors TO buckley_runner",
		"api_tokens",
		"session_tokens",
	} {
		if !strings.Contains(roles, want) {
			t.Errorf("roles.sql missing expected clause %q", want)
		}
	}

	// Ensure buckley_runner is never granted destructive privileges.
	for _, line := range strings.Split(roles, "\n") {
		upper := strings.ToUpper(line)
		if strings.Contains(upper, "GRANT ") && strings.Contains(upper, "TO BUCKLEY_RUNNER") {
			for _, forbidden := range []string{"DELETE", "TRUNCATE", "DROP", "ALTER", "ALL PRIVILEGES", "ALL ON", "CREATE ON"} {
				if strings.Contains(upper, forbidden) {
					t.Errorf("roles.sql grants forbidden privilege %q to buckley_runner: %s", forbidden, line)
				}
			}
		}
	}

	migrations := MigrationsDDL()
	for _, table := range []string{
		"agent_runs",
		"run_events",
		"execution_steps",
		"task_checkpoints",
		"evidence_objects",
		"evidence_pins",
		"review_records",
		"review_findings",
		"embedding_vectors",
	} {
		if !strings.Contains(migrations, "CREATE TABLE IF NOT EXISTS "+table) {
			t.Errorf("migrations.sql missing table %s", table)
		}
	}

	stmts := MigrationStatements()
	if len(stmts) < 10 {
		t.Fatalf("expected >= 10 split migration statements, got %d", len(stmts))
	}
	foundDollarBlock := false
	for _, s := range stmts {
		if strings.HasPrefix(s, "DO $$") && strings.HasSuffix(s, "$$") {
			foundDollarBlock = true
		}
	}
	if !foundDollarBlock {
		t.Fatal("expected SplitSQLStatements to preserve DO $$ ... $$ block intact")
	}
}

func TestNewStore_Validation(t *testing.T) {
	db, _ := openStubPG(t, "buckley_runner")
	if _, err := NewStore(nil, DBRoleRunner); err == nil {
		t.Fatal("expected error for nil db")
	}
	if _, err := NewStore(db, DBRole("postgres")); err == nil {
		t.Fatal("expected error for superuser role")
	}
	store, err := NewStore(db, DBRoleRunner)
	if err != nil {
		t.Fatalf("expected valid runner store, got %v", err)
	}
	if store.Role() != DBRoleRunner {
		t.Fatalf("expected role %q, got %q", DBRoleRunner, store.Role())
	}
}

func TestStore_EnsureRoleAndMigrations(t *testing.T) {
	t.Run("runner role matches", func(t *testing.T) {
		db, _ := openStubPG(t, "buckley_runner")
		store, err := NewStore(db, DBRoleRunner)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.EnsureRole(context.Background()); err != nil {
			t.Fatalf("expected EnsureRole to pass, got %v", err)
		}
	})

	t.Run("runner connected as postgres rejected", func(t *testing.T) {
		db, _ := openStubPG(t, "postgres")
		store, err := NewStore(db, DBRoleRunner)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.EnsureRole(context.Background()); !errors.Is(err, ErrRoleMismatch) {
			t.Fatalf("expected ErrRoleMismatch, got %v", err)
		}
	})

	t.Run("runner connected as buckley_control rejected", func(t *testing.T) {
		db, _ := openStubPG(t, "buckley_control")
		store, err := NewStore(db, DBRoleRunner)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.EnsureRole(context.Background()); !errors.Is(err, ErrRoleMismatch) {
			t.Fatalf("expected ErrRoleMismatch, got %v", err)
		}
	})

	t.Run("runner cannot apply migrations", func(t *testing.T) {
		db, state := openStubPG(t, "buckley_runner")
		store, err := NewStore(db, DBRoleRunner)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyMigrations(context.Background()); !errors.Is(err, ErrRoleNotPermitted) {
			t.Fatalf("expected ErrRoleNotPermitted, got %v", err)
		}
		if len(state.queries) != 0 {
			t.Fatalf("expected zero DB queries when runner migration rejected, got %d", len(state.queries))
		}
	})

	t.Run("control plane applies migrations in tx", func(t *testing.T) {
		db, state := openStubPG(t, "buckley_control")
		store, err := NewStore(db, DBRoleControlPlane)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyMigrations(context.Background()); err != nil {
			t.Fatalf("ApplyMigrations failed: %v", err)
		}
		if state.txCommits != 1 {
			t.Fatalf("expected 1 committed migration tx, got %d", state.txCommits)
		}
		if len(state.queries) < len(MigrationStatements())+1 {
			t.Fatalf("expected role check + all migration statements executed, got %d", len(state.queries))
		}
	})
}

func TestStore_CRUDParameterizedQueries(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	runnerDB, runnerState := openStubPG(t, "buckley_runner")
	runnerStore, err := NewStore(runnerDB, DBRoleRunner)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Runs CRUD
	run := AgentRun{
		RunID:      "run-1",
		SessionID:  "sess-1",
		TaskID:     "task-1",
		AgentID:    "review-worker",
		ModelID:    "claude-sonnet",
		ProviderID: "openrouter",
		Backend:    "postgres",
		Status:     "running",
		StartedAt:  now,
		BudgetJSON: `{"max_usd":2.5}`,
	}
	if err := runnerStore.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}
	gotRun, err := runnerStore.GetRun(ctx, "run-1")
	if err != nil {
		t.Fatalf("GetRun failed: %v", err)
	}
	if gotRun.SessionID != "sess-1" || gotRun.Status != "running" {
		t.Fatalf("unexpected run: %+v", gotRun)
	}
	finished := now.Add(5 * time.Second)
	if err := runnerStore.UpdateRunStatus(ctx, "run-1", "completed", &finished, `{"verdict":"APPROVE"}`); err != nil {
		t.Fatalf("UpdateRunStatus failed: %v", err)
	}
	gotRun, err = runnerStore.GetRun(ctx, "run-1")
	if err != nil {
		t.Fatalf("GetRun after update failed: %v", err)
	}
	if gotRun.Status != "completed" || gotRun.EndedAt == nil || gotRun.OutcomeJSON != `{"verdict":"APPROVE"}` {
		t.Fatalf("unexpected updated run: %+v", gotRun)
	}

	// 2. Events CRUD
	for seq := int64(1); seq <= 2; seq++ {
		if err := runnerStore.AppendEvent(ctx, RunEvent{
			EventID:     fmt.Sprintf("ev-%d", seq),
			RunID:       "run-1",
			Sequence:    seq,
			EventType:   "turn.completed",
			Timestamp:   now.Add(time.Duration(seq) * time.Second),
			PayloadJSON: `{"ok":true}`,
		}); err != nil {
			t.Fatalf("AppendEvent %d failed: %v", seq, err)
		}
	}
	events, err := runnerStore.ListEvents(ctx, "run-1", 1)
	if err != nil {
		t.Fatalf("ListEvents failed: %v", err)
	}
	if len(events) != 1 || events[0].EventID != "ev-2" || events[0].RedactionVersion != "v1" {
		t.Fatalf("unexpected events after seq 1: %+v", events)
	}

	// 3. Execution steps CRUD + idempotent upsert
	step := ExecutionStep{
		RunID:          "run-1",
		TaskID:         "task-1",
		StepID:         "step-1",
		Kind:           "model",
		IdempotencyKey: "idem-1",
		Status:         "running",
		Attempt:        1,
		StartedAt:      now,
	}
	if err := runnerStore.UpsertStep(ctx, step); err != nil {
		t.Fatalf("UpsertStep insert failed: %v", err)
	}
	step.Status = "completed"
	step.OutputDigest = "sha256:abc"
	step.CompletedAt = &finished
	if err := runnerStore.UpsertStep(ctx, step); err != nil {
		t.Fatalf("UpsertStep update failed: %v", err)
	}
	gotStep, err := runnerStore.GetStep(ctx, "run-1", "step-1")
	if err != nil {
		t.Fatalf("GetStep failed: %v", err)
	}
	if gotStep.Status != "completed" || gotStep.OutputDigest != "sha256:abc" {
		t.Fatalf("unexpected step: %+v", gotStep)
	}
	steps, err := runnerStore.ListSteps(ctx, "run-1")
	if err != nil || len(steps) != 1 {
		t.Fatalf("ListSteps unexpected result: len=%d err=%v", len(steps), err)
	}

	// 4. Evidence pins CRUD + runner delete denial
	if err := runnerStore.PinEvidence(ctx, EvidencePin{
		EvidenceID: "evobj-1",
		Reason:     "run:run-1",
		CreatedAt:  now,
	}); err != nil {
		t.Fatalf("PinEvidence failed: %v", err)
	}
	pins, err := runnerStore.ListEvidencePins(ctx, "evobj-1")
	if err != nil || len(pins) != 1 || pins[0].Reason != "run:run-1" {
		t.Fatalf("ListEvidencePins unexpected: %+v err=%v", pins, err)
	}
	if err := runnerStore.UnpinEvidence(ctx, "evobj-1", "run:run-1"); !errors.Is(err, ErrRoleNotPermitted) {
		t.Fatalf("expected runner UnpinEvidence to fail with ErrRoleNotPermitted, got %v", err)
	}

	// Verify control-plane can unpin.
	controlDB, _ := openStubPG(t, "buckley_control")
	controlStore, err := NewStore(controlDB, DBRoleControlPlane)
	if err != nil {
		t.Fatal(err)
	}
	if err := controlStore.PinEvidence(ctx, EvidencePin{EvidenceID: "evobj-2", Reason: "run:run-1", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := controlStore.UnpinEvidence(ctx, "evobj-2", "run:run-1"); err != nil {
		t.Fatalf("control UnpinEvidence failed: %v", err)
	}
	remaining, err := controlStore.ListEvidencePins(ctx, "evobj-2")
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected 0 remaining pins, got %+v err=%v", remaining, err)
	}

	// Verify queries use Postgres $1/$2 positional placeholders (never SQLite ?).
	for _, q := range runnerState.queries {
		if strings.Contains(q, "?") {
			t.Errorf("query uses '?' instead of Postgres $N placeholder: %s", q)
		}
		if strings.Contains(q, "VALUES") || strings.Contains(q, "WHERE") {
			if !strings.Contains(q, "$1") {
				t.Errorf("parameterized query missing $1 placeholder: %s", q)
			}
		}
	}
}
