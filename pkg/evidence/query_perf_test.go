package evidence

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newQueryPerfStore(t *testing.T) *SQLiteStore {
	t.Helper()
	dir := t.TempDir()
	store, err := New(filepath.Join(dir, "evidence.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestSQLiteStore_Query_PerfAssociationsLargeBodies verifies that Query pushes association filters and
// limits into SQL while returning only summary fields for objects whose
// bodies are large. ObjectSummary has no InlineBody, BlobPath, or Encoding
// field, so results exclude inline bodies by construction; ByteCount and
// ContentSHA256 still describe the full stored body.
func TestSQLiteStore_Query_PerfAssociationsLargeBodies(t *testing.T) {
	store := newQueryPerfStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// Large inline body (under InlineThreshold) stored in the row itself.
	targetBody := bytes.Repeat([]byte("target-body-"), 500)
	// Large body over InlineThreshold, stored as a blob.
	newerBody := bytes.Repeat([]byte("newer-match-body-"), 700)
	decoyBody := []byte("decoy-body-newest")

	target, err := store.Put(ctx, Object{
		Kind:            KindToolResult,
		MediaType:       "text/plain",
		InlineBody:      targetBody,
		EstimatedTokens: 42,
		CreatedAt:       now.Add(-2 * time.Hour),
		Metadata: map[string]any{
			MetaSessionID: "sess-perf-1",
			MetaRunID:     "run-perf-1",
			MetaTaskID:    "task-perf-1",
			MetaPath:      "pkg/query_perf.go",
			MetaEntityID:  "entity-perf-1",
			"label":       "Quarterly Report",
		},
	})
	if err != nil {
		t.Fatalf("Put(target) error = %v", err)
	}
	if target.Storage != StorageInline {
		t.Fatalf("target Storage = %v, want %v for a %d-byte inline body", target.Storage, StorageInline, len(targetBody))
	}

	newer, err := store.Put(ctx, Object{
		Kind:            KindToolResult,
		MediaType:       "text/plain",
		InlineBody:      newerBody,
		EstimatedTokens: 43,
		CreatedAt:       now.Add(-time.Hour),
		Metadata: map[string]any{
			MetaSessionID: "sess-perf-1",
			MetaRunID:     "run-perf-2",
			MetaTaskID:    "task-perf-2",
			MetaPath:      "pkg/newer.go",
			MetaEntityID:  "entity-perf-2",
			"label":       "Newer Match",
		},
	})
	if err != nil {
		t.Fatalf("Put(newer) error = %v", err)
	}
	if newer.Storage != StorageBlob {
		t.Fatalf("newer Storage = %v, want %v for a %d-byte body", newer.Storage, StorageBlob, len(newerBody))
	}

	decoy, err := store.Put(ctx, Object{
		Kind:       KindToolResult,
		MediaType:  "text/plain",
		InlineBody: decoyBody,
		CreatedAt:  now,
		Metadata: map[string]any{
			MetaSessionID: "sess-other",
			MetaRunID:     "run-other",
			MetaTaskID:    "task-other",
			MetaPath:      "pkg/other.go",
			MetaEntityID:  "entity-other",
			"label":       "Monthly Memo",
		},
	})
	if err != nil {
		t.Fatalf("Put(decoy) error = %v", err)
	}

	// An object with no metadata at all: SQL association filters must skip
	// it (its metadata_json is empty) rather than fail or match it.
	if _, err := store.Put(ctx, Object{
		Kind:       KindToolResult,
		MediaType:  "text/plain",
		InlineBody: []byte("no-metadata-body"),
		CreatedAt:  now.Add(-30 * time.Minute),
	}); err != nil {
		t.Fatalf("Put(no-metadata) error = %v", err)
	}

	mustQuery := func(q Query) []ObjectSummary {
		t.Helper()
		rows, err := store.Query(ctx, q)
		if err != nil {
			t.Fatalf("Query(%+v) error = %v", q, err)
		}
		return rows
	}

	// checkSummary verifies every summary field against the stored object
	// and its full (large) body, without the body appearing in the result.
	checkSummary := func(got ObjectSummary, want Object, body []byte) {
		t.Helper()
		if got.ID != want.ID ||
			got.Kind != want.Kind ||
			got.MediaType != want.MediaType ||
			got.ContentSHA256 != ContentSHA256Hex(body) ||
			got.ByteCount != int64(len(body)) ||
			got.EstimatedTokens != want.EstimatedTokens ||
			got.Sensitivity != want.Sensitivity ||
			got.Storage != want.Storage ||
			!got.CreatedAt.Equal(want.CreatedAt) {
			t.Fatalf("summary mismatch:\n got %+v\nwant ID=%s Kind=%s MediaType=%s SHA256=%s ByteCount=%d EstimatedTokens=%d Sensitivity=%s Storage=%s CreatedAt=%s",
				got, want.ID, want.Kind, want.MediaType, ContentSHA256Hex(body), len(body), want.EstimatedTokens, want.Sensitivity, want.Storage, want.CreatedAt)
		}
		for key, wantValue := range want.Metadata {
			if got.Metadata[key] != wantValue {
				t.Fatalf("summary metadata[%q] = %v, want %v (summary %+v)", key, got.Metadata[key], wantValue, got)
			}
		}
	}

	checkTargetOnly := func(q Query) {
		t.Helper()
		rows := mustQuery(q)
		if len(rows) != 1 {
			t.Fatalf("Query(%+v) returned %d rows, want only target %s: %+v", q, len(rows), target.ID, rows)
		}
		checkSummary(rows[0], target, targetBody)
	}

	// SessionID matches both sess-perf-1 objects, newest first; the newer
	// decoy is excluded by the SQL filter.
	bySession := mustQuery(Query{SessionID: "sess-perf-1"})
	if len(bySession) != 2 {
		t.Fatalf("Query by SessionID returned %d rows, want 2: %+v", len(bySession), bySession)
	}
	checkSummary(bySession[0], newer, newerBody)
	checkSummary(bySession[1], target, targetBody)

	// Each remaining association selects only the target.
	checkTargetOnly(Query{RunID: "run-perf-1"})
	checkTargetOnly(Query{TaskID: "task-perf-1"})
	checkTargetOnly(Query{Path: "pkg/query_perf.go"})
	checkTargetOnly(Query{EntityID: "entity-perf-1"})

	// Text is case-insensitive against string metadata values and is
	// filtered in Go, so a newer non-matching decoy must not consume Limit.
	checkTargetOnly(Query{Text: "QUARTERLY REPORT"})
	checkTargetOnly(Query{Text: "quarterly report", Limit: 1})

	// Limit without Text is pushed to SQL after association filtering:
	// the newest matching object wins, not the newest overall decoy.
	limited := mustQuery(Query{SessionID: "sess-perf-1", Limit: 1})
	if len(limited) != 1 {
		t.Fatalf("Query by SessionID with Limit=1 returned %d rows, want 1: %+v", len(limited), limited)
	}
	checkSummary(limited[0], newer, newerBody)

	// Unfiltered Limit returns the newest object overall.
	limitedAll := mustQuery(Query{Limit: 1})
	if len(limitedAll) != 1 {
		t.Fatalf("Query with Limit=1 returned %d rows, want 1: %+v", len(limitedAll), limitedAll)
	}
	checkSummary(limitedAll[0], decoy, decoyBody)

	// A non-matching association returns no rows.
	if rows := mustQuery(Query{SessionID: "sess-missing"}); len(rows) != 0 {
		t.Fatalf("Query by missing SessionID returned %d rows, want 0: %+v", len(rows), rows)
	}
}

func BenchmarkSQLiteStore_QueryBySession(b *testing.B) {
	dir := b.TempDir()
	store, err := New(filepath.Join(dir, "evidence-bench.db"))
	if err != nil {
		b.Fatalf("New() error = %v", err)
	}
	b.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	for i := 0; i < 100; i++ {
		body := []byte(fmt.Sprintf("bench-body-%d-%s", i, strings.Repeat("bench-", 256)))
		if _, err := store.Put(ctx, Object{
			Kind:       KindToolResult,
			MediaType:  "text/plain",
			InlineBody: body,
			Metadata: map[string]any{
				MetaSessionID: fmt.Sprintf("sess-bench-%d", i%5),
			},
		}); err != nil {
			b.Fatalf("Put(bench %d) error = %v", i, err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := store.Query(ctx, Query{SessionID: "sess-bench-1"})
		if err != nil {
			b.Fatalf("Query() error = %v", err)
		}
		if len(rows) != 20 {
			b.Fatalf("Query() returned %d rows, want 20", len(rows))
		}
	}
}
