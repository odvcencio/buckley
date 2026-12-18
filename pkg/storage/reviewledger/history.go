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
		// Preserve the stored evidence references and upload their bodies through Backfill's existing evidence path.
		evidenceRows, err := db.QueryContext(ctx, `SELECT DISTINCT content_sha256 FROM evidence_objects WHERE json_extract(metadata_json,'$.run_id')=? OR evidence_id IN (SELECT value FROM run_events,json_each(run_events.evidence_ids_json) WHERE run_events.run_id=?) ORDER BY content_sha256`, currentID, currentID)
		if err != nil {
			return err
		}
		for evidenceRows.Next() {
			var evidenceHash string
			if err := evidenceRows.Scan(&evidenceHash); err != nil {
				evidenceRows.Close()
				return err
			}
			record.Evidence = append(record.Evidence, evidenceHash)
		}
		err = evidenceRows.Err()
		evidenceRows.Close()
		if err != nil {
			return err
		}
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
