package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/history"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestAgentSwarmEusLoadAndHistory(t *testing.T) {
	workDir := t.TempDir()
	eusSrc := []byte(`
swarm "cli-wave" {
  model = "openrouter/meta/muse-ember-1.1:free"
  max_concurrency = 2

  worker "a" {
    role = "implementer"
    resources = ["pkg/a/x.go"]
    initial_task = "first"
  }
  worker "b" {
    after a
    role = "implementer"
    resources = ["pkg/a/x.go"]
    initial_task = "second"
  }
}
`)
	params, lowered, err := loadSwarmRequestParams("wave.eus", "auto", eusSrc, false, workDir)
	if err != nil {
		t.Fatalf("loadSwarmRequestParams(.eus): %v", err)
	}
	if lowered == nil || lowered.IR == nil {
		t.Fatal("expected lowered Result with IR for .eus input")
	}
	workers, ok := params["workers"].([]any)
	if !ok || len(workers) != 2 {
		t.Fatalf("workers = %#v, want 2 workers", params["workers"])
	}

	// Overlapping parallel workers fail claim checks cleanly.
	badEus := []byte(`
swarm "bad" {
  worker "a" { resources = ["pkg/a/x.go"] initial_task = "one" }
  worker "b" { resources = ["pkg/a/x.go"] initial_task = "two" }
}
`)
	if _, _, err := loadSwarmRequestParams("bad.eus", "auto", badEus, false, workDir); err == nil || !strings.Contains(err.Error(), "BUC1101") {
		t.Fatalf("expected BUC1101 claim overlap error, got %v", err)
	}

	// Sunset check requires allowSunset=true.
	sunsetEus := []byte(`
lifecycle {
  status = "sunset"
  reason = "old"
}
swarm "old" {
  worker "a" { initial_task = "noop" }
}
`)
	if _, _, err := loadSwarmRequestParams("old.eus", "eus", sunsetEus, false, workDir); err == nil || !strings.Contains(err.Error(), "EUS1702") {
		t.Fatalf("expected EUS1702 error without allowSunset, got %v", err)
	}
	if _, _, err := loadSwarmRequestParams("old.eus", "eus", sunsetEus, true, workDir); err != nil {
		t.Fatalf("expected allowSunset=true to pass, got %v", err)
	}

	// JSON passthrough produces nil lowered result.
	jsonParams, jsonLowered, err := loadSwarmRequestParams("req.json", "auto", []byte(`{"workers":[{"initial_task":"hi","model":"m"}]}`), false, workDir)
	if err != nil {
		t.Fatalf("loadSwarmRequestParams(.json): %v", err)
	}
	if jsonLowered != nil || len(jsonParams["workers"].([]any)) != 1 {
		t.Fatalf("unexpected json result: lowered=%v params=%+v", jsonLowered, jsonParams)
	}

	// History recording persists RunDiagnostic and step rollups into .eusocia/history.
	res := &builtin.Result{
		Success: true,
		Data: map[string]any{
			"workers": []map[string]any{
				{"id": "a", "state": "completed", "attempts": 1, "evidence_refs": []string{"ev_1"}},
				{"id": "b", "state": "completed", "attempts": 2},
			},
		},
	}
	start := time.Now().Add(-25 * time.Millisecond)
	if err := recordSwarmEusociaHistory(workDir, filepath.Join(workDir, "wave.eus"), lowered.IR, res, nil, start, time.Now()); err != nil {
		t.Fatalf("recordSwarmEusociaHistory: %v", err)
	}

	store, err := history.NewStore(filepath.Join(workDir, ".eusocia", "history"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	q, err := store.Query(history.QueryFilter{PipelineID: pkgeusocia.PipelineName(lowered.IR, "wave.eus")})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if q.TotalRuns != 1 || q.SuccessCount != 1 {
		t.Fatalf("history = %+v, want TotalRuns=1 SuccessCount=1", q)
	}
	if _, err := os.Stat(filepath.Join(workDir, ".eusocia", "history")); err != nil {
		t.Fatalf("expected .eusocia/history dir: %v", err)
	}
}
