package embeddings

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"
)

// ReviewOutcome records the final disposition of a historical PR review finding.
type ReviewOutcome string

const (
	// ReviewOutcomeConfirmed marks a finding validated as a real issue.
	ReviewOutcomeConfirmed ReviewOutcome = "confirmed"
	// ReviewOutcomeFixed marks a finding that was resolved in code.
	ReviewOutcomeFixed ReviewOutcome = "fixed"
	// ReviewOutcomeDismissedFalsePositive marks a finding dismissed as noise/false positive.
	ReviewOutcomeDismissedFalsePositive ReviewOutcome = "dismissed_false_positive"
)

// Valid reports whether o is a supported ReviewOutcome.
func (o ReviewOutcome) Valid() bool {
	switch o {
	case ReviewOutcomeConfirmed, ReviewOutcomeFixed, ReviewOutcomeDismissedFalsePositive:
		return true
	default:
		return false
	}
}

// ReviewMemoryEntry captures a single PR review finding and its outcome.
type ReviewMemoryEntry struct {
	ID        string        `json:"id,omitempty"`
	Repo      string        `json:"repo"`
	PRNumber  int           `json:"pr_number"`
	Path      string        `json:"path"`
	Category  string        `json:"category"`
	Severity  string        `json:"severity"`
	Summary   string        `json:"summary"`
	Outcome   ReviewOutcome `json:"outcome"`
	CreatedAt time.Time     `json:"created_at,omitempty"`
	UpdatedAt time.Time     `json:"updated_at,omitempty"`
}

// ReviewMemoryMatch pairs a recalled historical finding with its hybrid retrieval scores.
type ReviewMemoryMatch struct {
	Entry           ReviewMemoryEntry `json:"entry"`
	Score           float64           `json:"score"`
	VectorScore     float64           `json:"vector_score,omitempty"`
	BM25Score       float64           `json:"bm25_score,omitempty"`
	IsFalsePositive bool              `json:"is_false_positive"`
}

// ReviewMemoryOption configures a ReviewMemory store.
type ReviewMemoryOption func(*ReviewMemory)

// WithReviewMemoryRRFK sets the Reciprocal Rank Fusion k constant for ReviewMemory.
func WithReviewMemoryRRFK(k int) ReviewMemoryOption {
	return func(m *ReviewMemory) {
		if k > 0 {
			m.rrfK = k
		}
	}
}

// ReviewMemory persists cross-PR review findings and dismissed false positives in SQLite
// and recalls similar historical entries using VectorIndex + BM25 hybrid RRF retrieval.
type ReviewMemory struct {
	db          *sql.DB
	provider    EmbeddingProvider
	rrfK        int
	vectorIndex *VectorIndex
	bm25Index   *BM25Index

	stateMu sync.RWMutex
	entries map[string]ReviewMemoryEntry
}

const reviewMemoryTable = "review_memory_entries"

