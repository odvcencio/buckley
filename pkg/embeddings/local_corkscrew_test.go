package embeddings

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"m31labs.dev/buckley/pkg/storage"
)

func vectorNorm(vec []float64) float64 {
	sum := 0.0
	for _, v := range vec {
		sum += v * v
	}
	return math.Sqrt(sum)
}

func TestNewLocalProvider_DefaultEmbedded512(t *testing.T) {
	// Offline: no API key is required or consulted by the embedded provider.
	t.Setenv("OPENAI_API_KEY", "")
	prov, err := NewLocalProvider(LocalOptions{})
	if err != nil {
		t.Fatalf("NewLocalProvider: %v", err)
	}
	defer func() { _ = prov.Close() }()

	if got := prov.Dim(); got != 512 {
		t.Fatalf("Dim() = %d, want 512", got)
	}
	if got := prov.ProviderID(); got == "" {
		t.Fatal("ProviderID() is empty")
	}

	ctx := context.Background()
	vec, err := prov.Embed(ctx, "semantic search ranking go files")
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vec) != 512 {
		t.Fatalf("Embed len = %d, want 512", len(vec))
	}
	if norm := vectorNorm(vec); math.Abs(norm-1) > 1e-3 {
		t.Fatalf("vector norm = %v, want unit norm ~1", norm)
	}

	// Deterministic: same input yields the identical vector.
	vec2, err := prov.Embed(ctx, "semantic search ranking go files")
	if err != nil {
		t.Fatalf("Embed second: %v", err)
	}
	if !slices.Equal(vec, vec2) {
		t.Fatal("Embed is not deterministic for identical input")
	}

	// Cancelled context is honoured.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := prov.Embed(cancelled, "hello"); err == nil {
		t.Fatal("Embed with cancelled context: want error, got nil")
	}

	// Close is idempotent.
	if err := prov.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := prov.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestNewLocalProvider_DimSuffix256(t *testing.T) {
	prov, err := NewLocalProvider(LocalOptions{Model: "default@256"})
	if err != nil {
		t.Fatalf("NewLocalProvider: %v", err)
	}
	defer func() { _ = prov.Close() }()

	if got := prov.Dim(); got != 256 {
		t.Fatalf("Dim() = %d, want 256", got)
	}
	vec, err := prov.Embed(context.Background(), "hello embeddings")
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vec) != 256 {
		t.Fatalf("Embed len = %d, want 256", len(vec))
	}
	if norm := vectorNorm(vec); math.Abs(norm-1) > 1e-3 {
		t.Fatalf("vector norm = %v, want unit norm ~1", norm)
	}
}

func TestNewLocalProvider_AutoFallsBackToEmbedded(t *testing.T) {
	prov, err := NewLocalProvider(LocalOptions{Model: "auto", ModelsDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocalProvider(auto): %v", err)
	}
	defer func() { _ = prov.Close() }()

	vec, err := prov.Embed(context.Background(), "fallback embedding")
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vec) != 512 {
		t.Fatalf("Embed len = %d, want embedded fallback 512", len(vec))
	}
	if got := prov.Dim(); got != 512 {
		t.Fatalf("Dim() = %d, want 512", got)
	}
}

func TestNewLocalProvider_NilClose(t *testing.T) {
	var prov *LocalProvider
	if err := prov.Close(); err != nil {
		t.Fatalf("nil Close: %v", err)
	}
	if _, _, err := NewLocalSearcher(nil, LocalOptions{}); err == nil {
		t.Fatal("NewLocalSearcher(nil db): want error, got nil")
	}
}

func TestNewLocalSearcher_IndexesAndSearches(t *testing.T) {
	store, err := storage.New(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	defer func() { _ = store.Close() }()

	searcher, prov, err := NewLocalSearcher(store.DB(), LocalOptions{})
	if err != nil {
		t.Fatalf("NewLocalSearcher: %v", err)
	}
	defer func() { _ = prov.Close() }()

	root := t.TempDir()
	server := filepath.Join(root, "server.go")
	if err := os.WriteFile(server, []byte("package server\n\n// FooHandler handles Foo requests for the HTTP server\nfunc FooHandler() {}\n"), 0o644); err != nil {
		t.Fatalf("write server.go: %v", err)
	}
	other := filepath.Join(root, "cooking.go")
	if err := os.WriteFile(other, []byte("package cooking\n\n// BananaRecipe baking banana bread in a kitchen oven\nfunc BakeBananaBread() {}\n"), 0o644); err != nil {
		t.Fatalf("write cooking.go: %v", err)
	}

	ctx := context.Background()
	report, err := searcher.IndexDirectory(ctx, root)
	if err != nil {
		t.Fatalf("IndexDirectory: %v", err)
	}
	if report.Embedded < 2 {
		t.Fatalf("IndexDirectory embedded = %d, want at least 2 (report %+v)", report.Embedded, report)
	}

	results, err := searcher.Search(ctx, "FooHandler handles Foo requests for the HTTP server", 5)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("Search returned no results")
	}
	if got := results[0].Metadata["file"]; got != "server.go" {
		t.Fatalf("Search first result file = %q, want server.go (results %+v)", got, results)
	}
}
