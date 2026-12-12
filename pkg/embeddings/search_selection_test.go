package embeddings

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/storage"
	"modernc.org/sqlite"
)

type selectionEmbeddingProvider struct{ dimensions int }

func (p selectionEmbeddingProvider) Embed(ctx context.Context, _ string) ([]float64, error) {
	dimensions := p.dimensions
	if dimensions == 0 {
		dimensions = 2
	}
	vector := make([]float64, dimensions)
	vector[0] = 1
	return vector, ctx.Err()
}

func newSelectionSearcher(t testing.TB) (*Searcher, *sql.DB) {
	t.Helper()
	store, err := storage.New(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return NewSearcher(selectionEmbeddingProvider{}, store.DB()), store.DB()
}

func insertSelectionRow(t testing.TB, db *sql.DB, path, content, metadata string, vector []float64) {
	t.Helper()
	data, err := serializeEmbedding(vector)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO embeddings (file_path, content_hash, content, embedding, metadata) VALUES (?, 'fixture', ?, ?, ?)`, path, content, data, metadata); err != nil {
		t.Fatal(err)
	}
}

func TestSearcherSearch_RankingAndThreshold(t *testing.T) {
	for _, limit := range []int{-1, 0, 1, 2, 5} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			s, db := newSelectionSearcher(t)
			insertSelectionRow(t, db, "low.go", "low", `{}`, []float64{3, 4})
			insertSelectionRow(t, db, "second.go", "second", `{"file":"src/second.go","language":"go"}`, []float64{4, 3})
			insertSelectionRow(t, db, "best.go", "best", `{invalid`, []float64{1, 0})
			insertSelectionRow(t, db, "wrong-dimension.go", "wrong", `{}`, []float64{1})
			if _, err := db.Exec(`INSERT INTO embeddings (file_path, content_hash, content, embedding) VALUES ('corrupt.go','fixture','corrupt',X'00')`); err != nil {
				t.Fatal(err)
			}
			insertSelectionRow(t, db, "wide.go", "wide", `{}`, make([]float64, 32))
			insertSelectionRow(t, db, "late.go", "late", `{}`, []float64{1, 10})
			got, err := s.Search(context.Background(), "query", limit)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"best.go", "second.go"}
			if limit == 1 {
				want = want[:1]
			}
			var ids []string
			for _, result := range got {
				ids = append(ids, result.ID)
			}
			if !reflect.DeepEqual(ids, want) {
				t.Fatalf("IDs = %v, want %v", ids, want)
			}
			if got[0].Content != "best" || got[0].Metadata["file"] != "best.go" {
				t.Fatalf("best result payload = %+v", got[0])
			}
			if len(got) > 1 && (got[1].Content != "second" || got[1].Metadata["file"] != "src/second.go" || got[1].Metadata["language"] != "go") {
				t.Fatalf("second result payload = %+v", got[1])
			}
		})
	}
}

func TestSearcherSearch_BestBelowThreshold(t *testing.T) {
	s, db := newSelectionSearcher(t)
	insertSelectionRow(t, db, "opposite.go", "opposite", `{}`, []float64{-1, 0})
	insertSelectionRow(t, db, "nearest.go", "nearest", `{}`, []float64{3, 4})
	got, err := s.Search(context.Background(), "query", 5)
	if err != nil || len(got) != 1 || got[0].ID != "nearest.go" {
		t.Fatalf("Search = %+v, %v", got, err)
	}
}

func TestSearcherSearch_LimitBoundsRetainedResults(t *testing.T) {
	s, db := newSelectionSearcher(t)
	for i := range 257 {
		insertSelectionRow(t, db, fmt.Sprintf("file-%03d.go", i), strings.Repeat("x", 4096), `{}`, []float64{1, float64(i) / 1000})
	}
	got, err := s.Search(context.Background(), "query", 5)
	if err != nil || len(got) != 5 {
		t.Fatalf("Search returned %d results, %v", len(got), err)
	}
	if cap(got) > 5 {
		t.Fatalf("five results retain capacity for %d indexed documents", cap(got))
	}
	for i, result := range got {
		if result.ID != fmt.Sprintf("file-%03d.go", i) || len(result.Content) != 4096 {
			t.Fatalf("result %d = %+v", i, result)
		}
	}
}

func TestSearcherSearch_EmptyAndCancelled(t *testing.T) {
	s, _ := newSelectionSearcher(t)
	got, err := s.Search(context.Background(), "query", 5)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty Search = %v, %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Search(ctx, "query", 5); err == nil {
		t.Fatal("cancelled search succeeded")
	}
}

func TestSearcherSearch_OneConnection(t *testing.T) {
	s, db := newSelectionSearcher(t)
	db.SetMaxOpenConns(1)
	insertSelectionRow(t, db, "best.go", "payload", `{}`, []float64{1, 0})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if got, err := s.Search(ctx, "query", 5); err != nil || len(got) != 1 {
		t.Fatalf("single-connection Search = %v, %v", got, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE embeddings SET content='new payload'`); err != nil {
		t.Fatalf("search left its read transaction open: %v", err)
	}
}

func TestSearcherSearch_ConcurrentRefreshKeepsSnapshot(t *testing.T) {
	var writer *sql.DB
	swapped := false
	function := "buckley_search_snapshot_" + rand.Text()
	if err := sqlite.RegisterScalarFunction(function, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if !swapped {
			swapped = true
			vector, err := serializeEmbedding([]float64{0, 1})
			if err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, err := writer.ExecContext(ctx, `UPDATE search_snapshot_source SET content='new generation', embedding=?`, vector); err != nil {
				return nil, err
			}
		}
		return args[0], nil
	}); err != nil {
		t.Fatal(err)
	}
	s, db := newSelectionSearcher(t)
	writer = db
	t.Cleanup(func() { writer = nil })
	insertSelectionRow(t, db, "best.go", "old generation", `{}`, []float64{1, 0})
	if _, err := db.Exec(`ALTER TABLE embeddings RENAME TO search_snapshot_source`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE VIEW embeddings AS SELECT file_path, content, ` + function + `(embedding) AS embedding, metadata FROM search_snapshot_source`); err != nil {
		t.Fatal(err)
	}
	got, err := s.Search(context.Background(), "query", 5)
	if err != nil || len(got) != 1 {
		t.Fatalf("Search = %v, %v", got, err)
	}
	if !swapped || got[0].Content != "old generation" || got[0].Similarity < .99 {
		t.Fatalf("result mixed ranking and payload generations: %+v (refresh=%v)", got[0], swapped)
	}
	var content string
	if err := db.QueryRow(`SELECT content FROM search_snapshot_source`).Scan(&content); err != nil || content != "new generation" {
		t.Fatalf("refresh did not commit: %q, %v", content, err)
	}
}

func TestVectorIndexSearchFiltered_BoundedMatchesUnlimited(t *testing.T) {
	idx := NewVectorIndex()
	// Zero vectors (sim 0) and exact ties inserted out of ID order; bounded
	// results must be an exact prefix of the unlimited ranking (ties by ID).
	idx.Upsert("z-zero.go", "zero z", []float64{0, 0}, map[string]string{"file": "z-zero.go", "language": "go"})
	idx.Upsert("b-tie.go", "tie b", []float64{4, 3}, map[string]string{"file": "b-tie.go", "language": "go"})
	idx.Upsert("a-tie.go", "tie a", []float64{4, 3}, map[string]string{"file": "a-tie.go", "language": "go"})
	idx.Upsert("best.go", "best", []float64{1, 0}, map[string]string{"file": "best.go", "language": "go"})
	idx.Upsert("a-zero.go", "zero a", []float64{0, 0}, map[string]string{"file": "a-zero.go", "language": "go"})
	idx.Upsert("best.py", "best py", []float64{1, 0}, map[string]string{"file": "best.py", "language": "python"})
	idx.Upsert("wrong-dim.go", "wrong", []float64{1}, map[string]string{"file": "wrong-dim.go", "language": "go"})
	idx.Upsert("low.go", "low", []float64{3, 4}, map[string]string{"file": "low.go", "language": "go"})

	query := []float64{1, 0}
	goOnly := func(e VectorEntry) bool { return e.Metadata["language"] == "go" }
	for _, predicate := range []struct {
		name string
		pred func(VectorEntry) bool
	}{
		{"unfiltered", nil},
		{"go-only", goOnly},
		{"none", func(VectorEntry) bool { return false }},
	} {
		t.Run(predicate.name, func(t *testing.T) {
			for _, unlimitedLimit := range []int{0, -1, -99} {
				unlimited := idx.SearchFiltered(query, unlimitedLimit, predicate.pred)
				for _, limit := range []int{1, 2, 3, 5, 100} {
					bounded := idx.SearchFiltered(query, limit, predicate.pred)
					want := unlimited
					if len(want) > limit {
						want = want[:limit]
					}
					if !reflect.DeepEqual(bounded, want) {
						t.Fatalf("unlimitedLimit=%d limit=%d:\nbounded = %+v\nwant prefix = %+v\nunlimited = %+v", unlimitedLimit, limit, bounded, want, unlimited)
					}
					for _, r := range bounded {
						if r.Metadata["file"] != r.ID || r.Content == "" {
							t.Fatalf("metadata/content lost at limit=%d: %+v", limit, r)
						}
						if r.ID == "wrong-dim.go" {
							t.Fatalf("wrong-dimension entry returned: %+v", r)
						}
					}
				}
			}
		})
	}

	// Explicit expectations: tie-break by ID, zero vectors last (sim 0,
	// among themselves by ID), filtered-out IDs absent.
	got := idx.SearchFiltered(query, 0, goOnly)
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	wantIDs := []string{"best.go", "a-tie.go", "b-tie.go", "low.go", "a-zero.go", "z-zero.go"}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("go-only IDs = %v, want %v (got %+v)", ids, wantIDs, got)
	}
	if got[0].Similarity != 1 || got[1].Similarity != got[2].Similarity || math.Abs(got[1].Similarity-0.8) > 1e-6 {
		t.Fatalf("tie similarities = %+v", got[:3])
	}
	if got[4].Similarity != 0 || got[5].Similarity != 0 || got[4].VectorScore != 0 {
		t.Fatalf("zero-vector similarities = %+v", got[4:])
	}
	if got[1].Metadata["language"] != "go" || got[1].Content != "tie a" {
		t.Fatalf("tie payload = %+v", got[1])
	}
	// Zero query: everything scores 0, order is purely by ID.
	zeroQ := idx.SearchFiltered([]float64{0, 0}, 3, nil)
	if len(zeroQ) != 3 || zeroQ[0].ID != "a-tie.go" || zeroQ[0].Similarity != 0 {
		t.Fatalf("zero query = %+v", zeroQ)
	}
}

func BenchmarkSearcherSearchLimited(b *testing.B) {
	for _, count := range []int{1000, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			s, db := newSelectionSearcher(b)
			s.provider = selectionEmbeddingProvider{dimensions: 1536}
			tx, err := db.Begin()
			if err != nil {
				b.Fatal(err)
			}
			stmt, err := tx.Prepare(`INSERT INTO embeddings (file_path, content_hash, content, embedding, metadata) VALUES (?, 'fixture', ?, ?, ?)`)
			if err != nil {
				b.Fatal(err)
			}
			for i := range count {
				values := make([]float64, 1536)
				values[0] = 1
				for j := 1; j < len(values); j++ {
					// Keep adjacent scores distinct at float32 precision.
					values[j] = math.Sqrt(1-float64(i)/float64(count)) / math.Sqrt(float64(len(values)-1))
				}
				vector, err := serializeEmbedding(values)
				if err != nil {
					b.Fatal(err)
				}
				path := fmt.Sprintf("file-%05d.go", i)
				if _, err := stmt.Exec(path, strings.Repeat("x", 4096), vector, fmt.Sprintf(`{"file":%q,"language":"go"}`, path)); err != nil {
					b.Fatal(err)
				}
			}
			_ = stmt.Close()
			if err := tx.Commit(); err != nil {
				b.Fatal(err)
			}
			check := func(b *testing.B) {
				b.Helper()
				got, err := s.Search(context.Background(), "query", 5)
				if err != nil || len(got) != 5 || got[0].ID != fmt.Sprintf("file-%05d.go", count-1) {
					b.Fatalf("Search returned %d results: %v", len(got), err)
				}
				for k := 1; k < len(got); k++ {
					if !(got[k-1].Similarity > got[k].Similarity) {
						b.Fatalf("top-%d similarities not strictly separated (float32 collision?): %+v", len(got), got)
					}
				}
			}
			b.Run("cold", func(b *testing.B) {
				b.ReportAllocs()
				for range b.N {
					s.invalidateIndexes()
					check(b)
				}
			})
			check(b)
			// Warm: steady-state repeated searches.
			b.Run("warm", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					check(b)
				}
			})
		})
	}
}
