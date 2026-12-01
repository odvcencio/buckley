package embeddings

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"m31labs.dev/buckley/pkg/storage"
)

func newTestReviewMemory(t *testing.T, provider EmbeddingProvider) (*ReviewMemory, *storage.Store) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "review_memory.db")
	store, err := storage.New(dbPath)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	mem, err := NewReviewMemory(store.DB(), provider)
	if err != nil {
		t.Fatalf("NewReviewMemory: %v", err)
	}
	return mem, store
}

func TestReviewMemory_RecordValidation(t *testing.T) {
	mem, _ := newTestReviewMemory(t, fakeProvider{})
	ctx := context.Background()

	tests := []struct {
		name    string
		entry   ReviewMemoryEntry
		wantErr bool
	}{
		{
			name: "valid confirmed finding",
			entry: ReviewMemoryEntry{
				Repo:     "m31labs/buckley",
				PRNumber: 42,
				Path:     "pkg/auth/session.go",
				Category: "security",
				Severity: "high",
				Summary:  "Missing constant-time token comparison allows timing side channel",
				Outcome:  ReviewOutcomeConfirmed,
			},
		},
		{
			name: "valid fixed finding",
			entry: ReviewMemoryEntry{
				Repo:     "m31labs/buckley",
				PRNumber: 43,
				Path:     "pkg/db/conn.go",
				Category: "reliability",
				Severity: "medium",
				Summary:  "Leaked rows.Close on early error return",
				Outcome:  ReviewOutcomeFixed,
			},
		},
		{
			name: "valid dismissed false positive",
			entry: ReviewMemoryEntry{
				Repo:     "m31labs/buckley",
				PRNumber: 44,
				Path:     "pkg/auth/session.go",
				Category: "security",
				Severity: "low",
				Summary:  "Flagged test fixture secret key in *_test.go",
				Outcome:  ReviewOutcomeDismissedFalsePositive,
			},
		},
		{
			name: "missing repo",
			entry: ReviewMemoryEntry{
				Summary: "Nil pointer dereference",
				Outcome: ReviewOutcomeConfirmed,
			},
			wantErr: true,
		},
		{
			name: "missing summary",
			entry: ReviewMemoryEntry{
				Repo:    "m31labs/buckley",
				Outcome: ReviewOutcomeConfirmed,
			},
			wantErr: true,
		},
		{
			name: "invalid outcome",
			entry: ReviewMemoryEntry{
				Repo:    "m31labs/buckley",
				Summary: "Unknown outcome test",
				Outcome: ReviewOutcome("ignored_unknown"),
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mem.RecordFinding(ctx, tt.entry)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestReviewMemory_RecallConfirmedAndDismissedFalsePositives(t *testing.T) {
	provider := &scriptedProvider{
		vectors: map[string][]float64{
			"sql.Rows leak":       {1, 0, 0},
			"Unclosed sql.Rows":   {0.98, 0.1, 0},
			"tx.Rollback defer":   {0.92, 0.2, 0},
			"CSS layout overflow": {0, 0, 1},
		},
	}
	mem, _ := newTestReviewMemory(t, provider)
	ctx := context.Background()

	entries := []ReviewMemoryEntry{
		{
			Repo:     "m31labs/buckley",
			PRNumber: 101,
			Path:     "pkg/storage/query.go",
			Category: "resource-leak",
			Severity: "high",
			Summary:  "Unclosed sql.Rows handle when scan fails inside loop",
			Outcome:  ReviewOutcomeConfirmed,
		},
		{
			Repo:     "m31labs/buckley",
			PRNumber: 108,
			Path:     "pkg/storage/query.go",
			Category: "resource-leak",
			Severity: "medium",
			Summary:  "False positive on tx.Rollback defer after Commit with sql.Rows helper",
			Outcome:  ReviewOutcomeDismissedFalsePositive,
		},
		{
			Repo:     "m31labs/buckley",
			PRNumber: 112,
			Path:     "pkg/storage/migrations.go",
			Category: "resource-leak",
			Severity: "medium",
			Summary:  "Missing rows.Err check after sql.Rows iteration",
			Outcome:  ReviewOutcomeFixed,
		},
		{
			Repo:     "m31labs/buckley",
			PRNumber: 120,
			Path:     "web/src/App.css",
			Category: "ui",
			Severity: "low",
			Summary:  "CSS layout overflow on narrow mobile viewport",
			Outcome:  ReviewOutcomeConfirmed,
		},
	}

	for _, e := range entries {
		if err := mem.RecordFinding(ctx, e); err != nil {
			t.Fatalf("RecordFinding PR #%d: %v", e.PRNumber, err)
		}
	}

	matches, err := mem.RecallSimilar(ctx, "m31labs/buckley", "sql.Rows leak in pkg/storage/query.go", 3)
	if err != nil {
		t.Fatalf("RecallSimilar: %v", err)
	}
	if len(matches) != 3 {
		t.Fatalf("expected 3 matches, got %d: %+v", len(matches), matches)
	}

	var sawConfirmed, sawDismissed bool
	for _, m := range matches {
		if m.Entry.PRNumber == 120 {
			t.Errorf("unrelated CSS finding PR #120 should not be in top-3 matches: %+v", matches)
		}
		if m.Score <= 0 {
			t.Errorf("expected positive RRF score, got %v", m.Score)
		}
		switch m.Entry.Outcome {
		case ReviewOutcomeConfirmed:
			sawConfirmed = true
			if m.IsFalsePositive {
				t.Errorf("confirmed finding should have IsFalsePositive=false")
			}
		case ReviewOutcomeDismissedFalsePositive:
			sawDismissed = true
			if !m.IsFalsePositive {
				t.Errorf("dismissed finding should have IsFalsePositive=true")
			}
		}
	}
	if !sawConfirmed {
		t.Fatalf("expected relevant confirmed bug in RecallSimilar results: %+v", matches)
	}
	if !sawDismissed {
		t.Fatalf("expected relevant dismissed false positive in RecallSimilar results: %+v", matches)
	}
}

func TestReviewMemory_RepoIsolation(t *testing.T) {
	mem, _ := newTestReviewMemory(t, fakeProvider{})
	ctx := context.Background()

	if err := mem.RecordFinding(ctx, ReviewMemoryEntry{
		Repo:     "org/repo-a",
		PRNumber: 1,
		Path:     "pkg/auth/token.go",
		Category: "security",
		Severity: "high",
		Summary:  "JWT signature verification skipped",
		Outcome:  ReviewOutcomeConfirmed,
	}); err != nil {
		t.Fatalf("RecordFinding repo-a: %v", err)
	}

	if err := mem.RecordFinding(ctx, ReviewMemoryEntry{
		Repo:     "org/repo-b",
		PRNumber: 2,
		Path:     "pkg/auth/token.go",
		Category: "security",
		Severity: "high",
		Summary:  "JWT signature verification skipped",
		Outcome:  ReviewOutcomeDismissedFalsePositive,
	}); err != nil {
		t.Fatalf("RecordFinding repo-b: %v", err)
	}

	matchesA, err := mem.RecallSimilar(ctx, "org/repo-a", "JWT signature verification", 5)
	if err != nil {
		t.Fatalf("RecallSimilar repo-a: %v", err)
	}
	if len(matchesA) != 1 || matchesA[0].Entry.Repo != "org/repo-a" {
		t.Fatalf("expected only org/repo-a findings, got %+v", matchesA)
	}

	matchesEmpty, err := mem.RecallSimilar(ctx, "org/unknown-repo", "JWT signature verification", 5)
	if err != nil {
		t.Fatalf("RecallSimilar unknown-repo: %v", err)
	}
	if len(matchesEmpty) != 0 {
		t.Fatalf("expected 0 matches for unknown repo, got %+v", matchesEmpty)
	}
}

func TestReviewMemory_UpsertOutcomePersistenceAndCacheInvalidation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "persist.db")
	store, err := storage.New(dbPath)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	defer store.Close()

	mem, err := NewReviewMemory(store.DB(), fakeProvider{})
	if err != nil {
		t.Fatalf("NewReviewMemory: %v", err)
	}

	ctx := context.Background()
	entry := ReviewMemoryEntry{
		Repo:     "m31labs/buckley",
		PRNumber: 55,
		Path:     "pkg/orchestrator/loop.go",
		Category: "concurrency",
		Severity: "high",
		Summary:  "Race condition accessing shared map without lock",
		Outcome:  ReviewOutcomeConfirmed,
	}
	if err := mem.RecordFinding(ctx, entry); err != nil {
		t.Fatalf("RecordFinding initial: %v", err)
	}

	matches, err := mem.RecallSimilar(ctx, "m31labs/buckley", "Race condition shared map", 5)
	if err != nil {
		t.Fatalf("first RecallSimilar: %v", err)
	}
	if len(matches) != 1 || matches[0].IsFalsePositive {
		t.Fatalf("expected 1 confirmed match, got %+v", matches)
	}
	if mem.ReloadCount() != 1 {
		t.Fatalf("ReloadCount after first recall = %d, want 1", mem.ReloadCount())
	}

	// Repeated recalls hit the in-memory VectorIndex + BM25 cache with zero SQLite reloads.
	for i := 0; i < 4; i++ {
		if _, err := mem.RecallSimilar(ctx, "m31labs/buckley", "shared map", 5); err != nil {
			t.Fatalf("cached RecallSimilar %d: %v", i, err)
		}
	}
	if mem.ReloadCount() != 1 {
		t.Fatalf("ReloadCount after cached recalls = %d, want 1", mem.ReloadCount())
	}

	// Re-record same finding as dismissed_false_positive -> updates outcome and invalidates cache.
	entry.Outcome = ReviewOutcomeDismissedFalsePositive
	if err := mem.RecordFinding(ctx, entry); err != nil {
		t.Fatalf("RecordFinding update outcome: %v", err)
	}

	matches, err = mem.RecallSimilar(ctx, "m31labs/buckley", "Race condition shared map", 5)
	if err != nil {
		t.Fatalf("RecallSimilar after update: %v", err)
	}
	if len(matches) != 1 || !matches[0].IsFalsePositive || matches[0].Entry.Outcome != ReviewOutcomeDismissedFalsePositive {
		t.Fatalf("expected updated dismissed_false_positive entry, got %+v", matches)
	}
	if mem.ReloadCount() != 2 {
		t.Fatalf("ReloadCount after update = %d, want 2", mem.ReloadCount())
	}

	// Fresh ReviewMemory instance over the same SQLite DB reloads persisted entries.
	reopened, err := NewReviewMemory(store.DB(), fakeProvider{})
	if err != nil {
		t.Fatalf("reopen NewReviewMemory: %v", err)
	}
	persisted, err := reopened.RecallSimilar(ctx, "m31labs/buckley", "shared map", 5)
	if err != nil {
		t.Fatalf("reopened RecallSimilar: %v", err)
	}
	if len(persisted) != 1 || !persisted[0].IsFalsePositive {
		t.Fatalf("expected persisted dismissed finding after reopen, got %+v", persisted)
	}

	// DeleteFinding removes entry and invalidates cache.
	if err := reopened.DeleteFinding(ctx, persisted[0].Entry.ID); err != nil {
		t.Fatalf("DeleteFinding: %v", err)
	}
	afterDelete, err := reopened.RecallSimilar(ctx, "m31labs/buckley", "shared map", 5)
	if err != nil {
		t.Fatalf("RecallSimilar after delete: %v", err)
	}
	if len(afterDelete) != 0 {
		t.Fatalf("expected 0 matches after DeleteFinding, got %+v", afterDelete)
	}
}

func TestReviewMemory_BM25FallbackWithoutProvider(t *testing.T) {
	mem, _ := newTestReviewMemory(t, nil)
	ctx := context.Background()

	if err := mem.RecordFinding(ctx, ReviewMemoryEntry{
		Repo:     "m31labs/buckley",
		PRNumber: 77,
		Path:     "pkg/embeddings/hybrid.go",
		Category: "bug",
		Severity: "medium",
		Summary:  "FuseRRF division by zero when k is negative",
		Outcome:  ReviewOutcomeFixed,
	}); err != nil {
		t.Fatalf("RecordFinding without provider: %v", err)
	}

	matches, err := mem.RecallSimilar(ctx, "m31labs/buckley", "FuseRRF negative", 5)
	if err != nil {
		t.Fatalf("RecallSimilar without provider: %v", err)
	}
	if len(matches) != 1 || matches[0].BM25Score <= 0 {
		t.Fatalf("expected BM25 match without embedding provider, got %+v", matches)
	}
}

func TestReviewMemory_ConcurrentRecordAndRecall(t *testing.T) {
	mem, _ := newTestReviewMemory(t, fakeProvider{})
	ctx := context.Background()

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				outcome := ReviewOutcomeConfirmed
				if (worker+i)%2 == 0 {
					outcome = ReviewOutcomeDismissedFalsePositive
				}
				err := mem.RecordFinding(ctx, ReviewMemoryEntry{
					Repo:     "m31labs/buckley",
					PRNumber: worker*100 + i,
					Path:     fmt.Sprintf("pkg/mod%d/file.go", worker),
					Category: "correctness",
					Severity: "medium",
					Summary:  fmt.Sprintf("Worker %d finding %d about context cancellation", worker, i),
					Outcome:  outcome,
				})
				if err != nil {
					t.Errorf("RecordFinding worker %d iter %d: %v", worker, i, err)
					return
				}
				if _, err := mem.RecallSimilar(ctx, "m31labs/buckley", "context cancellation", 5); err != nil {
					t.Errorf("RecallSimilar worker %d iter %d: %v", worker, i, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