// NewReviewMemory initializes the SQLite review_memory_entries table and creates a ReviewMemory instance.
// provider may be nil to operate in BM25-only retrieval mode.
func NewReviewMemory(db *sql.DB, provider EmbeddingProvider, opts ...ReviewMemoryOption) (*ReviewMemory, error) {
	if db == nil {
		return nil, fmt.Errorf("review memory: database handle is required")
	}

	if err := ensureReviewMemorySchema(db); err != nil {
		return nil, fmt.Errorf("review memory: ensure schema: %w", err)
	}

	m := &ReviewMemory{
		db:          db,
		provider:    provider,
		rrfK:        DefaultRRFK,
		vectorIndex: NewVectorIndex(),
		bm25Index:   NewBM25Index(),
		entries:     make(map[string]ReviewMemoryEntry),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m, nil
}

func ensureReviewMemorySchema(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS review_memory_entries (
			id TEXT PRIMARY KEY,
			repo TEXT NOT NULL,
			pr_number INTEGER NOT NULL,
			path TEXT NOT NULL,
			category TEXT NOT NULL,
			severity TEXT NOT NULL,
			summary TEXT NOT NULL,
			outcome TEXT NOT NULL,
			embedding BLOB,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_review_memory_repo ON review_memory_entries(repo)`,
		`CREATE INDEX IF NOT EXISTS idx_review_memory_repo_outcome ON review_memory_entries(repo, outcome)`,
		`CREATE INDEX IF NOT EXISTS idx_review_memory_updated ON review_memory_entries(updated_at)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// RecordFinding persists a review finding (or updates an existing finding's outcome)
// and invalidates the in-memory retrieval indexes.
func (m *ReviewMemory) RecordFinding(ctx context.Context, entry ReviewMemoryEntry) error {
	if m == nil || m.db == nil {
		return fmt.Errorf("review memory not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	entry.Repo = strings.TrimSpace(entry.Repo)
	entry.Path = normalizeDisplayPath(strings.TrimSpace(entry.Path))
	entry.Category = strings.TrimSpace(entry.Category)
	entry.Severity = strings.TrimSpace(entry.Severity)
	entry.Summary = strings.TrimSpace(entry.Summary)

	if entry.Repo == "" {
		return fmt.Errorf("review memory: repo is required")
	}
	if entry.Summary == "" {
		return fmt.Errorf("review memory: summary is required")
	}
	if !entry.Outcome.Valid() {
		return fmt.Errorf("review memory: invalid outcome %q (expected confirmed, fixed, or dismissed_false_positive)", entry.Outcome)
	}

	if entry.ID == "" {
		entry.ID = computeReviewMemoryID(entry)
	}

	now := time.Now().UTC()
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = now
	}
	if entry.UpdatedAt.IsZero() {
		entry.UpdatedAt = now
	}

	var embeddingBytes []byte
	if m.provider != nil {
		docText := reviewEntryDocumentText(entry)
		vec, err := m.provider.Embed(ctx, docText)
		if err != nil {
			return fmt.Errorf("review memory: embed finding %s: %w", entry.ID, err)
		}
		embeddingBytes, err = serializeEmbedding(vec)
		if err != nil {
			return fmt.Errorf("review memory: serialize embedding %s: %w", entry.ID, err)
		}
	}

	_, err := m.db.ExecContext(ctx, `
		INSERT INTO review_memory_entries (
			id, repo, pr_number, path, category, severity, summary, outcome, embedding, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			repo = excluded.repo,
			pr_number = excluded.pr_number,
			path = excluded.path,
			category = excluded.category,
			severity = excluded.severity,
			summary = excluded.summary,
			outcome = excluded.outcome,
			embedding = excluded.embedding,
			updated_at = excluded.updated_at
	`,
		entry.ID,
		entry.Repo,
		entry.PRNumber,
		entry.Path,
		entry.Category,
		entry.Severity,
		entry.Summary,
		string(entry.Outcome),
		embeddingBytes,
		entry.CreatedAt.UTC().UnixNano(),
		entry.UpdatedAt.UTC().UnixNano(),
	)
	if err != nil {
		return fmt.Errorf("review memory: store finding %s: %w", entry.ID, err)
	}

	m.vectorIndex.Invalidate()
	return nil
}

// DeleteFinding removes a persisted review memory entry by ID and invalidates cached indexes.
func (m *ReviewMemory) DeleteFinding(ctx context.Context, id string) error {
	if m == nil || m.db == nil {
		return fmt.Errorf("review memory not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if id == "" {
		return fmt.Errorf("review memory: finding ID is required")
	}
	if _, err := m.db.ExecContext(ctx, `DELETE FROM review_memory_entries WHERE id = ?`, id); err != nil {
		return fmt.Errorf("review memory: delete finding %s: %w", id, err)
	}
	m.vectorIndex.Invalidate()
	return nil
}

// RecallSimilar retrieves similar historical review findings for repo using
// VectorIndex + BM25 hybrid Reciprocal Rank Fusion. It returns both relevant
// past confirmed/fixed bugs and previously dismissed false positives so callers
// can learn from past reviews and suppress recurring false positives.
func (m *ReviewMemory) RecallSimilar(ctx context.Context, repo, query string, limit int) ([]ReviewMemoryMatch, error) {
	if m == nil || m.db == nil {
		return nil, fmt.Errorf("review memory not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit < 0 {
		return nil, fmt.Errorf("review memory: limit must be non-negative, got %d", limit)
	}

	if err := m.syncIndexes(ctx); err != nil {
		return nil, fmt.Errorf("review memory: sync indexes: %w", err)
	}

	repo = strings.TrimSpace(repo)
	candidateLimit := 0
	if limit > 0 {
		candidateLimit = limit * 4
		if candidateLimit < 50 {
			candidateLimit = 50
		}
	}

	var vectorResults SearchResults
	if m.provider != nil {
		queryVec, err := m.provider.Embed(ctx, query)
		if err != nil {
			return nil, fmt.Errorf("review memory: embed query: %w", err)
		}
		vectorResults = m.vectorIndex.SearchFiltered(queryVec, candidateLimit, func(entry VectorEntry) bool {
			return repo == "" || entry.Metadata["repo"] == repo
		})
	}

	bm25Results := m.bm25Index.SearchFiltered(query, candidateLimit, func(doc BM25Document) bool {
		return repo == "" || doc.Metadata["repo"] == repo
	})

	fused := FuseRRF(vectorResults, bm25Results, m.rrfK, limit)
	if len(fused) == 0 {
		return []ReviewMemoryMatch{}, nil
	}

	m.stateMu.RLock()
	matches := make([]ReviewMemoryMatch, 0, len(fused))
	for _, res := range fused {
		entry, ok := m.entries[res.ID]
		if !ok {
			continue
		}
		if repo != "" && entry.Repo != repo {
			continue
		}
		matches = append(matches, ReviewMemoryMatch{
			Entry:           entry,
			Score:           res.Similarity,
			VectorScore:     res.VectorScore,
			BM25Score:       res.BM25Score,
			IsFalsePositive: entry.Outcome == ReviewOutcomeDismissedFalsePositive,
		})
	}
	m.stateMu.RUnlock()

	return matches, nil
}

// ReloadCount returns the number of full SQLite reloads performed by the backing index.
func (m *ReviewMemory) ReloadCount() int64 {
	if m == nil || m.vectorIndex == nil {
		return 0
	}
	return m.vectorIndex.ReloadCount()
}

func (m *ReviewMemory) syncIndexes(ctx context.Context) error {
	loadFn := func(ctx context.Context, db *sql.DB) ([]RawVectorEntry, error) {
		rows, err := db.QueryContext(ctx, `
			SELECT id, repo, pr_number, path, category, severity, summary, outcome, embedding, created_at, updated_at
			FROM review_memory_entries
		`)
		if err != nil {
			return nil, fmt.Errorf("query %s: %w", reviewMemoryTable, err)
		}
		defer rows.Close()

		entries := make(map[string]ReviewMemoryEntry)
		docs := make([]BM25Document, 0)
		rawVectors := make([]RawVectorEntry, 0)

		for rows.Next() {
			var entry ReviewMemoryEntry
			var outcomeStr string
			var embeddingBytes []byte
			var createdNano, updatedNano int64

			if err := rows.Scan(
				&entry.ID,
				&entry.Repo,
				&entry.PRNumber,
				&entry.Path,
				&entry.Category,
				&entry.Severity,
				&entry.Summary,
				&outcomeStr,
				&embeddingBytes,
				&createdNano,
				&updatedNano,
			); err != nil {
				return nil, fmt.Errorf("scan %s: %w", reviewMemoryTable, err)
			}

			entry.Outcome = ReviewOutcome(outcomeStr)
			entry.CreatedAt = time.Unix(0, createdNano).UTC()
			entry.UpdatedAt = time.Unix(0, updatedNano).UTC()
			entries[entry.ID] = entry

			docText := reviewEntryDocumentText(entry)
			meta := map[string]string{
				"repo":     entry.Repo,
				"file":     entry.Path,
				"category": entry.Category,
				"severity": entry.Severity,
				"outcome":  string(entry.Outcome),
			}

			docs = append(docs, BM25Document{
				ID:       entry.ID,
				Path:     entry.Path,
				Content:  docText,
				Metadata: meta,
			})

			var vec []float64
			if len(embeddingBytes) > 0 {
				if decoded, err := deserializeEmbedding(embeddingBytes); err == nil {
					vec = decoded
				}
			}
			rawVectors = append(rawVectors, RawVectorEntry{
				ID:        entry.ID,
				Content:   docText,
				Embedding: vec,
				Metadata:  meta,
			})
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate %s: %w", reviewMemoryTable, err)
		}

		// SyncSQLiteTable serializes loadFn under vectorIndex.mu.Lock(), so updating
		// entries and bm25Index here guarantees every waiting reader observes a consistent snapshot.
		m.stateMu.Lock()
		m.entries = entries
		m.stateMu.Unlock()
		m.bm25Index.Rebuild(docs)

		return rawVectors, nil
	}

	_, err := m.vectorIndex.SyncSQLiteTable(ctx, m.db, reviewMemoryTable, loadFn)
	return err
}

func reviewEntryDocumentText(entry ReviewMemoryEntry) string {
	var parts []string
	if entry.Path != "" {
		parts = append(parts, entry.Path)
	}
	if entry.Category != "" {
		parts = append(parts, entry.Category)
	}
	if entry.Severity != "" {
		parts = append(parts, entry.Severity)
	}
	if entry.Summary != "" {
		parts = append(parts, entry.Summary)
	}
	return strings.Join(parts, "\n")
}

func computeReviewMemoryID(entry ReviewMemoryEntry) string {
	key := fmt.Sprintf("%s|%d|%s|%s|%s", entry.Repo, entry.PRNumber, entry.Path, entry.Category, entry.Summary)
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf("rm-%x", sum[:12])
}
