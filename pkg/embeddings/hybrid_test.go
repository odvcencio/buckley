package embeddings

import (
	"context"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"m31labs.dev/buckley/pkg/storage"
)

func TestTokenizeCode_Cases(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		contains []string
		wantNil  bool
	}{
		{
			name:    "empty string",
			input:   "",
			wantNil: true,
		},
		{
			name:     "snake_case identifier",
			input:    "review_memory_entries",
			contains: []string{"review", "memory", "entries", "review_memory_entries"},
		},
		{
			name:     "camelCase and PascalCase with acronyms",
			input:    "parseHTTPResponse NewReviewMemory",
			contains: []string{"parse", "http", "response", "parsehttpresponse", "new", "review", "memory", "newreviewmemory"},
		},
		{
			name:     "slashed and dotted file path",
			input:    "pkg/embeddings/review_memory.go",
			contains: []string{"pkg", "embeddings", "review", "memory", "review_memory", "go"},
		},
		{
			name:     "alphanumeric digit boundaries",
			input:    "HTTP2Client v2Handler",
			contains: []string{"http", "2", "client", "http2client", "v", "2", "handler", "v2handler"},
		},
		{
			name:    "punctuation only",
			input:   "/// ... ___ () {}",
			wantNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := TokenizeCode(tt.input)
			if tt.wantNil {
				if len(got) != 0 {
					t.Fatalf("TokenizeCode(%q) = %v, want empty", tt.input, got)
				}
				return
			}
			for _, want := range tt.contains {
				if !slices.Contains(got, want) {
					t.Errorf("TokenizeCode(%q) = %v, missing token %q", tt.input, got, want)
				}
			}
		})
	}
}

func TestBM25Index_RankingAndMutations(t *testing.T) {
	idx := NewBM25Index()
	idx.Upsert(BM25Document{
		ID:       "auth.go",
		Path:     "pkg/auth/jwt_validator.go",
		Content:  "func ValidateJWTToken(token string) error { return nil }",
		Metadata: map[string]string{"file": "pkg/auth/jwt_validator.go"},
	})
	idx.Upsert(BM25Document{
		ID:       "router.go",
		Path:     "pkg/http/router.go",
		Content:  "func RouteRequest(path string) error { return validate(path) }",
		Metadata: map[string]string{"file": "pkg/http/router.go"},
	})
	idx.Upsert(BM25Document{
		ID:       "db.go",
		Path:     "pkg/storage/sqlite.go",
		Content:  "func OpenSQLiteDatabase(path string) error { return nil }",
		Metadata: map[string]string{"file": "pkg/storage/sqlite.go"},
	})

	tests := []struct {
		name      string
		query     string
		wantTopID string
	}{
		{
			name:      "exact camelCase symbol match",
			query:     "ValidateJWTToken",
			wantTopID: "auth.go",
		},
		{
			name:      "path snake_case token match",
			query:     "jwt validator",
			wantTopID: "auth.go",
		},
		{
			name:      "database symbol match",
			query:     "OpenSQLiteDatabase",
			wantTopID: "db.go",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results := idx.Search(tt.query, 3)
			if len(results) == 0 {
				t.Fatalf("expected results for %q", tt.query)
			}
			if results[0].ID != tt.wantTopID {
				t.Fatalf("top result for %q = %q, want %q (all: %+v)", tt.query, results[0].ID, tt.wantTopID, results)
			}
			if results[0].Score <= 0 {
				t.Fatalf("expected positive BM25 score, got %v", results[0].Score)
			}
		})
	}

	// Overwrite and delete behavior.
	idx.Upsert(BM25Document{
		ID:      "router.go",
		Path:    "pkg/http/router.go",
		Content: "func GraphQLResolver() {}",
	})
	if res := idx.Search("GraphQLResolver", 1); len(res) != 1 || res[0].ID != "router.go" {
		t.Fatalf("expected updated router.go for GraphQLResolver, got %+v", res)
	}
	if !idx.Delete("router.go") {
		t.Fatalf("expected Delete(router.go) to succeed")
	}
	if res := idx.Search("GraphQLResolver", 1); len(res) != 0 {
		t.Fatalf("expected 0 results after Delete, got %+v", res)
	}
}

