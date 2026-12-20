package runledger

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
)

// AgentClaim is one durable workspace reservation. Resources are
// adapter-normalized workspace-relative identifiers; the ledger preserves
// them verbatim so the coordinator, not SQLite, owns path semantics.
type AgentClaim struct {
	ClaimID       string     `json:"claim_id"`
	RunID         string     `json:"run_id"`
	Scope         string     `json:"scope,omitempty"`
	Resource      string     `json:"resource"`
	AcquiredAt    time.Time  `json:"acquired_at"`
	ReleasedAt    *time.Time `json:"released_at,omitempty"`
	ReleaseReason string     `json:"release_reason,omitempty"`
}

// ClaimQuery selects durable workspace reservations.
type ClaimQuery struct {
	RunID           string `json:"run_id,omitempty"`
	IncludeReleased bool   `json:"include_released,omitempty"`
	Scope           string `json:"scope,omitempty"`
}

// ClaimJournal is an optional durable extension to Store. It intentionally
// remains separate from Store so existing callers and lightweight test doubles
// are not forced to implement claim persistence.
type ClaimJournal interface {
	AcquireClaims(ctx context.Context, runID string, resources []string) ([]AgentClaim, error)
	ReleaseClaims(ctx context.Context, runID string, resources []string, reason string) error
	ListClaims(ctx context.Context, query ClaimQuery) ([]AgentClaim, error)
}

// ScopedClaimJournal is an optional extension implemented by stores that
// isolate claim reservations by canonical workspace root.
type ScopedClaimJournal interface {
	ClaimJournal
	AcquireScopedClaims(ctx context.Context, runID, scope string, resources []string) ([]AgentClaim, error)
	ReleaseScopedClaims(ctx context.Context, runID, scope string, resources []string, reason string) error
}

var (
	_ ClaimJournal       = (*SQLiteStore)(nil)
	_ ScopedClaimJournal = (*SQLiteStore)(nil)
)

// AcquireClaims reserves a set of workspace resources atomically. The lock
// row is deliberately touched before reading active claims so the operation
// serializes across independent SQLite connections, including processes that
// open the same WAL database. Prefix overlap is treated as a conflict: a
// claim on "pkg" excludes a later claim on "pkg/tool" and vice versa.
func (s *SQLiteStore) AcquireClaims(ctx context.Context, runID string, resources []string) ([]AgentClaim, error) {
	return s.AcquireScopedClaims(ctx, runID, "", resources)
}

