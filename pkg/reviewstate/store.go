package reviewstate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	FindingStatusOpen      = "open"
	FindingStatusResolved  = "resolved"
	FindingStatusDismissed = "dismissed"
)

var (
	// ErrNotFound is returned when a requested review record or finding does not exist.
	ErrNotFound = errors.New("reviewstate: not found")
	// ErrInvalidStatus is returned when a finding status is not open, resolved, or dismissed.
	ErrInvalidStatus = errors.New("reviewstate: invalid finding status")
)

const (
	sqliteBusyTimeout = 5 * time.Second
	sqliteWALRetries  = 8
)

// ReviewRecord stores the persisted metadata and outcome of one PR or branch review.
type ReviewRecord struct {
	ID                 string    `json:"id"`
	Repository         string    `json:"repository"`
	Forge              string    `json:"forge"`
	PRNumber           int       `json:"pr_number"`
	BaseSHA            string    `json:"base_sha"`
	HeadSHA            string    `json:"head_sha"`
	PreviousHeadSHA    string    `json:"previous_head_sha"`
	Incremental        bool      `json:"incremental"`
	Depth              string    `json:"depth"`
	Model              string    `json:"model"`
	Verdict            string    `json:"verdict"`
	ConfidenceScore    float64   `json:"confidence_score"`
	Summary            string    `json:"summary"`
	VerificationStatus string    `json:"verification_status"`
	EvidenceDigest     string    `json:"evidence_digest"`
	TokensUsed         int       `json:"tokens_used"`
	CostUSD            float64   `json:"cost_usd"`
	DurationMS         int64     `json:"duration_ms"`
	CreatedAt          time.Time `json:"created_at"`
}

