package embeddings

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type recordedSQL struct {
	query string
	args  []driver.NamedValue
}

type fakePGState struct {
	mu        sync.Mutex
	execs     []recordedSQL
	queries   []recordedSQL
	queryRows [][]driver.Value
	execErr   error
	queryErr  error
	closed    bool
}

func (s *fakePGState) recordExec(q string, args []driver.NamedValue) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := append([]driver.NamedValue(nil), args...)
	s.execs = append(s.execs, recordedSQL{query: q, args: copied})
	return s.execErr
}

func (s *fakePGState) recordQuery(q string, args []driver.NamedValue) ([][]driver.Value, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := append([]driver.NamedValue(nil), args...)
	s.queries = append(s.queries, recordedSQL{query: q, args: copied})
	if s.queryErr != nil {
		return nil, s.queryErr
	}
	out := make([][]driver.Value, len(s.queryRows))
	copy(out, s.queryRows)
	return out, nil
}

type fakePGDriver struct {
	state *fakePGState
}

func (d *fakePGDriver) Open(name string) (driver.Conn, error) {
	return &fakePGConn{state: d.state}, nil
}

type fakePGConn struct {
	state *fakePGState
}

func (c *fakePGConn) Prepare(query string) (driver.Stmt, error) {
	return nil, errors.New("prepare not used")
}

func (c *fakePGConn) Close() error {
	c.state.mu.Lock()
	c.state.closed = true
	c.state.mu.Unlock()
	return nil
}

func (c *fakePGConn) Begin() (driver.Tx, error) {
	return nil, errors.New("tx not used")
}

func (c *fakePGConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.state.recordExec(query, args); err != nil {
		return nil, err
	}
	return driver.RowsAffected(1), nil
}

func (c *fakePGConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.state.recordQuery(query, args)
	if err != nil {
		return nil, err
	}
	return &fakePGRows{
		cols: []string{"id", "content", "metadata", "similarity"},
		rows: rows,
	}, nil
}

type fakePGRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *fakePGRows) Columns() []string { return r.cols }
func (r *fakePGRows) Close() error      { return nil }
func (r *fakePGRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

var fakeDriverSeq atomic.Int64

func openFakePGDB(t *testing.T, state *fakePGState) *sql.DB {
	t.Helper()
	driverName := fmt.Sprintf("fakepg_%d", fakeDriverSeq.Add(1))
	sql.Register(driverName, &fakePGDriver{state: state})
	db, err := sql.Open(driverName, "dsn")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestNewPostgresVectorBackend_Validation(t *testing.T) {
	state := &fakePGState{}
	db := openFakePGDB(t, state)

	tests := []struct {
		name    string
		db      *sql.DB
		cfg     PostgresVectorConfig
		wantErr bool
	}{
		{
			name: "defaults applied",
			db:   db,
			cfg:  PostgresVectorConfig{},
		},
		{
			name:    "nil db rejected",
			db:      nil,
			cfg:     PostgresVectorConfig{},
			wantErr: true,
		},
		{
			name:    "unsafe table name rejected",
			db:      db,
			cfg:     PostgresVectorConfig{TableName: "embeddings; DROP TABLE users;--"},
			wantErr: true,
		},
		{
			name:    "negative dimensions rejected",
			db:      db,
			cfg:     PostgresVectorConfig{Dimensions: -10},
			wantErr: true,
		},
		{
			name:    "unsupported index type rejected",
			db:      db,
			cfg:     PostgresVectorConfig{IndexType: PostgresIndexType("ivfflat_invalid")},
			wantErr: true,
		},
		{
			name:    "unsafe index name rejected",
			db:      db,
			cfg:     PostgresVectorConfig{IndexName: "bad-name"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := NewPostgresVectorBackend(tt.db, tt.cfg)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if b.cfg.TableName != DefaultPostgresTableName {
				t.Errorf("TableName = %q, want %q", b.cfg.TableName, DefaultPostgresTableName)
			}
			if b.cfg.Dimensions != DefaultPostgresDimensions {
				t.Errorf("Dimensions = %d, want %d", b.cfg.Dimensions, DefaultPostgresDimensions)
			}
			if b.cfg.IndexType != DefaultPostgresIndexType {
				t.Errorf("IndexType = %q, want %q", b.cfg.IndexType, DefaultPostgresIndexType)
			}
		})
	}
}

func TestPostgresVectorBackend_DDL(t *testing.T) {
	tests := []struct {
		name         string
		cfg          PostgresVectorConfig
		wantTableSub []string
		wantIndexSub []string
	}{
		{
			name: "vchordrq default",
			cfg: PostgresVectorConfig{
				TableName:  "code_embeddings",
				Dimensions: 768,
				IndexType:  PostgresIndexVChordRQ,
			},
			wantTableSub: []string{"CREATE TABLE IF NOT EXISTS code_embeddings", "embedding vector(768) NOT NULL"},
			wantIndexSub: []string{"CREATE INDEX IF NOT EXISTS idx_code_embeddings_embedding_vchordrq ON code_embeddings USING vchordrq (embedding vector_cosine_ops)"},
		},
		{
			name: "vchordrq with lists",
			cfg: PostgresVectorConfig{
				TableName:  "code_embeddings",
				Dimensions: 1536,
				IndexType:  PostgresIndexVChordRQ,
				Lists:      256,
			},
			wantTableSub: []string{"vector(1536)"},
			wantIndexSub: []string{"USING vchordrq (embedding vector_cosine_ops)", "lists = [256]"},
		},
		{
			name: "hnsw with options",
			cfg: PostgresVectorConfig{
				TableName:          "review_vectors",
				Dimensions:         384,
				IndexType:          PostgresIndexHNSW,
				HNSWM:              24,
				HNSWEfConstruction: 128,
			},
			wantTableSub: []string{"CREATE TABLE IF NOT EXISTS review_vectors", "vector(384)"},
			wantIndexSub: []string{"USING hnsw (embedding vector_cosine_ops)", "WITH (m = 24, ef_construction = 128)"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := &fakePGState{}
			db := openFakePGDB(t, state)
			backend, err := NewPostgresVectorBackend(db, tt.cfg)
			if err != nil {
				t.Fatalf("NewPostgresVectorBackend: %v", err)
			}

			if err := backend.EnsureSchema(context.Background()); err != nil {
				t.Fatalf("EnsureSchema: %v", err)
			}
			if len(state.execs) != 2 {
				t.Fatalf("expected 2 DDL execs, got %d", len(state.execs))
			}

			for _, sub := range tt.wantTableSub {
				if !strings.Contains(state.execs[0].query, sub) {
					t.Errorf("TableDDL missing %q:\n%s", sub, state.execs[0].query)
				}
			}
			for _, sub := range tt.wantIndexSub {
				if !strings.Contains(state.execs[1].query, sub) {
					t.Errorf("IndexDDL missing %q:\n%s", sub, state.execs[1].query)
				}
			}
		})
	}
}

func TestPostgresVectorBackend_CRUDAndCosineQuery(t *testing.T) {
	state := &fakePGState{
		queryRows: [][]driver.Value{
			{"pkg/auth.go", "func Auth() {}", `{"file":"pkg/auth.go","lang":"go"}`, 0.94},
			{"pkg/db.go", "func Open() {}", `{"file":"pkg/db.go"}`, 0.81},
		},
	}
	db := openFakePGDB(t, state)

	backend, err := NewPostgresVectorBackend(db, PostgresVectorConfig{
		TableName:  "buckley_vectors",
		Dimensions: 3,
		IndexType:  PostgresIndexVChordRQ,
	})
	if err != nil {
		t.Fatalf("NewPostgresVectorBackend: %v", err)
	}

	ctx := context.Background()

	// Upsert checks.
	if err := backend.Upsert(ctx, VectorDocument{
		ID:        "pkg/auth.go",
		Content:   "func Auth() {}",
		Embedding: []float64{0.1, 0.2, 0.3},
		Metadata:  map[string]string{"file": "pkg/auth.go"},
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if len(state.execs) != 1 {
		t.Fatalf("expected 1 upsert exec, got %d", len(state.execs))
	}
	upsertSQL := state.execs[0]
	if !strings.Contains(upsertSQL.query, "INSERT INTO buckley_vectors") || !strings.Contains(upsertSQL.query, "ON CONFLICT (id) DO UPDATE") {
		t.Fatalf("unexpected upsert SQL:\n%s", upsertSQL.query)
	}
	if gotVec, _ := upsertSQL.args[2].Value.(string); gotVec != "[0.1,0.2,0.3]" {
		t.Fatalf("vector arg = %q, want [0.1,0.2,0.3]", gotVec)
	}

	// Dimension mismatch fails fast before hitting SQL.
	if err := backend.Upsert(ctx, VectorDocument{
		ID:        "bad",
		Embedding: []float64{0.1, 0.2},
	}); err == nil {
		t.Fatalf("expected dimension mismatch error on Upsert")
	}

	// Search checks: verifies exact cosine-distance ORDER BY embedding <=> $1 LIMIT $2.
	results, err := backend.Search(ctx, []float64{0.1, 0.2, 0.3}, 5)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(state.queries) != 1 {
		t.Fatalf("expected 1 search query, got %d", len(state.queries))
	}
	searchSQL := state.queries[0]
	if !strings.Contains(searchSQL.query, "ORDER BY embedding <=> $1 LIMIT $2") {
		t.Fatalf("search SQL missing cosine distance ORDER BY clause:\n%s", searchSQL.query)
	}
	if gotVec, _ := searchSQL.args[0].Value.(string); gotVec != "[0.1,0.2,0.3]" {
		t.Fatalf("search vector arg = %q, want [0.1,0.2,0.3]", gotVec)
	}
	if gotLimit, _ := searchSQL.args[1].Value.(int64); gotLimit != 5 {
		t.Fatalf("search limit arg = %v, want 5", searchSQL.args[1].Value)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if results[0].ID != "pkg/auth.go" || math.Abs(results[0].Similarity-0.94) > 1e-6 || results[0].Metadata["lang"] != "go" {
		t.Fatalf("unexpected first result: %+v", results[0])
	}

	// topK <= 0 returns empty without querying DB.
	empty, err := backend.Search(ctx, []float64{0.1, 0.2, 0.3}, 0)
	if err != nil || len(empty) != 0 {
		t.Fatalf("Search(topK=0) = (%+v, %v), want empty, nil", empty, err)
	}
	if len(state.queries) != 1 {
		t.Fatalf("topK=0 should not hit DB, got %d queries", len(state.queries))
	}

	// Delete check.
	if err := backend.Delete(ctx, "pkg/auth.go"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	deleteSQL := state.execs[len(state.execs)-1]
	if deleteSQL.query != "DELETE FROM buckley_vectors WHERE id = $1" {
		t.Fatalf("unexpected delete SQL: %q", deleteSQL.query)
	}
	if gotID, _ := deleteSQL.args[0].Value.(string); gotID != "pkg/auth.go" {
		t.Fatalf("delete ID arg = %q, want pkg/auth.go", gotID)
	}

	if err := backend.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !state.closed {
		t.Fatalf("expected underlying fake connection to be closed")
	}
}

func TestFormatPGVector_Cases(t *testing.T) {
	tests := []struct {
		name    string
		vec     []float64
		want    string
		wantErr bool
	}{
		{name: "valid", vec: []float64{1, -0.5, 0.25}, want: "[1,-0.5,0.25]"},
		{name: "empty", vec: nil, wantErr: true},
		{name: "nan", vec: []float64{1, math.NaN()}, wantErr: true},
		{name: "inf", vec: []float64{math.Inf(1)}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FormatPGVector(tt.vec)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("FormatPGVector = %q, want %q", got, tt.want)
			}
		})
	}
}
