package scratch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"m31labs.dev/corkscrewdb"
)

// errClosed is returned by operations on a closed CorkscrewDB store.
var errClosed = errors.New("scratch: store is closed")

// corkscrewStore wraps m31labs.dev/corkscrewdb.
type corkscrewStore struct {
	db        *corkscrewdb.DB
	coll      *corkscrewdb.Collection
	provider  corkscrewdb.EmbeddingProvider
	remote    bool
	mu        sync.RWMutex
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

// isClosed reports whether Close has been initiated. Callers must not hold
// s.mu (read or write) when calling it.
func (s *corkscrewStore) isClosed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.closed
}

func ParseEmbedderSpec(spec string, explicitDim int) (name string, dim int, err error) {
	if explicitDim < 0 {
		return "", 0, fmt.Errorf("scratch: embedder dim must not be negative: %d", explicitDim)
	}
	name = strings.TrimSpace(spec)
	if idx := strings.LastIndex(name, "@"); idx >= 0 {
		suffix := strings.TrimSpace(name[idx+1:])
		parsed, parseErr := strconv.Atoi(suffix)
		if parseErr != nil {
			return "", 0, fmt.Errorf("scratch: parse embedder dim %q: %w", suffix, parseErr)
		}
		if parsed <= 0 {
			return "", 0, fmt.Errorf("scratch: embedder dim must be positive: %d", parsed)
		}
		dim = parsed
		name = strings.TrimSpace(name[:idx])
	}
	if explicitDim > 0 {
		dim = explicitDim
	}
	return name, dim, nil
}

func OpenProvider(embedder string, dim int, modelsDir string) (corkscrewdb.EmbeddingProvider, error) {
	name, resolvedDim, err := ParseEmbedderSpec(embedder, dim)
	if err != nil {
		return nil, fmt.Errorf("scratch: parse embedder: %w", err)
	}
	var eo []corkscrewdb.EosEmbedderOption
	if resolvedDim > 0 {
		eo = append(eo, corkscrewdb.WithOutputDim(resolvedDim))
	}
	switch strings.ToLower(name) {
	case "", "default", "omni-563k", "embedded":
		prov, err := corkscrewdb.OpenDefaultOmniProvider(eo...)
		if err != nil {
			return nil, fmt.Errorf("scratch: open default embedder: %w", err)
		}
		return prov, nil
	case "auto":
		prov, err := corkscrewdb.OpenBestAvailableEosOmniProvider(modelsDir, eo...)
		if err == nil {
			return prov, nil
		}
		prov, fallbackErr := corkscrewdb.OpenDefaultOmniProvider(eo...)
		if fallbackErr != nil {
			return nil, fmt.Errorf("scratch: open best available embedder %v; fallback to default embedder: %w", err, fallbackErr)
		}
		return prov, nil
	default:
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".omni") {
			prov, err := corkscrewdb.OpenEosOmniProvider(name, eo...)
			if err != nil {
				return nil, fmt.Errorf("scratch: open eos omni embedder %q: %w", name, err)
			}
			return prov, nil
		}
		if strings.HasSuffix(lower, ".mll") {
			prov, err := corkscrewdb.OpenEosEmbedderProvider(name, eo...)
			if err != nil {
				return nil, fmt.Errorf("scratch: open eos embedder %q: %w", name, err)
			}
			return prov, nil
		}
		prov, err := corkscrewdb.OpenEosCatalogProvider(name, modelsDir, eo...)
		if err != nil {
			return nil, fmt.Errorf("scratch: open eos catalog embedder %q: %w", name, err)
		}
		return prov, nil
	}
}

// Open opens a corkscrewdb-backed store in dir, or a disabled store when requested.
func Open(dir string, opts Options) (Store, error) {
	if opts.Disabled || IsDisabledByEnv() {
		return NewDisabledStore(), nil
	}
	collName := opts.Collection
	if strings.TrimSpace(collName) == "" {
		collName = "scratch"
	}
	if strings.TrimSpace(opts.Embedder) == "" && opts.EmbedderDim == 0 {
		db, err := corkscrewdb.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("scratch: open corkscrewdb: %w", err)
		}
		coll := db.Collection(collName, corkscrewdb.WithEosOmniDefaults())
		return &corkscrewStore{db: db, coll: coll}, nil
	}
	prov, err := OpenProvider(opts.Embedder, opts.EmbedderDim, opts.ModelsDir)
	if err != nil {
		return nil, fmt.Errorf("scratch: open embedder provider: %w", err)
	}
	db, err := corkscrewdb.Open(dir, corkscrewdb.WithProvider(prov))
	if err != nil {
		prov.Close()
		return nil, fmt.Errorf("scratch: open corkscrewdb: %w", err)
	}
	coll := db.Collection(collName, corkscrewdb.WithEosOmniDefaults())
	return &corkscrewStore{db: db, coll: coll, provider: prov}, nil
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("scratch-%d", time.Now().UnixNano())
	}
	return "scratch-" + hex.EncodeToString(b[:])
}

