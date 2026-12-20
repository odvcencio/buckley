package reviewledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/orchestrator"
)

// Old code-mode runs have evidence and execution state but no saved merge
// verdict or reliable repository identity. Preserve the facts without guessing.
func (l *Ledger) backfillReviewRuns(ctx context.Context, filename string) (int, error) {
	if _, err := os.Stat(filename); os.IsNotExist(err) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	absolute, err := filepath.Abs(filename)
	if err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro"}).String())
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var exists int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='agent_runs'`).Scan(&exists); err != nil {
		return 0, err
	}
	if exists == 0 {
		return 0, nil
	}
	// Resolve evidence references before opening the history cursor. SQLite
	// cannot safely service nested queries while that cursor is being scanned.
	runRows, err := db.QueryContext(ctx, `SELECT run_id FROM agent_runs WHERE backend='review-code-mode' AND ended_at IS NOT NULL ORDER BY run_id`)
	if err != nil {
		return 0, err
	}
	var runIDs []string
	for runRows.Next() {
		var id string
		if err := runRows.Scan(&id); err != nil {
			runRows.Close()
			return 0, err
		}
		runIDs = append(runIDs, id)
	}
	if err := runRows.Err(); err != nil {
		runRows.Close()
		return 0, err
	}
	runRows.Close()
	evidenceByRun := make(map[string][]string, len(runIDs))
	for offset := 0; offset < len(runIDs); offset += 400 {
		end := offset + 400
		if end > len(runIDs) {
			end = len(runIDs)
		}
		batch := runIDs[offset:end]
		placeholders := make([]string, len(batch))
		args := make([]any, len(batch)*2)
		for i, id := range batch {
			placeholders[i] = "?"
			args[i], args[i+len(batch)] = id, id
		}
		query := `SELECT DISTINCT run_id, content_sha256 FROM (
 SELECT json_extract(metadata_json,'$.run_id') AS run_id, content_sha256 FROM evidence_objects WHERE json_extract(metadata_json,'$.run_id') IN (` + strings.Join(placeholders, ",") + `)
 UNION
 SELECT re.run_id, eo.content_sha256 FROM run_events re JOIN json_each(re.evidence_ids_json) j JOIN evidence_objects eo ON eo.evidence_id=j.value WHERE re.run_id IN (` + strings.Join(placeholders, ",") + `)
) ORDER BY run_id, content_sha256`
		evidenceRows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return 0, err
		}
		for evidenceRows.Next() {
			var id, hash string
			if err := evidenceRows.Scan(&id, &hash); err != nil {
				evidenceRows.Close()
				return 0, err
			}
			evidenceByRun[id] = append(evidenceByRun[id], hash)
		}
		err = evidenceRows.Err()
		evidenceRows.Close()
		if err != nil {
			return 0, err
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT ar.run_id, coalesce(ar.model_id,''), ar.started_at, ar.ended_at,
 json_object('run_id',ar.run_id,'session_id',ar.session_id,'task_id',ar.task_id,'agent_id',ar.agent_id,'model_id',ar.model_id,'provider_id',ar.provider_id,'backend',ar.backend,'status',ar.status,'started_at',ar.started_at,'ended_at',ar.ended_at,'outcome_json',ar.outcome_json),
 CASE WHEN re.run_id IS NULL THEN NULL ELSE json_object('event_id',re.event_id,'sequence',re.sequence,'event_type',re.event_type,'timestamp',re.timestamp,'payload_json',re.payload_json,'evidence_ids_json',re.evidence_ids_json,'receipt_ids_json',re.receipt_ids_json) END
 FROM agent_runs ar LEFT JOIN run_events re ON re.run_id=ar.run_id
 WHERE ar.backend='review-code-mode' AND ar.ended_at IS NOT NULL
 ORDER BY ar.started_at, ar.run_id, re.sequence, re.event_id`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	var currentID string
	var currentModel string
	var currentStart time.Time
	var currentEnd sql.NullTime
	history := struct {
		Run    json.RawMessage   `json:"run"`
		Events []json.RawMessage `json:"events"`
	}{}
	flush := func() error {
		if history.Run == nil {
			return nil
		}
		data, err := json.Marshal(history)
		if err != nil {
			return err
		}
		hash := Hash(data)
		if err := l.uploadVerifiedBlob(ctx, hash, data); err != nil {
			return err
		}
		record := orchestrator.ReviewRecord{SchemaVersion: 1, ReviewID: "legacy-" + currentID, Repository: "local/legacy-review", Ref: "unknown", Model: currentModel, StartedAt: currentStart.UTC(), EndedAt: currentEnd.Time.UTC(), Verdict: "UNKNOWN", Findings: json.RawMessage("[]"), Verification: []orchestrator.ReviewVerification{}, Evidence: []string{hash}, Error: "Historical code-mode record: repository revisions and final verdict were not stored."}
		if !currentEnd.Valid {
			record.EndedAt = record.StartedAt
			record.Error += " End time unknown; start time is used as the lower bound."
		}
		// Preserve stored references in the same sorted, deduplicated order.
		record.Evidence = append(record.Evidence, evidenceByRun[currentID]...)
		key, err := ManifestKey(record)
		if err != nil {
			return err
		}
		body, err := json.Marshal(record)
		if err != nil {
			return err
		}
		err = l.objects.Create(ctx, l.key(key), body, "application/json")
		if errors.Is(err, ErrExists) {
			existing, readErr := l.objects.Read(ctx, l.key(key))
			if readErr != nil {
				return readErr
			}
			if string(existing) != string(body) {
				return fmt.Errorf("immutable historical record conflict: %s", currentID)
			}
			err = nil
		}
		if err != nil {
			return err
		}
		count++
		return nil
	}
	for rows.Next() {
		var id, modelID, raw string
		var start time.Time
		var end sql.NullTime
		var event sql.NullString
		if err := rows.Scan(&id, &modelID, &start, &end, &raw, &event); err != nil {
			return count, err
		}
		if history.Run == nil || currentID != id {
			if err := flush(); err != nil {
				return count, err
			}
			currentID, currentModel, currentStart, currentEnd = id, modelID, start, end
			history.Run = json.RawMessage(raw)
			history.Events = []json.RawMessage{}
		}
		if event.Valid {
			history.Events = append(history.Events, json.RawMessage(event.String))
		}
	}
	if err := rows.Err(); err != nil {
		return count, err
	}
	if err := flush(); err != nil {
		return count, err
	}
	return count, nil
}
