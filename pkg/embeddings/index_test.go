package embeddings

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/storage"
)

func TestVectorIndex_NormalizeAndSearch(t *testing.T) {
	tests := []struct {
		name      string
		stored    []float64
		query     []float64
		wantSim   float64
		wantFound bool
	}{
		{
			name:      "identical direction scaled",
			stored:    []float64{2, 4, 6},
			query:     []float64{1, 2, 3},
			wantSim:   1.0,
			wantFound: true,
		},
		{
			name:      "orthogonal vectors",
			stored:    []float64{1, 0, 0, 0},
			query:     []float64{0, 1, 0, 0},
			wantSim:   0.0,
			wantFound: true,
		},
		{
			name:      "opposite vectors",
			stored:    []float64{3, -4, 0},
			query:     []float64{-6, 8, 0},
			wantSim:   -1.0,
			wantFound: true,
		},
		{
			name:      "zero stored vector",
			stored:    []float64{0, 0, 0},
			query:     []float64{1, 2, 3},
			wantSim:   0.0,
			wantFound: true,
		},
		{
			name:      "dimension mismatch skipped",
			stored:    []float64{1, 2},
			query:     []float64{1, 2, 3},
			wantFound: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idx := NewVectorIndex()
			meta := map[string]string{"file": "a.go"}
			idx.Upsert("a.go", "content", tt.stored, meta)
			// Mutate caller map to verify defensive clone.
			meta["file"] = "mutated.go"

			results := idx.Search(tt.query, 5)
			if !tt.wantFound {
				if len(results) != 0 {
					t.Fatalf("expected 0 results for mismatched dimensions, got %d", len(results))
				}
				return
			}
			if len(results) != 1 {
				t.Fatalf("expected 1 result, got %d", len(results))
			}
			if math.Abs(results[0].Similarity-tt.wantSim) > 1e-5 {
				t.Fatalf("similarity = %v, want %v", results[0].Similarity, tt.wantSim)
			}
			if results[0].Metadata["file"] != "a.go" {
				t.Fatalf("expected cloned metadata file=a.go, got %q", results[0].Metadata["file"])
			}
			// Mutating returned metadata must not corrupt cached entry.
			results[0].Metadata["file"] = "corrupted.go"
			again := idx.Search(tt.query, 5)
			if again[0].Metadata["file"] != "a.go" {
				t.Fatalf("cached metadata was mutated to %q", again[0].Metadata["file"])
			}
		})
	}
}

func TestVectorIndex_UpsertAndDelete(t *testing.T) {
	idx := NewVectorIndex()
	idx.Upsert("a", "alpha", []float64{1, 0, 0}, nil)
	idx.Upsert("b", "beta", []float64{0, 1, 0}, nil)
	idx.Upsert("c", "gamma", []float64{0, 0, 1}, nil)

	if idx.Len() != 3 {
		t.Fatalf("Len() = %d, want 3", idx.Len())
	}

	// Overwrite existing entry.
	idx.Upsert("b", "beta-updated", []float64{1, 0, 0}, map[string]string{"file": "b.go"})
	if idx.Len() != 3 {
		t.Fatalf("Len() after overwrite = %d, want 3", idx.Len())
	}

	// Delete middle entry to exercise swap-remove.
	if !idx.Delete("b") {
		t.Fatalf("expected Delete(b) to return true")
	}
	if idx.Delete("b") {
		t.Fatalf("expected second Delete(b) to return false")
	}
	if idx.Len() != 2 {
		t.Fatalf("Len() after delete = %d, want 2", idx.Len())
	}

	res := idx.Search([]float64{0, 0, 1}, 5)
	if len(res) != 2 || res[0].ID != "c" {
		t.Fatalf("expected 'c' as top match after swap-remove, got %+v", res)
	}

	idx.Clear()
	if idx.Len() != 0 {
		t.Fatalf("Len() after Clear = %d, want 0", idx.Len())
	}
}