// Finding represents one persisted review finding linked to a review and PR.
type Finding struct {
	ID            string    `json:"id"`
	ReviewID      string    `json:"review_id"`
	Repository    string    `json:"repository"`
	PRNumber      int       `json:"pr_number"`
	Fingerprint   string    `json:"fingerprint"`
	Path          string    `json:"path"`
	Line          int       `json:"line"`
	Severity      string    `json:"severity"`
	Category      string    `json:"category"`
	Title         string    `json:"title"`
	Body          string    `json:"body"`
	Status        string    `json:"status"`
	ResolvedInSHA string    `json:"resolved_in_sha"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// ReviewFilter scopes ListReviews queries. Zero-valued fields are ignored.
type ReviewFilter struct {
	Repository  string
	Forge       string
	PRNumber    int
	Verdict     string
	Incremental *bool
	Since       time.Time
	Limit       int
	Offset      int
}

// FindingFilter scopes ListFindings queries. Zero-valued fields are ignored.
type FindingFilter struct {
	ReviewID    string
	Repository  string
	PRNumber    int
	Status      string
	Severity    string
	Category    string
	Fingerprint string
	Path        string
	Limit       int
	Offset      int
}

// ReviewStats aggregates review volume, approval rate, spend, latency, and open findings.
type ReviewStats struct {
	TotalReviews           int            `json:"total_reviews"`
	ApprovedReviews        int            `json:"approved_reviews"`
	ApprovalRate           float64        `json:"approval_rate"`
	IncrementalReviews     int            `json:"incremental_reviews"`
	TotalTokens            int64          `json:"total_tokens"`
	TotalCostUSD           float64        `json:"total_cost_usd"`
	AvgDurationMS          float64        `json:"avg_duration_ms"`
	OpenFindings           int            `json:"open_findings"`
	OpenFindingsBySeverity map[string]int `json:"open_findings_by_severity"`
}

// Store persists PR review records and findings in SQLite.
type Store struct {
	db     *sql.DB
	ownsDB bool
}

const schemaDDL = `
CREATE TABLE IF NOT EXISTS review_records (
	id TEXT PRIMARY KEY,
	repository TEXT NOT NULL,
	forge TEXT NOT NULL DEFAULT '',
	pr_number INTEGER NOT NULL DEFAULT 0,
	base_sha TEXT NOT NULL DEFAULT '',
	head_sha TEXT NOT NULL DEFAULT '',
	previous_head_sha TEXT NOT NULL DEFAULT '',
	incremental INTEGER NOT NULL DEFAULT 0,
	depth TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	verdict TEXT NOT NULL DEFAULT '',
	confidence_score REAL NOT NULL DEFAULT 0,
	summary TEXT NOT NULL DEFAULT '',
	verification_status TEXT NOT NULL DEFAULT '',
	evidence_digest TEXT NOT NULL DEFAULT '',
	tokens_used INTEGER NOT NULL DEFAULT 0,
	cost_usd REAL NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS review_findings (
	id TEXT PRIMARY KEY,
	review_id TEXT NOT NULL REFERENCES review_records(id) ON DELETE CASCADE,
	repository TEXT NOT NULL,
	pr_number INTEGER NOT NULL DEFAULT 0,
	fingerprint TEXT NOT NULL,
	path TEXT NOT NULL DEFAULT '',
	line INTEGER NOT NULL DEFAULT 0,
	severity TEXT NOT NULL DEFAULT '',
	category TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'open' CHECK(status IN ('open', 'resolved', 'dismissed')),
	resolved_in_sha TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_review_records_repo_pr_created
	ON review_records(repository, pr_number, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_review_records_created
	ON review_records(created_at DESC);

CREATE INDEX IF NOT EXISTS idx_review_findings_review_id
	ON review_findings(review_id);

CREATE INDEX IF NOT EXISTS idx_review_findings_repo_pr_status
	ON review_findings(repository, pr_number, status);

CREATE INDEX IF NOT EXISTS idx_review_findings_fingerprint
	ON review_findings(fingerprint);
`

// NewStore wraps an existing SQLite *sql.DB and ensures the reviewstate tables exist.
// Calling Close on a Store created by NewStore does not close the caller-owned *sql.DB.
func NewStore(db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("reviewstate: database connection is required")
	}
	if _, err := db.Exec(schemaDDL); err != nil {
		return nil, fmt.Errorf("reviewstate: initialize schema: %w", err)
	}
	return &Store{db: db, ownsDB: false}, nil
}

// Open opens a dedicated SQLite database at dbPath with WAL mode, immediate
// transaction locking, and 0600 file permissions for on-disk files.
func Open(dbPath string) (*Store, error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		return nil, fmt.Errorf("reviewstate: database path is required")
	}

	filePath, onDisk := sqliteFilePathFromDSN(dbPath)
	if onDisk {
		if dir := filepath.Dir(filePath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("reviewstate: create database directory: %w", err)
			}
		}
		if err := ensurePrivateSQLiteFile(filePath); err != nil {
			return nil, fmt.Errorf("reviewstate: prepare database file: %w", err)
		}
	}

	pragmas := fmt.Sprintf("_pragma=busy_timeout(%d)&_pragma=foreign_keys(1)&_txlock=immediate", sqliteBusyTimeout.Milliseconds())
	dsn := dbPath
	if strings.Contains(dsn, "?") {
		dsn += "&" + pragmas
	} else {
		dsn += "?" + pragmas
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("reviewstate: open sqlite database: %w", err)
	}

	if onDisk {
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(5)
	} else {
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	}
	db.SetConnMaxLifetime(0)

	if err := enableWAL(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("reviewstate: enable WAL mode: %w", err)
	}

	store, err := NewStore(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	store.ownsDB = true
	return store, nil
}

// DB returns the underlying database connection, or nil for a nil Store.
func (s *Store) DB() *sql.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// Close closes the underlying database connection if owned by the Store.
func (s *Store) Close() error {
	if s == nil || s.db == nil || !s.ownsDB {
		return nil
	}
	return s.db.Close()
}

// FindingFingerprint returns a deterministic SHA-256 hex prefix for a finding's
// normalized path, category, and title so identical findings deduplicate across pushes.
func FindingFingerprint(path, category, title string) string {
	normPath := normalizePath(path)
	normCategory := strings.ToLower(strings.TrimSpace(category))
	normTitle := normalizeWhitespace(strings.ToLower(title))

	h := sha256.New()
	writeLengthPrefixed(h, normPath)
	writeLengthPrefixed(h, normCategory)
	writeLengthPrefixed(h, normTitle)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// SaveReview persists a review and its finding updates atomically.
func (s *Store) SaveReview(ctx context.Context, rec ReviewRecord, findings []Finding, transitions ...FindingTransition) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("reviewstate: store is not initialized")
	}
	rec.Repository = strings.TrimSpace(rec.Repository)
	if rec.Repository == "" {
		return fmt.Errorf("reviewstate: save review: repository is required")
	}
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = uuid.NewString()
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	} else {
		rec.CreatedAt = rec.CreatedAt.UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("reviewstate: begin save review transaction: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO review_records (
			id, repository, forge, pr_number, base_sha, head_sha, previous_head_sha,
			incremental, depth, model, verdict, confidence_score, summary,
			verification_status, evidence_digest, tokens_used, cost_usd, duration_ms, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			repository = excluded.repository,
			forge = excluded.forge,
			pr_number = excluded.pr_number,
			base_sha = excluded.base_sha,
			head_sha = excluded.head_sha,
			previous_head_sha = excluded.previous_head_sha,
			incremental = excluded.incremental,
			depth = excluded.depth,
			model = excluded.model,
			verdict = excluded.verdict,
			confidence_score = excluded.confidence_score,
			summary = excluded.summary,
			verification_status = excluded.verification_status,
			evidence_digest = excluded.evidence_digest,
			tokens_used = excluded.tokens_used,
			cost_usd = excluded.cost_usd,
			duration_ms = excluded.duration_ms,
			created_at = excluded.created_at
	`,
		rec.ID,
		rec.Repository,
		strings.TrimSpace(rec.Forge),
		rec.PRNumber,
		strings.TrimSpace(rec.BaseSHA),
		strings.TrimSpace(rec.HeadSHA),
		strings.TrimSpace(rec.PreviousHeadSHA),
		boolToInt(rec.Incremental),
		strings.TrimSpace(rec.Depth),
		strings.TrimSpace(rec.Model),
		strings.TrimSpace(rec.Verdict),
		rec.ConfidenceScore,
		rec.Summary,
		strings.TrimSpace(rec.VerificationStatus),
		strings.TrimSpace(rec.EvidenceDigest),
		rec.TokensUsed,
		rec.CostUSD,
		rec.DurationMS,
		formatTimestamp(rec.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("reviewstate: insert review record %q: %w", rec.ID, err)
	}

	for i := range findings {
		f := findings[i]
		if repository := strings.TrimSpace(f.Repository); repository != "" && repository != rec.Repository {
			return fmt.Errorf("reviewstate: finding %q repository %q does not match review repository %q", f.ID, repository, rec.Repository)
		}
		if f.PRNumber != 0 && f.PRNumber != rec.PRNumber {
			return fmt.Errorf("reviewstate: finding %q PR number %d does not match review PR number %d", f.ID, f.PRNumber, rec.PRNumber)
		}
		if repository := strings.TrimSpace(f.Repository); repository != "" && repository != rec.Repository {
			return fmt.Errorf("reviewstate: finding %q repository %q does not match review repository %q", f.ID, repository, rec.Repository)
		}
		if f.PRNumber != 0 && f.PRNumber != rec.PRNumber {
			return fmt.Errorf("reviewstate: finding %q PR number %d does not match review PR number %d", f.ID, f.PRNumber, rec.PRNumber)
		}
		if strings.TrimSpace(f.ID) == "" {
			f.ID = uuid.NewString()
		}
		f.ReviewID = rec.ID
		if strings.TrimSpace(f.Repository) == "" {
			f.Repository = rec.Repository
		} else {
			f.Repository = strings.TrimSpace(f.Repository)
		}
		if f.PRNumber == 0 {
			f.PRNumber = rec.PRNumber
		}
		f.Path = normalizePath(f.Path)
		f.Category = strings.TrimSpace(f.Category)
		f.Title = strings.TrimSpace(f.Title)
		f.Severity = strings.TrimSpace(f.Severity)
		if strings.TrimSpace(f.Fingerprint) == "" {
			f.Fingerprint = FindingFingerprint(f.Path, f.Category, f.Title)
		} else {
			f.Fingerprint = strings.TrimSpace(f.Fingerprint)
		}
		status, err := normalizeFindingStatus(f.Status)
		if err != nil {
			return fmt.Errorf("reviewstate: finding %q: %w", f.ID, err)
		}
		f.Status = status
		if f.CreatedAt.IsZero() {
			f.CreatedAt = rec.CreatedAt
		} else {
			f.CreatedAt = f.CreatedAt.UTC()
		}
		if f.UpdatedAt.IsZero() {
			f.UpdatedAt = f.CreatedAt
		} else {
			f.UpdatedAt = f.UpdatedAt.UTC()
		}

		_, err = tx.ExecContext(ctx, `
			INSERT INTO review_findings (
				id, review_id, repository, pr_number, fingerprint, path, line,
				severity, category, title, body, status, resolved_in_sha, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				review_id = excluded.review_id,
				repository = excluded.repository,
				pr_number = excluded.pr_number,
				fingerprint = excluded.fingerprint,
				path = excluded.path,
				line = excluded.line,
				severity = excluded.severity,
				category = excluded.category,
				title = excluded.title,
				body = excluded.body,
				status = excluded.status,
				resolved_in_sha = excluded.resolved_in_sha,
				created_at = excluded.created_at,
				updated_at = excluded.updated_at
		`,
			f.ID,
			f.ReviewID,
			f.Repository,
			f.PRNumber,
			f.Fingerprint,
			f.Path,
			f.Line,
			f.Severity,
			f.Category,
			f.Title,
			f.Body,
			f.Status,
			strings.TrimSpace(f.ResolvedInSHA),
			formatTimestamp(f.CreatedAt),
			formatTimestamp(f.UpdatedAt),
		)
		if err != nil {
			return fmt.Errorf("reviewstate: insert finding %q: %w", f.ID, err)
		}
	}

	for _, transition := range transitions {
		status, err := validateFindingStatus(transition.NewStatus)
		if err != nil {
			return fmt.Errorf("reviewstate: transition finding %q: %w", transition.FindingID, err)
		}
		res, err := tx.ExecContext(ctx, `UPDATE review_findings
			SET status = ?, resolved_in_sha = ?, updated_at = ?
			WHERE id = ? AND repository = ? AND pr_number = ? AND status = ?`,
			status, transition.ResolvedInSHA, formatTimestamp(rec.CreatedAt), transition.FindingID,
			rec.Repository, rec.PRNumber, transition.OldStatus)
		if err != nil {
			return fmt.Errorf("reviewstate: transition finding %q: %w", transition.FindingID, err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("reviewstate: count rows affected transitioning finding %q: %w", transition.FindingID, err)
		}
		if affected == 0 {
			return fmt.Errorf("reviewstate: transition finding %q from %q to %q affected 0 rows", transition.FindingID, transition.OldStatus, status)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("reviewstate: commit save review %q: %w", rec.ID, err)
	}
	return nil
}

// GetReview fetches a review record by ID along with its findings.
func (s *Store) GetReview(ctx context.Context, id string) (*ReviewRecord, []Finding, error) {
	if s == nil || s.db == nil {
		return nil, nil, fmt.Errorf("reviewstate: store is not initialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil, ErrNotFound
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT id, repository, forge, pr_number, base_sha, head_sha, previous_head_sha,
		       incremental, depth, model, verdict, confidence_score, summary,
		       verification_status, evidence_digest, tokens_used, cost_usd, duration_ms, created_at
		FROM review_records
		WHERE id = ?
	`, id)
	rec, err := scanReviewRecord(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, fmt.Errorf("reviewstate: get review %q: %w", id, err)
	}

	findings, err := s.findingsForReview(ctx, rec.ID)
	if err != nil {
		return nil, nil, err
	}
	return &rec, findings, nil
}

// GetFinding fetches a single finding by ID.
func (s *Store) GetFinding(ctx context.Context, findingID string) (*Finding, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("reviewstate: store is not initialized")
	}
	findingID = strings.TrimSpace(findingID)
	if findingID == "" {
		return nil, ErrNotFound
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT id, review_id, repository, pr_number, fingerprint, path, line,
		       severity, category, title, body, status, resolved_in_sha, created_at, updated_at
		FROM review_findings
		WHERE id = ?
	`, findingID)
	finding, err := scanFinding(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("reviewstate: get finding %q: %w", findingID, err)
	}
	return &finding, nil
}

// LatestPRReview returns the most recent review record for a repository PR along with its findings.
func (s *Store) LatestPRReview(ctx context.Context, repo string, prNumber int) (*ReviewRecord, []Finding, error) {
	if s == nil || s.db == nil {
		return nil, nil, fmt.Errorf("reviewstate: store is not initialized")
	}
	repo = strings.TrimSpace(repo)
	if repo == "" || prNumber <= 0 {
		return nil, nil, ErrNotFound
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT id, repository, forge, pr_number, base_sha, head_sha, previous_head_sha,
		       incremental, depth, model, verdict, confidence_score, summary,
		       verification_status, evidence_digest, tokens_used, cost_usd, duration_ms, created_at
		FROM review_records
		WHERE repository = ? AND pr_number = ?
		ORDER BY created_at DESC, rowid DESC
		LIMIT 1
	`, repo, prNumber)
	rec, err := scanReviewRecord(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, fmt.Errorf("reviewstate: latest PR review %s#%d: %w", repo, prNumber, err)
	}

	findings, err := s.findingsForReview(ctx, rec.ID)
	if err != nil {
		return nil, nil, err
	}
	return &rec, findings, nil
}

// ListReviews returns review records matching filter ordered newest-first.
func (s *Store) ListReviews(ctx context.Context, filter ReviewFilter) ([]ReviewRecord, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("reviewstate: store is not initialized")
	}

	var conditions []string
	var args []any

	if repo := strings.TrimSpace(filter.Repository); repo != "" {
		conditions = append(conditions, "repository = ?")
		args = append(args, repo)
	}
	if forge := strings.TrimSpace(filter.Forge); forge != "" {
		conditions = append(conditions, "forge = ?")
		args = append(args, forge)
	}
	if filter.PRNumber > 0 {
		conditions = append(conditions, "pr_number = ?")
		args = append(args, filter.PRNumber)
	}
	if verdict := strings.TrimSpace(filter.Verdict); verdict != "" {
		conditions = append(conditions, "UPPER(verdict) = UPPER(?)")
		args = append(args, verdict)
	}
	if filter.Incremental != nil {
		conditions = append(conditions, "incremental = ?")
		args = append(args, boolToInt(*filter.Incremental))
	}
	if !filter.Since.IsZero() {
		conditions = append(conditions, "created_at >= ?")
		args = append(args, formatTimestamp(filter.Since.UTC()))
	}

	query := `
		SELECT id, repository, forge, pr_number, base_sha, head_sha, previous_head_sha,
		       incremental, depth, model, verdict, confidence_score, summary,
		       verification_status, evidence_digest, tokens_used, cost_usd, duration_ms, created_at
		FROM review_records
	`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY created_at DESC, rowid DESC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
		if filter.Offset > 0 {
			query += " OFFSET ?"
			args = append(args, filter.Offset)
		}
	} else if filter.Offset > 0 {
		query += " LIMIT -1 OFFSET ?"
		args = append(args, filter.Offset)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("reviewstate: list reviews: %w", err)
	}
	defer rows.Close()

	var records []ReviewRecord
	for rows.Next() {
		rec, err := scanReviewRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("reviewstate: scan review record: %w", err)
		}
		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewstate: iterate review records: %w", err)
	}
	return records, nil
}

// FindingCounts summarizes findings for the selected review IDs.
type FindingCounts struct {
	Open  int
	Total int
}

// CountFindingsByReview avoids fetching finding bodies for the history view.
// Reviews with no findings are represented by the zero value.
func (s *Store) CountFindingsByReview(ctx context.Context, reviews []ReviewRecord) (map[string]FindingCounts, error) {
	if len(reviews) == 0 {
		return nil, nil
	}
	args := make([]any, 1, len(reviews)+1)
	args[0] = FindingStatusOpen
	for _, review := range reviews {
		args = append(args, review.ID)
	}
	rows, err := s.db.QueryContext(ctx, `
 SELECT review_id,COUNT(*),COUNT(*) FILTER (WHERE status=?)
 FROM review_findings WHERE review_id IN (?`+strings.Repeat(",?", len(reviews)-1)+`)
 GROUP BY review_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("reviewstate: count findings: %w", err)
	}
	defer rows.Close()
	counts := make(map[string]FindingCounts, len(reviews))
	for rows.Next() {
		var id string
		var count FindingCounts
		if err := rows.Scan(&id, &count.Total, &count.Open); err != nil {
			return nil, fmt.Errorf("reviewstate: scan finding counts: %w", err)
		}
		counts[id] = count
	}
	return counts, rows.Err()
}

// ListFindings returns findings matching filter ordered newest-first.
func (s *Store) ListFindings(ctx context.Context, filter FindingFilter) ([]Finding, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("reviewstate: store is not initialized")
	}

	var conditions []string
	var args []any

	if reviewID := strings.TrimSpace(filter.ReviewID); reviewID != "" {
		conditions = append(conditions, "review_id = ?")
		args = append(args, reviewID)
	}
	if repo := strings.TrimSpace(filter.Repository); repo != "" {
		conditions = append(conditions, "repository = ?")
		args = append(args, repo)
	}
	if filter.PRNumber > 0 {
		conditions = append(conditions, "pr_number = ?")
		args = append(args, filter.PRNumber)
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		conditions = append(conditions, "LOWER(status) = LOWER(?)")
		args = append(args, status)
	}
	if severity := strings.TrimSpace(filter.Severity); severity != "" {
		conditions = append(conditions, "LOWER(severity) = LOWER(?)")
		args = append(args, severity)
	}
	if category := strings.TrimSpace(filter.Category); category != "" {
		conditions = append(conditions, "LOWER(category) = LOWER(?)")
		args = append(args, category)
	}
	if fp := strings.TrimSpace(filter.Fingerprint); fp != "" {
		conditions = append(conditions, "fingerprint = ?")
		args = append(args, fp)
	}
	if p := normalizePath(filter.Path); p != "" {
		conditions = append(conditions, "path = ?")
		args = append(args, p)
	}

	query := `
		SELECT id, review_id, repository, pr_number, fingerprint, path, line,
		       severity, category, title, body, status, resolved_in_sha, created_at, updated_at
		FROM review_findings
	`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY created_at DESC, id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
		if filter.Offset > 0 {
			query += " OFFSET ?"
			args = append(args, filter.Offset)
		}
	} else if filter.Offset > 0 {
		query += " LIMIT -1 OFFSET ?"
		args = append(args, filter.Offset)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("reviewstate: list findings: %w", err)
	}
	defer rows.Close()

	var findings []Finding
	for rows.Next() {
		f, err := scanFinding(rows)
		if err != nil {
			return nil, fmt.Errorf("reviewstate: scan finding: %w", err)
		}
		findings = append(findings, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewstate: iterate findings: %w", err)
	}
	return findings, nil
}

// UpdateFindingStatus transitions a finding's status and records resolved_in_sha and updated_at.
func (s *Store) UpdateFindingStatus(ctx context.Context, findingID, status, resolvedInSHA string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("reviewstate: store is not initialized")
	}
	findingID = strings.TrimSpace(findingID)
	if findingID == "" {
		return ErrNotFound
	}
	normalizedStatus, err := validateFindingStatus(status)
	if err != nil {
		return err
	}

	res, err := s.db.ExecContext(ctx, `
		UPDATE review_findings
		SET status = ?, resolved_in_sha = ?, updated_at = ?
		WHERE id = ?
	`, normalizedStatus, strings.TrimSpace(resolvedInSHA), formatTimestamp(time.Now().UTC()), findingID)
	if err != nil {
		return fmt.Errorf("reviewstate: update finding status %q: %w", findingID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("reviewstate: check updated finding %q: %w", findingID, err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// AggregateStats computes summary metrics across all persisted reviews and open findings.
func (s *Store) AggregateStats(ctx context.Context) (*ReviewStats, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("reviewstate: store is not initialized")
	}

	stats := &ReviewStats{
		OpenFindingsBySeverity: make(map[string]int),
	}

	var totalCost sql.NullFloat64
	var avgDuration sql.NullFloat64
	var totalTokens sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN UPPER(TRIM(verdict)) IN ('APPROVE', 'APPROVED') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN incremental != 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(tokens_used), 0),
			COALESCE(SUM(cost_usd), 0),
			COALESCE(AVG(duration_ms), 0)
		FROM review_records
	`).Scan(
		&stats.TotalReviews,
		&stats.ApprovedReviews,
		&stats.IncrementalReviews,
		&totalTokens,
		&totalCost,
		&avgDuration,
	)
	if err != nil {
		return nil, fmt.Errorf("reviewstate: aggregate review stats: %w", err)
	}
	stats.TotalTokens = totalTokens.Int64
	stats.TotalCostUSD = totalCost.Float64
	stats.AvgDurationMS = avgDuration.Float64
	if stats.TotalReviews > 0 {
		stats.ApprovalRate = float64(stats.ApprovedReviews) / float64(stats.TotalReviews)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT LOWER(TRIM(severity)), COUNT(*)
		FROM review_findings
		WHERE status = ?
		GROUP BY LOWER(TRIM(severity))
	`, FindingStatusOpen)
	if err != nil {
		return nil, fmt.Errorf("reviewstate: aggregate open findings by severity: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var severity string
		var count int
		if err := rows.Scan(&severity, &count); err != nil {
			return nil, fmt.Errorf("reviewstate: scan open finding count: %w", err)
		}
		if severity == "" {
			severity = "unknown"
		}
		stats.OpenFindingsBySeverity[severity] = count
		stats.OpenFindings += count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewstate: iterate open finding counts: %w", err)
	}

	return stats, nil
}

func (s *Store) findingsForReview(ctx context.Context, reviewID string) ([]Finding, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, review_id, repository, pr_number, fingerprint, path, line,
		       severity, category, title, body, status, resolved_in_sha, created_at, updated_at
		FROM review_findings
		WHERE review_id = ?
		ORDER BY created_at ASC, id ASC
	`, reviewID)
	if err != nil {
		return nil, fmt.Errorf("reviewstate: query findings for review %q: %w", reviewID, err)
	}
	defer rows.Close()

	var findings []Finding
	for rows.Next() {
		f, err := scanFinding(rows)
		if err != nil {
			return nil, fmt.Errorf("reviewstate: scan finding: %w", err)
		}
		findings = append(findings, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewstate: iterate findings for review %q: %w", reviewID, err)
	}
	return findings, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanReviewRecord(scanner rowScanner) (ReviewRecord, error) {
	var rec ReviewRecord
	var incremental int
	var createdAtStr string
	err := scanner.Scan(
		&rec.ID,
		&rec.Repository,
		&rec.Forge,
		&rec.PRNumber,
		&rec.BaseSHA,
		&rec.HeadSHA,
		&rec.PreviousHeadSHA,
		&incremental,
		&rec.Depth,
		&rec.Model,
		&rec.Verdict,
		&rec.ConfidenceScore,
		&rec.Summary,
		&rec.VerificationStatus,
		&rec.EvidenceDigest,
		&rec.TokensUsed,
		&rec.CostUSD,
		&rec.DurationMS,
		&createdAtStr,
	)
	if err != nil {
		return ReviewRecord{}, err
	}
	rec.Incremental = incremental != 0
	rec.CreatedAt, err = parseTimestamp(createdAtStr)
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("parse created_at %q: %w", createdAtStr, err)
	}
	return rec, nil
}

func scanFinding(scanner rowScanner) (Finding, error) {
	var f Finding
	var createdAtStr, updatedAtStr string
	err := scanner.Scan(
		&f.ID,
		&f.ReviewID,
		&f.Repository,
		&f.PRNumber,
		&f.Fingerprint,
		&f.Path,
		&f.Line,
		&f.Severity,
		&f.Category,
		&f.Title,
		&f.Body,
		&f.Status,
		&f.ResolvedInSHA,
		&createdAtStr,
		&updatedAtStr,
	)
	if err != nil {
		return Finding{}, err
	}
	f.CreatedAt, err = parseTimestamp(createdAtStr)
	if err != nil {
		return Finding{}, fmt.Errorf("parse finding created_at %q: %w", createdAtStr, err)
	}
	f.UpdatedAt, err = parseTimestamp(updatedAtStr)
	if err != nil {
		return Finding{}, fmt.Errorf("parse finding updated_at %q: %w", updatedAtStr, err)
	}
	return f, nil
}

func normalizeFindingStatus(status string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(status))
	if trimmed == "" {
		return FindingStatusOpen, nil
	}
	return validateFindingStatus(trimmed)
}

func validateFindingStatus(status string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case FindingStatusOpen:
		return FindingStatusOpen, nil
	case FindingStatusResolved:
		return FindingStatusResolved, nil
	case FindingStatusDismissed:
		return FindingStatusDismissed, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidStatus, status)
	}
}

func normalizePath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	path = filepath.ToSlash(path)
	path = strings.TrimPrefix(path, "./")
	return path
}

func normalizeWhitespace(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func writeLengthPrefixed(w interface{ Write([]byte) (int, error) }, value string) {
	_, _ = w.Write([]byte(strconv.Itoa(len(value))))
	_, _ = w.Write([]byte{':'})
	_, _ = w.Write([]byte(value))
}

const sqliteTimestampLayout = "2006-01-02T15:04:05.000000000Z"

func formatTimestamp(t time.Time) string {
	return t.UTC().Format(sqliteTimestampLayout)
}

func parseTimestamp(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func sqliteFilePathFromDSN(dsn string) (string, bool) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" || dsn == ":memory:" {
		return "", false
	}
	if strings.HasPrefix(dsn, "file:") {
		u, err := url.Parse(dsn)
		if err != nil || !strings.EqualFold(strings.TrimSpace(u.Scheme), "file") {
			return "", false
		}
		if strings.EqualFold(u.Query().Get("mode"), "memory") {
			return "", false
		}
		path := strings.TrimSpace(u.Path)
		if path == "" {
			path = strings.TrimSpace(u.Opaque)
		}
		if path == "" || path == ":memory:" {
			return "", false
		}
		return path, true
	}
	if strings.Contains(dsn, "://") {
		return "", false
	}
	if idx := strings.IndexByte(dsn, '?'); idx >= 0 {
		dsn = dsn[:idx]
	}
	if dsn == "" || dsn == ":memory:" {
		return "", false
	}
	return dsn, true
}

func ensurePrivateSQLiteFile(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("db path cannot be empty")
	}
	if info, err := os.Stat(path); err == nil {
		if info.Mode().IsRegular() && info.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(path, 0o600); err != nil {
				return fmt.Errorf("chmod db file: %w", err)
			}
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat db path: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil
		}
		return fmt.Errorf("create db file: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod db file: %w", err)
	}
	return f.Close()
}

type sqliteCodeError interface {
	error
	Code() int
}

func isSQLiteBusy(err error) bool {
	var codeErr sqliteCodeError
	if errors.As(err, &codeErr) {
		primary := codeErr.Code() & 0xff
		return primary == sqlite3.SQLITE_BUSY || primary == sqlite3.SQLITE_LOCKED
	}
	return false
}

func enableWAL(db *sql.DB) error {
	ctx, cancel := context.WithTimeout(context.Background(), sqliteBusyTimeout*time.Duration(sqliteWALRetries))
	defer cancel()

	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire sqlite connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", sqliteBusyTimeout.Milliseconds())); err != nil {
		return fmt.Errorf("set busy_timeout: %w", err)
	}

	delay := 10 * time.Millisecond
	var lastErr error
	for attempt := 1; attempt <= sqliteWALRetries; attempt++ {
		var mode string
		err := conn.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&mode)
		mode = strings.ToLower(strings.TrimSpace(mode))
		if err == nil && (mode == "wal" || mode == "memory") {
			return nil
		}
		if err != nil {
			lastErr = err
			if !isSQLiteBusy(err) {
				return err
			}
		} else {
			lastErr = fmt.Errorf("unexpected journal mode %q", mode)
		}
		if attempt == sqliteWALRetries {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if delay < 250*time.Millisecond {
			delay *= 2
		}
	}
	return fmt.Errorf("after %d attempts: %w", sqliteWALRetries, lastErr)
}