// AcquireScopedClaims reserves resources in a canonical workspace scope.
func (s *SQLiteStore) AcquireScopedClaims(ctx context.Context, runID, scope string, resources []string) ([]AgentClaim, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("runledger: claim journal is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, fmt.Errorf("runledger: claim run_id is required")
	}
	scope = canonicalClaimScope(scope)
	resources = cleanClaimResources(resources)
	if len(resources) == 0 {
		return nil, nil
	}
	scopedResources := make([]string, len(resources))
	for i, res := range resources {
		if scope != "" {
			scopedResources[i] = scopedClaimResource(scope, res)
		} else {
			scopedResources[i] = res
		}
	}

	tx, releaseWrite, err := s.beginWriteTx(ctx)
	if err != nil {
		return nil, fmt.Errorf("runledger: begin claim transaction: %w", err)
	}
	defer releaseWrite()
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE agent_claim_locks SET touched_at = ? WHERE lock_key = 'workspace'`, sqliteTimestamp(time.Now().UTC())); err != nil {
		return nil, fmt.Errorf("runledger: lock claims: %w", err)
	}

	now := time.Now().UTC()
	nowStr := sqliteTimestamp(now)
	if _, err := tx.ExecContext(ctx, `
		UPDATE agent_claims SET released_at = ?, release_reason = ?
		WHERE released_at IS NULL AND run_id != ? AND (
			EXISTS (SELECT 1 FROM agent_runs r WHERE r.run_id = agent_claims.run_id AND (r.status IN ('completed', 'failed', 'cancelled', 'canceled', 'timed_out', 'aborted') OR r.ended_at IS NOT NULL))
			OR (
				EXISTS (SELECT 1 FROM agent_run_attempts a WHERE a.run_id = agent_claims.run_id)
				AND NOT EXISTS (SELECT 1 FROM agent_run_attempts a WHERE a.run_id = agent_claims.run_id AND a.state = 'attached' AND a.lease_expires_at >= ?)
			)
		)`, nowStr, "stale expired/terminal run auto-reap", runID, nowStr); err != nil {
		return nil, fmt.Errorf("runledger: reap stale claims: %w", err)
	}

	active, err := listClaimsWith(ctx, tx, ClaimQuery{})
	if err != nil {
		return nil, err
	}
	byResource := make(map[string]AgentClaim, len(active))
	for _, claim := range active {
		storedKey := claim.Resource
		if claim.Scope != "" {
			storedKey = scopedClaimResource(claim.Scope, claim.Resource)
		}
		byResource[storedKey] = claim
	}
	for _, storedRes := range scopedResources {
		for storedActive, claim := range byResource {
			if !claimResourcesOverlap(storedRes, storedActive) {
				continue
			}
			if claim.RunID != runID {
				_, rawRes := splitScopedClaimResource(storedRes)
				return nil, fmt.Errorf("runledger: workspace claim conflict: %q is held by run %s", rawRes, claim.RunID)
			}
		}
	}

	result := make([]AgentClaim, 0, len(scopedResources))
	for i, storedRes := range scopedResources {
		if existing, ok := byResource[storedRes]; ok && existing.RunID == runID {
			result = append(result, existing)
			continue
		}
		claim := AgentClaim{
			ClaimID:    "claim_" + ulid.Make().String(),
			RunID:      runID,
			Scope:      scope,
			Resource:   resources[i],
			AcquiredAt: now,
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_claims (claim_id, run_id, resource, acquired_at)
			VALUES (?, ?, ?, ?)
		`, claim.ClaimID, claim.RunID, storedRes, sqliteTimestamp(claim.AcquiredAt)); err != nil {
			return nil, fmt.Errorf("runledger: insert claim: %w", err)
		}
		result = append(result, claim)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("runledger: commit claims: %w", err)
	}
	return result, nil
}

// ReleaseClaims releases exact resources owned by runID. An empty resource
// list releases every active claim held by the run, which is useful at a
// terminal lifecycle boundary.
func (s *SQLiteStore) ReleaseClaims(ctx context.Context, runID string, resources []string, reason string) error {
	return s.ReleaseScopedClaims(ctx, runID, "", resources, reason)
}

// ReleaseScopedClaims releases claims from one workspace scope.
func (s *SQLiteStore) ReleaseScopedClaims(ctx context.Context, runID, scope string, resources []string, reason string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("runledger: claim journal is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return fmt.Errorf("runledger: claim run_id is required")
	}
	scope = canonicalClaimScope(scope)
	resources = cleanClaimResources(resources)
	if scope != "" && len(resources) > 0 {
		scoped := make([]string, len(resources))
		for i, res := range resources {
			scoped[i] = scopedClaimResource(scope, res)
		}
		resources = scoped
	}

	tx, releaseWrite, err := s.beginWriteTx(ctx)
	if err != nil {
		return fmt.Errorf("runledger: begin release transaction: %w", err)
	}
	defer releaseWrite()
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE agent_claim_locks SET touched_at = ? WHERE lock_key = 'workspace'`, sqliteTimestamp(time.Now().UTC())); err != nil {
		return fmt.Errorf("runledger: lock claims: %w", err)
	}

	query := `UPDATE agent_claims SET released_at = ?, release_reason = ? WHERE run_id = ? AND released_at IS NULL`
	args := []any{sqliteTimestamp(time.Now().UTC()), strings.TrimSpace(reason), runID}
	if len(resources) > 0 {
		placeholders := make([]string, len(resources))
		for i, resource := range resources {
			placeholders[i] = "?"
			args = append(args, resource)
		}
		query += " AND resource IN (" + strings.Join(placeholders, ",") + ")"
	} else if scope != "" {
		escaper := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
		pattern := escaper.Replace(claimScopePrefix+scope) + "\x00%"
		query += ` AND resource LIKE ? ESCAPE '\'`
		args = append(args, pattern)
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("runledger: release claims: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("runledger: commit release claims: %w", err)
	}
	return nil
}