func TestFuseRRF_Ranking(t *testing.T) {
	vec := SearchResults{
		{ID: "semantic-only", Content: "sem", Similarity: 0.95},
		{ID: "both", Content: "both", Similarity: 0.85},
		{ID: "low-vec", Content: "low", Similarity: 0.20},
	}
	bm25 := []BM25Result{
		{ID: "exact-only", Content: "exact", Score: 9.2},
		{ID: "both", Content: "both", Score: 6.4},
	}

	fused := FuseRRF(vec, bm25, DefaultRRFK, 3)
	if len(fused) != 3 {
		t.Fatalf("expected 3 fused results, got %d", len(fused))
	}

	// "both" appears at rank 2 in vector and rank 2 in BM25: 2/(60+2) = 0.032258...
	// "semantic-only" and "exact-only" each get 1/(60+1) = 0.016393...
	if fused[0].ID != "both" {
		t.Fatalf("expected dual-signal 'both' ranked #1, got %q (%+v)", fused[0].ID, fused)
	}
	wantBoth := 1.0/62.0 + 1.0/62.0
	if math.Abs(fused[0].Similarity-wantBoth) > 1e-9 {
		t.Fatalf("RRF score for 'both' = %v, want %v", fused[0].Similarity, wantBoth)
	}
	if fused[0].VectorScore != 0.85 || fused[0].BM25Score != 6.4 {
		t.Fatalf("expected component scores preserved, got vec=%v bm25=%v", fused[0].VectorScore, fused[0].BM25Score)
	}
}

// scriptedProvider returns orthogonal/controlled vectors so hybrid tests can prove
// exact-symbol recall even when cosine similarity is far below 0.72.
type scriptedProvider struct {
	mu      sync.RWMutex
	vectors map[string][]float64
}

func (p *scriptedProvider) Embed(ctx context.Context, text string) ([]float64, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for substr, vec := range p.vectors {
		if strings.Contains(text, substr) {
			return vec, nil
		}
	}
	return []float64{0, 0, 1}, nil
}

func TestSearcher_HybridSearchSurfacesExactSymbolAndSemantic(t *testing.T) {
	store, err := storage.New(filepath.Join(t.TempDir(), "hybrid.db"))
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	defer store.Close()

	provider := &scriptedProvider{
		vectors: map[string][]float64{
			// Query vector points along axis 0.
			"RetryBackoffPolicy": {1, 0, 0},
			// Semantic-only doc: very close to axis 0, no lexical overlap with RetryBackoffPolicy.
			"exponential delay between attempts": {0.99, 0.14, 0},
			// Exact-symbol doc: orthogonal to axis 0 (cosine=0.0, way below 0.72!), exact symbol match.
			"func RetryBackoffPolicy": {0, 1, 0},
			// Dual-match doc: moderate cosine (0.60, still below 0.72!) + symbol match.
			"ConfigureRetryBackoffPolicy": {0.6, 0.8, 0},
			// Unrelated noise doc.
			"renderMarkdownTable": {0, 0, 1},
		},
	}

	searcher := NewSearcher(provider, store.DB())
	ctx := context.Background()

	files := map[string]string{
		"pkg/net/semantic.go": "package net\n// Uses exponential delay between attempts to avoid thundering herd.\nfunc sleepLoop() {}\n",
		"pkg/net/exact.go":    "package net\nfunc RetryBackoffPolicy(attempt int) int { return attempt * 2 }\n",
		"pkg/net/dual.go":     "package net\n// ConfigureRetryBackoffPolicy tunes retry backoff policy for HTTP calls.\nfunc ConfigureRetryBackoffPolicy() {}\n",
		"pkg/ui/markdown.go":  "package ui\nfunc renderMarkdownTable() {}\n",
	}
	for path, content := range files {
		if err := searcher.IndexFile(ctx, path, content); err != nil {
			t.Fatalf("IndexFile %s: %v", path, err)
		}
	}

	results, err := searcher.HybridSearch(ctx, "RetryBackoffPolicy", 3)
	if err != nil {
		t.Fatalf("HybridSearch: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 hybrid results, got %d: %+v", len(results), results)
	}

	gotIDs := []string{results[0].ID, results[1].ID, results[2].ID}
	for _, want := range []string{"pkg/net/exact.go", "pkg/net/semantic.go", "pkg/net/dual.go"} {
		if !slices.Contains(gotIDs, want) {
			t.Errorf("HybridSearch top-3 = %v, expected %q to surface alongside semantic & exact matches", gotIDs, want)
		}
	}
	if slices.Contains(gotIDs, "pkg/ui/markdown.go") {
		t.Errorf("unrelated pkg/ui/markdown.go should not outrank matching docs: %v", gotIDs)
	}

	// Verify back-to-back HybridSearch hits the cached index with zero additional reloads.
	reloads := searcher.ReloadCount()
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := searcher.HybridSearch(ctx, "RetryBackoffPolicy", 3)
			if err != nil {
				t.Errorf("concurrent HybridSearch error: %v", err)
				return
			}
			if len(res) != 3 {
				t.Errorf("concurrent HybridSearch len = %d, want 3", len(res))
			}
		}()
	}
	wg.Wait()
	if searcher.ReloadCount() != reloads {
		t.Fatalf("expected zero reloads on concurrent cached HybridSearch, got %d -> %d", reloads, searcher.ReloadCount())
	}
}
