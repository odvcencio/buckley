package embeddings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"m31labs.dev/buckley/pkg/scratch"
	"m31labs.dev/corkscrewdb"
)

// LocalOptions configures the offline CorkScrewDB embedder used by
// LocalProvider. Model accepts the specs understood by scratch.OpenProvider
// (for example "", "default", "default@256", "auto", a catalog alias, or a
// local ".omni"/".mll" path); Dim, when positive, overrides any dimension
// encoded in Model.
type LocalOptions struct {
	Model     string
	Dim       int
	ModelsDir string
}

// LocalProvider adapts a CorkScrewDB EmbeddingProvider to the
// EmbeddingProvider interface used by Searcher. The embedded default
// provider runs fully offline with no API key.
type LocalProvider struct {
	inner  corkscrewdb.EmbeddingProvider
	mu     sync.Mutex
	closed bool
}

// NewLocalProvider opens the CorkScrewDB embedder described by opts via
// scratch.OpenProvider.
func NewLocalProvider(opts LocalOptions) (*LocalProvider, error) {
	prov, err := scratch.OpenProvider(opts.Model, opts.Dim, opts.ModelsDir)
	if err != nil {
		return nil, fmt.Errorf("embeddings: open local embedder: %w", err)
	}
	if prov == nil {
		return nil, errors.New("embeddings: open local embedder: nil provider")
	}
	return &LocalProvider{inner: prov}, nil
}

// Embed encodes text with the underlying CorkScrewDB provider, converting
// the float32 result to float64.
func (p *LocalProvider) Embed(ctx context.Context, text string) ([]float64, error) {
	if p == nil {
		return nil, errors.New("embeddings: local provider not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.inner == nil {
		return nil, errors.New("embeddings: local provider closed")
	}
	encoded, err := p.inner.Encode(text)
	if err != nil {
		return nil, fmt.Errorf("embeddings: encode: %w", err)
	}
	out := make([]float64, len(encoded))
	for i, v := range encoded {
		out[i] = float64(v)
	}
	return out, nil
}

// Dim returns the embedding dimension produced by the underlying provider.
func (p *LocalProvider) Dim() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inner == nil {
		return 0
	}
	return p.inner.Dim()
}

// ProviderID returns the identifier of the underlying provider.
func (p *LocalProvider) ProviderID() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inner == nil {
		return ""
	}
	if ider, ok := p.inner.(interface{ ProviderID() string }); ok {
		return ider.ProviderID()
	}
	return ""
}

// Close releases the underlying provider. It is safe on a nil receiver and
// on repeated calls.
func (p *LocalProvider) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.inner == nil {
		return nil
	}
	p.closed = true
	return p.inner.Close()
}

// NewLocalSearcher opens a LocalProvider for opts and returns a Searcher
// backed by it and db, along with the provider so callers can close it.
func NewLocalSearcher(db *sql.DB, opts LocalOptions) (*Searcher, *LocalProvider, error) {
	if db == nil {
		return nil, nil, errors.New("embeddings: db is required")
	}
	prov, err := NewLocalProvider(opts)
	if err != nil {
		return nil, nil, err
	}
	return NewSearcher(prov, db), prov, nil
}
