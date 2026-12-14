package evidence

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// objectSummarySelectColumns is the column list for Query listings. It
// deliberately omits encoding, inline_body, and blob_path so listing never
// scans stored bodies.
const objectSummarySelectColumns = "SELECT evidence_id, kind, media_type, content_sha256, byte_count, estimated_tokens, sensitivity, storage_kind, metadata_json, created_at FROM evidence_objects"

// Query lists ObjectSummary rows matching q. IDs, Kinds, Tree, and the
// SessionID/RunID/TaskID/Path/EntityID metadata associations are filtered
// in SQL; Since uses an indexed time comparison. Text is matched against
// each candidate's Metadata in Go. Listing never materializes blob contents.
func (s *SQLiteStore) Query(ctx context.Context, q Query) ([]ObjectSummary, error) {
	clauses := []string{"1 = 1"}
	args := []any{}

	if len(q.IDs) > 0 {
		placeholders := make([]string, len(q.IDs))
		for i, id := range q.IDs {
			placeholders[i] = "?"
			args = append(args, id)
		}
		clauses = append(clauses, fmt.Sprintf("evidence_id IN (%s)", strings.Join(placeholders, ",")))
	}

	if len(q.Kinds) > 0 {
		placeholders := make([]string, len(q.Kinds))
		for i, k := range q.Kinds {
			placeholders[i] = "?"
			args = append(args, string(k))
		}
		clauses = append(clauses, fmt.Sprintf("kind IN (%s)", strings.Join(placeholders, ",")))
	}

	if q.Tree != "" {
		clauses = append(clauses, "CASE WHEN json_valid(metadata_json) THEN json_extract(metadata_json, '$.tree') END = ?")
		args = append(args, q.Tree)
	}

	if q.SessionID != "" {
		clauses = append(clauses, "CASE WHEN json_valid(metadata_json) THEN json_extract(metadata_json, '$.session_id') END = ?")
		args = append(args, q.SessionID)
	}

	if q.RunID != "" {
		clauses = append(clauses, "CASE WHEN json_valid(metadata_json) THEN json_extract(metadata_json, '$.run_id') END = ?")
		args = append(args, q.RunID)
	}

	if q.TaskID != "" {
		clauses = append(clauses, "CASE WHEN json_valid(metadata_json) THEN json_extract(metadata_json, '$.task_id') END = ?")
		args = append(args, q.TaskID)
	}

	if q.Path != "" {
		clauses = append(clauses, "CASE WHEN json_valid(metadata_json) THEN json_extract(metadata_json, '$.path') END = ?")
		args = append(args, q.Path)
	}

	if q.EntityID != "" {
		clauses = append(clauses, "CASE WHEN json_valid(metadata_json) THEN json_extract(metadata_json, '$.entity_id') END = ?")
		args = append(args, q.EntityID)
	}

	if !q.Since.IsZero() {
		clauses = append(clauses, "created_at >= ?")
		args = append(args, sqliteTimestamp(q.Since))
	}

	query := objectSummarySelectColumns + " WHERE " + strings.Join(clauses, " AND ") + " ORDER BY created_at DESC"
	if q.Limit > 0 && q.Text == "" {
		query += " LIMIT ?"
		args = append(args, q.Limit)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("evidence: query objects: %w", err)
	}
	defer rows.Close()

	textLower := strings.ToLower(q.Text)

	var results []ObjectSummary
	for rows.Next() {
		summary, err := scanObjectSummaryRows(rows)
		if err != nil {
			return nil, err
		}
		if !matchesAssociations(summary, q, textLower) {
			continue
		}
		results = append(results, summary)
		if q.Limit > 0 && len(results) >= q.Limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("evidence: iterate objects: %w", err)
	}
	return results, nil
}

func matchesAssociations(summary ObjectSummary, q Query, textLower string) bool {
	if q.SessionID != "" && metaString(summary.Metadata, MetaSessionID) != q.SessionID {
		return false
	}
	if q.RunID != "" && metaString(summary.Metadata, MetaRunID) != q.RunID {
		return false
	}
	if q.TaskID != "" && metaString(summary.Metadata, MetaTaskID) != q.TaskID {
		return false
	}
	if q.Path != "" && metaString(summary.Metadata, MetaPath) != q.Path {
		return false
	}
	if q.EntityID != "" && metaString(summary.Metadata, MetaEntityID) != q.EntityID {
		return false
	}
	if q.Text != "" && !metadataContainsText(summary.Metadata, textLower) {
		return false
	}
	return true
}

func metaString(metadata map[string]any, key string) string {
	if metadata == nil {
		return ""
	}
	v, ok := metadata[key]
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

func metadataContainsText(metadata map[string]any, textLower string) bool {
	for _, v := range metadata {
		s, ok := v.(string)
		if ok && strings.Contains(strings.ToLower(s), textLower) {
			return true
		}
	}
	return false
}

// scanObjectSummaryRows scans one row from a *sql.Rows result set produced
// by a query built on objectSummarySelectColumns directly into an
// ObjectSummary. encoding, inline_body, and blob_path are not selected, so
// summaries never carry stored bodies.
func scanObjectSummaryRows(rows *sql.Rows) (ObjectSummary, error) {
	var (
		summary         ObjectSummary
		kind            string
		mediaType       sql.NullString
		sensitivity     string
		storageKind     string
		metadataJSON    sql.NullString
		estimatedTokens sql.NullInt64
		createdAtRaw    string
	)
	if err := rows.Scan(&summary.ID, &kind, &mediaType, &summary.ContentSHA256, &summary.ByteCount,
		&estimatedTokens, &sensitivity, &storageKind, &metadataJSON, &createdAtRaw); err != nil {
		return ObjectSummary{}, fmt.Errorf("evidence: scan object summary row: %w", err)
	}

	summary.Kind = Kind(kind)
	summary.MediaType = mediaType.String
	summary.EstimatedTokens = int(estimatedTokens.Int64)
	summary.Sensitivity = Sensitivity(sensitivity)
	summary.Storage = Storage(storageKind)
	summary.CreatedAt = parseSQLiteTimestamp(createdAtRaw)

	metadata, err := unmarshalMetadata(metadataJSON.String)
	if err != nil {
		return ObjectSummary{}, fmt.Errorf("evidence: unmarshal metadata for %s: %w", summary.ID, err)
	}
	summary.Metadata = metadata

	return summary, nil
}
