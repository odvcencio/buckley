package reviewledger

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/orchestrator"
)

func TestLedger_UploadValidatesAllBodiesBeforeWriting(t *testing.T) {
	objects := &fakeObjects{data: map[string][]byte{}}
	ledger := New(objects, "bucket", "", t.TempDir())
	ctx := t.Context()
	valid := []byte("evidence")
	hash := Hash(valid)
	record := fixtureRecord()
	record.Evidence = []string{hash, hash}
	record.Verification = []orchestrator.ReviewVerification{{LogHash: hash}}
	for _, blobs := range []map[string][]byte{nil, {hash: []byte("bad")}, {hash: valid, Hash([]byte("other")): []byte("bad")}} {
		if err := ledger.upload(ctx, pending{Record: record, Blobs: blobs}); err == nil {
			t.Fatal("accepted missing or corrupt queued data")
		}
		if err := ledger.Record(ctx, record, blobs); err == nil {
			t.Fatal("accepted missing or corrupt new data")
		}
	}
	if err := ledger.UploadBlob(ctx, hash, []byte("bad")); err == nil {
		t.Fatal("direct upload bypassed validation")
	}
	if len(objects.creates) != 0 {
		t.Fatalf("wrote before validation %v", objects.creates)
	}
	if err := ledger.Record(ctx, record, map[string][]byte{hash: valid}); err != nil {
		t.Fatal(err)
	}
	if len(objects.creates) != 2 {
		t.Fatalf("expected one blob and a manifest, got %v", objects.creates)
	}
}

func TestBackfillReviewRuns_InterleavedAndEmptyHistoryHashes(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", filename)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`
 CREATE TABLE agent_runs(run_id TEXT,session_id TEXT,task_id TEXT,agent_id TEXT,model_id TEXT,provider_id TEXT,backend TEXT,status TEXT,started_at TIMESTAMP,ended_at TIMESTAMP,outcome_json TEXT);
 CREATE TABLE run_events(event_id TEXT,run_id TEXT,sequence INTEGER,event_type TEXT,timestamp TEXT,payload_json TEXT,evidence_ids_json TEXT,receipt_ids_json TEXT);
 CREATE TABLE evidence_objects(content_sha256 TEXT,metadata_json TEXT,evidence_id TEXT);
 INSERT INTO run_events(event_id,run_id,sequence) VALUES ('b2','b',2),('a1','a',1),('b1','b',1);
 `)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b", "c"} {
		if _, err := db.Exec(`INSERT INTO agent_runs(run_id,backend,started_at,ended_at) VALUES (?,'review-code-mode','2026-10-10 00:00:00','2026-10-10 00:01:00')`, id); err != nil {
			t.Fatal(err)
		}
	}
	objects := &fakeObjects{data: map[string][]byte{}}
	ledger := New(objects, "bucket", "", t.TempDir())
	n, err := ledger.backfillReviewRuns(t.Context(), filename)
	if err != nil || n != 3 {
		t.Fatalf("records %d, err %v", n, err)
	}
	for id, count := range map[string]int{"a": 1, "b": 2, "c": 0} {
		var events []string
		for seq := 1; seq <= count; seq++ {
			events = append(events, fmt.Sprintf(`{"event_id":"%s%d","sequence":%d,"event_type":null,"timestamp":null,"payload_json":null,"evidence_ids_json":null,"receipt_ids_json":null}`, id, seq, seq))
		}
		want := fmt.Sprintf(`{"run":{"run_id":"%s","session_id":null,"task_id":null,"agent_id":null,"model_id":null,"provider_id":null,"backend":"review-code-mode","status":null,"started_at":"2026-10-10 00:00:00","ended_at":"2026-10-10 00:01:00","outcome_json":null},"events":[%s]}`, id, strings.Join(events, ","))
		record, err := ledger.Show(t.Context(), "legacy-"+id)
		if err != nil || len(record.Evidence) != 1 || record.Evidence[0] != Hash([]byte(want)) {
			t.Fatalf("history changed for %s, hashes %v, err %v", id, record.Evidence, err)
		}
	}
}
