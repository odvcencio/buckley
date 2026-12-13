package scratch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"m31labs.dev/corkscrewdb"
)

// corkscrewStore wraps m31labs.dev/corkscrewdb.
type corkscrewStore struct {
	db   *corkscrewdb.DB
	coll *corkscrewdb.Collection
	mu   sync.RWMutex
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
	db, err := corkscrewdb.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("scratch: open corkscrewdb: %w", err)
	}
	coll := db.Collection(collName, corkscrewdb.WithAutoBM25())
	return &corkscrewStore{db: db, coll: coll}, nil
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
	if err := s.coll.Delete(id); err != nil {
		return fmt.Errorf("scratch: delete %s: %w", id, err)
	}
	return nil
}

func (s *corkscrewStore) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *corkscrewStore) Backend() string { return "corkscrewdb" }
