package reviewledger

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func TestBackfillReviewRuns_BatchedEvidenceAndCanceledList(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", filename)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
CREATE TABLE agent_runs(run_id TEXT,session_id TEXT,task_id TEXT,agent_id TEXT,model_id TEXT,provider_id TEXT,backend TEXT,status TEXT,started_at TIMESTAMP,ended_at TIMESTAMP,outcome_json TEXT);
CREATE TABLE run_events(event_id TEXT,run_id TEXT,sequence INTEGER,event_type TEXT,timestamp TEXT,payload_json TEXT,evidence_ids_json TEXT,receipt_ids_json TEXT);
CREATE TABLE evidence_objects(content_sha256 TEXT,metadata_json TEXT,evidence_id TEXT);
INSERT INTO agent_runs(run_id,backend,started_at,ended_at) VALUES
 ('run-a','review-code-mode','2026-10-10 00:00:00','2026-10-10 00:01:00'),
 ('run-b','review-code-mode','2026-10-10 00:02:00','2026-10-10 00:03:00');`)
	if err != nil {
		t.Fatal(err)
	}
	hashes := map[string]string{"a": Hash([]byte("evidence-a")), "b": Hash([]byte("evidence-b")), "c": Hash([]byte("evidence-c"))}
	for label, runID := range map[string]string{"a": "run-a", "b": "run-b"} {
		if _, err := db.Exec(`INSERT INTO evidence_objects(content_sha256,metadata_json,evidence_id) VALUES (?, ?, ?)`, hashes[label], `{"run_id":"`+runID+`"}`, "metadata-"+label); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO evidence_objects(content_sha256,metadata_json,evidence_id) VALUES (?, ?, ?)`, hashes["c"], `{}`, "event-c"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO run_events(event_id,run_id,sequence,evidence_ids_json) VALUES ('event-a','run-a',1,?),('event-b','run-b',1,?)`, `["metadata-a","event-c"]`, `["event-c"]`); err != nil {
		t.Fatal(err)
	}
	objects := &fakeObjects{data: map[string][]byte{}}
	ledger := New(objects, "bucket", "", t.TempDir())
	if n, err := ledger.backfillReviewRuns(t.Context(), filename); err != nil || n != 2 {
		t.Fatalf("records %d, err %v", n, err)
	}
	for id, want := range map[string][]string{"run-a": {hashes["a"], hashes["c"]}, "run-b": {hashes["b"], hashes["c"]}} {
		sort.Strings(want)
		record, err := ledger.Show(t.Context(), "legacy-"+id)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(record.Evidence[1:], want) {
			t.Fatalf("%s evidence %v, want %v", id, record.Evidence[1:], want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ledger.List(ctx, "local/legacy-review", 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("List error = %v, want context.Canceled", err)
	}
}