func TestSearcher_VectorIndexCacheHitAndInvalidation(t *testing.T) {
	searcher, cleanup := newTestSearcher(t)
	defer cleanup()

	ctx := context.Background()
	if err := searcher.IndexFile(ctx, "pkg/auth/login.go", "package auth\nfunc AuthenticateUser() {}\n"); err != nil {
		t.Fatalf("IndexFile login.go: %v", err)
	}
	if err := searcher.IndexFile(ctx, "pkg/db/pool.go", "package db\nfunc OpenPool() {}\n"); err != nil {
		t.Fatalf("IndexFile pool.go: %v", err)
	}

	// First search loads from SQLite once.
	results, err := searcher.Search(ctx, "AuthenticateUser", 5)
	if err != nil {
		t.Fatalf("first Search: %v", err)
	}
	if len(results) == 0 {
		t.Fatalf("expected search results")
	}
	if got := searcher.ReloadCount(); got != 1 {
		t.Fatalf("ReloadCount after first search = %d, want 1", got)
	}

	// Back-to-back searches with no mutations must hit the in-memory cache with zero SQLite full reloads.
	for i := 0; i < 5; i++ {
		if _, err := searcher.Search(ctx, fmt.Sprintf("query %d", i), 5); err != nil {
			t.Fatalf("cached Search %d: %v", i, err)
		}
	}
	if got := searcher.ReloadCount(); got != 1 {
		t.Fatalf("ReloadCount after 5 cached searches = %d, want 1", got)
	}

	// Indexing a new file invalidates the cache so the next search reloads once.
	if err := searcher.IndexFile(ctx, "pkg/cache/lru.go", "package cache\nfunc NewLRU() {}\n"); err != nil {
		t.Fatalf("IndexFile lru.go: %v", err)
	}
	results, err = searcher.Search(ctx, "NewLRU", 5)
	if err != nil {
		t.Fatalf("Search after IndexFile: %v", err)
	}
	if got := searcher.ReloadCount(); got != 2 {
		t.Fatalf("ReloadCount after IndexFile + Search = %d, want 2", got)
	}
	foundLRU := false
	for _, r := range results {
		if r.ID == "pkg/cache/lru.go" {
			foundLRU = true
			break
		}
	}
	if !foundLRU {
		t.Fatalf("expected newly indexed pkg/cache/lru.go in results: %+v", results)
	}

	// External direct SQLite mutation (bypassing Searcher) must be caught by watermark check.
	vecBytes, err := serializeEmbedding([]float64{10, 20})
	if err != nil {
		t.Fatalf("serializeEmbedding: %v", err)
	}
	if _, err := searcher.db.ExecContext(ctx, `
		INSERT INTO embeddings (file_path, content_hash, content, embedding, metadata, source_mod_time, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, "pkg/ext/direct.go", computeHash("direct"), "package ext\nfunc DirectInsert() {}\n", vecBytes, `{"file":"pkg/ext/direct.go"}`, time.Now().UTC().UnixMicro(), time.Now().UTC().Add(time.Second)); err != nil {
		t.Fatalf("direct SQL insert: %v", err)
	}
	if _, err := searcher.Search(ctx, "DirectInsert", 5); err != nil {
		t.Fatalf("Search after direct insert: %v", err)
	}
	if got := searcher.ReloadCount(); got != 3 {
		t.Fatalf("ReloadCount after direct SQL insert = %d, want 3", got)
	}

	// DeleteFile invalidates cache.
	if err := searcher.DeleteFile(ctx, "pkg/ext/direct.go"); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if _, err := searcher.Search(ctx, "DirectInsert", 5); err != nil {
		t.Fatalf("Search after DeleteFile: %v", err)
	}
	if got := searcher.ReloadCount(); got != 4 {
		t.Fatalf("ReloadCount after DeleteFile = %d, want 4", got)
	}
}

func TestVectorIndex_SyncSQLiteTableWithUpdatedAt(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "custom.db")
	store, err := storage.New(dbPath)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	defer store.Close()

	db := store.DB()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE custom_vectors (
			id TEXT PRIMARY KEY,
			content TEXT NOT NULL,
			embedding BLOB NOT NULL,
			updated_at INTEGER NOT NULL
		)
	`); err != nil {
		t.Fatalf("create table: %v", err)
	}

	v1, _ := serializeEmbedding([]float64{1, 0})
	v2, _ := serializeEmbedding([]float64{0, 1})
	if _, err := db.ExecContext(ctx, `INSERT INTO custom_vectors (id, content, embedding, updated_at) VALUES ('doc1', 'one', ?, 100)`, v1); err != nil {
		t.Fatalf("insert doc1: %v", err)
	}

	loadFn := func(ctx context.Context, db *sql.DB) ([]RawVectorEntry, error) {
		rows, err := db.QueryContext(ctx, `SELECT id, content, embedding FROM custom_vectors`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []RawVectorEntry
		for rows.Next() {
			var id, content string
			var blob []byte
			if err := rows.Scan(&id, &content, &blob); err != nil {
				return nil, err
			}
			vec, err := deserializeEmbedding(blob)
			if err != nil {
				return nil, err
			}
			out = append(out, RawVectorEntry{ID: id, Content: content, Embedding: vec})
		}
		return out, rows.Err()
	}

	idx := NewVectorIndex()
	reloaded, err := idx.SyncSQLiteTable(ctx, db, "custom_vectors", loadFn)
	if err != nil || !reloaded {
		t.Fatalf("initial sync = (%v, %v), want (true, nil)", reloaded, err)
	}

	// Same count and same updated_at -> cache hit.
	reloaded, err = idx.SyncSQLiteTable(ctx, db, "custom_vectors", loadFn)
	if err != nil || reloaded {
		t.Fatalf("second sync = (%v, %v), want (false, nil)", reloaded, err)
	}

	// Same row count, bumped updated_at -> must reload!
	if _, err := db.ExecContext(ctx, `UPDATE custom_vectors SET embedding = ?, updated_at = 200 WHERE id = 'doc1'`, v2); err != nil {
		t.Fatalf("update doc1: %v", err)
	}
	reloaded, err = idx.SyncSQLiteTable(ctx, db, "custom_vectors", loadFn)
	if err != nil || !reloaded {
		t.Fatalf("sync after updated_at bump = (%v, %v), want (true, nil)", reloaded, err)
	}
	res := idx.Search([]float64{0, 1}, 1)
	if len(res) != 1 || math.Abs(res[0].Similarity-1.0) > 1e-5 {
		t.Fatalf("expected updated vector similarity ~1.0, got %+v", res)
	}
}

func TestVectorIndex_ConcurrentSearchAndMutation(t *testing.T) {
	idx := NewVectorIndex()
	for i := 0; i < 50; i++ {
		idx.Upsert(fmt.Sprintf("doc-%d", i), "content", []float64{float64(i + 1), float64(50 - i), 1}, nil)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if id%2 == 0 {
					_ = idx.Search([]float64{1, 2, 3}, 5)
				} else {
					key := fmt.Sprintf("doc-%d", (id*10+i)%60)
					idx.Upsert(key, "updated", []float64{float64(i + 1), 1, 2}, map[string]string{"g": fmt.Sprintf("%d", id)})
					if i%7 == 0 {
						idx.Delete(key)
					}
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkVectorIndex_Search(b *testing.B) {
	const dims = 384
	const docs = 1000
	idx := NewVectorIndex()
	vec := make([]float64, dims)
	for i := 0; i < docs; i++ {
		for d := 0; d < dims; d++ {
			vec[d] = math.Sin(float64(i*dims+d) * 0.01)
		}
		idx.Upsert(fmt.Sprintf("file-%d.go", i), "package bench", vec, map[string]string{"file": fmt.Sprintf("file-%d.go", i)})
	}
	query := make([]float64, dims)
	for d := 0; d < dims; d++ {
		query[d] = math.Cos(float64(d) * 0.02)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := idx.Search(query, 10)
		if len(res) != 10 {
			b.Fatalf("expected 10 results, got %d", len(res))
		}
	}
}

func BenchmarkSearcher_CachedSearch(b *testing.B) {
	tempDir := b.TempDir()
	store, err := storage.New(filepath.Join(tempDir, "bench.db"))
	if err != nil {
		b.Fatalf("storage.New: %v", err)
	}
	defer store.Close()

	searcher := NewSearcher(fakeProvider{}, store.DB())
	ctx := context.Background()
	for i := 0; i < 100; i++ {
		if err := searcher.IndexFile(ctx, fmt.Sprintf("pkg/mod%d/file.go", i), fmt.Sprintf("package mod%d\nfunc Handler%d() {}\n", i, i)); err != nil {
			b.Fatalf("IndexFile: %v", err)
		}
	}
	// Prime cache once.
	if _, err := searcher.Search(ctx, "Handler42", 5); err != nil {
		b.Fatalf("prime Search: %v", err)
	}
	reloadsBefore := searcher.ReloadCount()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := searcher.Search(ctx, "Handler42", 5); err != nil {
			b.Fatalf("Search: %v", err)
		}
	}
	b.StopTimer()

	if searcher.ReloadCount() != reloadsBefore {
		b.Fatalf("expected zero SQLite full reloads during cached benchmark, got %d -> %d", reloadsBefore, searcher.ReloadCount())
	}
}
