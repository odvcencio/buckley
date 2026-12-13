package scratch

import (
	"context"
	"os"
	"strings"
	"time"
)

// Store is the domain interface for scratch storage.
type Store interface {
	Put(ctx context.Context, entry Entry) (Entry, error)
	Query(ctx context.Context, q QueryOptions) ([]Hit, error)
	History(ctx context.Context, id string) ([]Entry, error)
	Delete(ctx context.Context, id string) error
	Close() error
	Backend() string
}

// Entry is a single scratch record.
type Entry struct {
	ID        string
	SwarmID   string
	WorkerID  string
	Kind      string
	Symbol    string
	File      string
	Text      string
	Metadata  map[string]string
	Version   uint64
	UpdatedAt time.Time
}

// Hit is a search result.
type Hit struct {
	Entry Entry
	Score float32
}

// QueryOptions controls a Query.
type QueryOptions struct {
	Query       string
	SwarmID     string
	WorkerID    string
	Kind        string
	Symbol      string
	File        string
	Limit       int
	LexicalOnly bool
}

// Options controls opening a Store.
type Options struct {
	Disabled    bool
	Collection  string
	Embedder    string
	EmbedderDim int
	ModelsDir   string
}

// IsDisabledByEnv reports whether scratch is disabled via environment.
func IsDisabledByEnv() bool {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("BUCKLEY_SCRATCH_DISABLED"))); v == "1" || v == "true" || v == "yes" || v == "on" {
		return true
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("BUCKLEY_SCRATCH"))); v == "0" || v == "false" || v == "no" || v == "off" {
		return true
	}
	return false
}

// disabledStore is a safe no-op store.
type disabledStore struct{}

func (disabledStore) Put(_ context.Context, e Entry) (Entry, error) { return e, nil }
func (disabledStore) Query(_ context.Context, _ QueryOptions) ([]Hit, error) {
	return nil, nil
}
func (disabledStore) History(_ context.Context, _ string) ([]Entry, error) { return nil, nil }
func (disabledStore) Delete(_ context.Context, _ string) error             { return nil }
func (disabledStore) Close() error                                         { return nil }
func (disabledStore) Backend() string                                      { return "disabled" }

// NewDisabledStore returns a safe no-op store.
func NewDisabledStore() Store { return disabledStore{} }