// ListClaims returns claims in acquisition order.
func (s *SQLiteStore) ListClaims(ctx context.Context, query ClaimQuery) ([]AgentClaim, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("runledger: claim journal is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return listClaimsWith(ctx, s.db, query)
}

type claimQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func listClaimsWith(ctx context.Context, queryer claimQueryer, query ClaimQuery) ([]AgentClaim, error) {
	clauses := []string{"1 = 1"}
	args := []any{}
	if runID := strings.TrimSpace(query.RunID); runID != "" {
		clauses = append(clauses, "run_id = ?")
		args = append(args, runID)
	}
	if !query.IncludeReleased {
		clauses = append(clauses, "released_at IS NULL")
	}
	filterScope := canonicalClaimScope(query.Scope)
	if filterScope != "" {
		clauses = append(clauses, "resource LIKE ? ESCAPE '\\'")
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(claimScopePrefix + filterScope + "\x00")
		args = append(args, escaped+"%")
	}
	rows, err := queryer.QueryContext(ctx, `
		SELECT claim_id, run_id, resource, acquired_at, released_at, release_reason
		FROM agent_claims
		WHERE `+strings.Join(clauses, " AND ")+`
		ORDER BY acquired_at ASC, claim_id ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("runledger: list claims: %w", err)
	}
	defer rows.Close()

	claims := []AgentClaim{}
	for rows.Next() {
		var (
			claim       AgentClaim
			acquiredRaw string
			releasedRaw sql.NullString
			reason      sql.NullString
		)
		if err := rows.Scan(&claim.ClaimID, &claim.RunID, &claim.Resource, &acquiredRaw, &releasedRaw, &reason); err != nil {
			return nil, fmt.Errorf("runledger: scan claim: %w", err)
		}
		claim.AcquiredAt = parseSQLiteTimestamp(acquiredRaw)
		if releasedRaw.Valid && strings.TrimSpace(releasedRaw.String) != "" {
			releasedAt := parseSQLiteTimestamp(releasedRaw.String)
			claim.ReleasedAt = &releasedAt
		}
		claim.ReleaseReason = reason.String
		claim.Scope, claim.Resource = splitScopedClaimResource(claim.Resource)
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("runledger: iterate claims: %w", err)
	}
	return claims, nil
}

const claimScopePrefix = "@scope:"

func canonicalClaimScope(scope string) string {
	trimmed := strings.TrimSpace(scope)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		abs = filepath.Clean(trimmed)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func scopedClaimResource(scope, resource string) string {
	return claimScopePrefix + scope + "\x00" + strings.TrimSpace(resource)
}

func splitScopedClaimResource(stored string) (scope, resource string) {
	if !strings.HasPrefix(stored, claimScopePrefix) {
		return "", stored
	}
	rest := strings.TrimPrefix(stored, claimScopePrefix)
	idx := strings.IndexByte(rest, '\x00')
	if idx < 0 {
		return "", stored
	}
	return rest[:idx], rest[idx+1:]
}

func cleanClaimResources(resources []string) []string {
	seen := make(map[string]struct{}, len(resources))
	out := make([]string, 0, len(resources))
	for _, resource := range resources {
		resource = strings.TrimSpace(resource)
		if resource == "" {
			continue
		}
		if _, ok := seen[resource]; ok {
			continue
		}
		seen[resource] = struct{}{}
		out = append(out, resource)
	}
	sort.Strings(out)
	return out
}

func claimResourcesOverlap(left, right string) bool {
	leftScope, leftRes := splitScopedClaimResource(left)
	rightScope, rightRes := splitScopedClaimResource(right)
	if leftScope != rightScope {
		return false
	}
	left = strings.Trim(strings.TrimSpace(leftRes), "/")
	right = strings.Trim(strings.TrimSpace(rightRes), "/")
	if left == "." || right == "." {
		return true
	}
	if left == "" || right == "" {
		return left == right
	}
	return left == right || strings.HasPrefix(left, right+"/") || strings.HasPrefix(right, left+"/")
}