func cloneMetadata(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(m)+5)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func setIfNotEmpty(m map[string]string, key, value string) {
	if strings.TrimSpace(value) != "" {
		m[key] = value
	}
}

func entryFromMetadata(id, text string, md map[string]string, version uint64, updatedAt time.Time) Entry {
	e := Entry{
		ID:        id,
		SwarmID:   md["swarm_id"],
		WorkerID:  md["worker_id"],
		Kind:      md["kind"],
		Symbol:    md["symbol"],
		File:      md["file"],
		Text:      text,
		Metadata:  cloneMetadata(md),
		Version:   version,
		UpdatedAt: updatedAt,
	}
	return e
}

func (s *corkscrewStore) Put(_ context.Context, entry Entry) (Entry, error) {
	if strings.TrimSpace(entry.ID) == "" {
		entry.ID = newID()
	}
	md := cloneMetadata(entry.Metadata)
	setIfNotEmpty(md, "swarm_id", entry.SwarmID)
	setIfNotEmpty(md, "worker_id", entry.WorkerID)
	setIfNotEmpty(md, "kind", entry.Kind)
	setIfNotEmpty(md, "symbol", entry.Symbol)
	setIfNotEmpty(md, "file", entry.File)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Entry{}, errClosed
	}
	if err := s.coll.Put(entry.ID, corkscrewdb.Entry{Text: entry.Text, Metadata: md}); err != nil {
		return Entry{}, fmt.Errorf("scratch: put %s: %w", entry.ID, err)
	}
	out := entry
	out.Metadata = md
	if hist, err := s.coll.History(entry.ID); err == nil && len(hist) > 0 {
		last := hist[len(hist)-1]
		out.Version = last.LamportClock
		out.UpdatedAt = last.WallClock
		// Prefer history metadata/text if present.
		if len(last.Metadata) > 0 {
			out = entryFromMetadata(entry.ID, out.Text, last.Metadata, last.LamportClock, last.WallClock)
			if out.Text == "" {
				out.Text = last.Text
			}
		}
	}
	return out, nil
}

func (s *corkscrewStore) Query(_ context.Context, q QueryOptions) ([]Hit, error) {
	k := q.Limit
	if k <= 0 {
		k = 10
	}
	var filters []corkscrewdb.FilterOption
	add := func(key, value string) {
		if strings.TrimSpace(value) != "" {
			filters = append(filters, corkscrewdb.Filter(key, value))
		}
	}
	add("swarm_id", q.SwarmID)
	add("worker_id", q.WorkerID)
	add("kind", q.Kind)
	add("symbol", q.Symbol)
	add("file", q.File)

	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil, errClosed
	}
	var results []corkscrewdb.SearchResult
	var err error
	if q.LexicalOnly {
		results, err = s.coll.SearchBM25(q.Query, k, filters...)
	} else {
		results, err = s.coll.SearchMulti(corkscrewdb.MultiQuery{Text: q.Query, Filters: filters}, k)
		if err != nil {
			results, err = s.coll.SearchBM25(q.Query, k, filters...)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("scratch: query: %w", err)
	}
	hits := make([]Hit, 0, len(results))
	for _, r := range results {
		e := entryFromMetadata(r.ID, r.Text, r.Metadata, r.Version, time.Time{})
		hits = append(hits, Hit{Entry: e, Score: r.Score})
	}
	return hits, nil
}

func (s *corkscrewStore) History(_ context.Context, id string) ([]Entry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil, errClosed
	}
	hist, err := s.coll.History(id)
	if err != nil {
		return nil, fmt.Errorf("scratch: history %s: %w", id, err)
	}
	out := make([]Entry, 0, len(hist))
	for _, v := range hist {
		if v.Tombstone {
			out = out[:0]
			continue
		}
		out = append(out, entryFromMetadata(id, v.Text, v.Metadata, v.LamportClock, v.WallClock))
	}
	return out, nil
}

func (s *corkscrewStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errClosed
	}
	if err := s.coll.Delete(id); err != nil {
		return fmt.Errorf("scratch: delete %s: %w", id, err)
	}
	return nil
}

func (s *corkscrewStore) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		db := s.db
		provider := s.provider
		s.mu.Unlock()

		var err error
		if db != nil {
			err = db.Close()
		}
		if provider != nil {
			if cerr := provider.Close(); err == nil {
				err = cerr
			}
		}
		s.mu.Lock()
		s.closeErr = err
		s.mu.Unlock()
	})
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.closeErr
}

func (s *corkscrewStore) Backend() string {
	if s.remote {
		return "corkscrewdb-grpc"
	}
	return "corkscrewdb"
}
