package eusocia

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	eusociacore "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/history"
)

func TestCalibratePlanFromHistory(t *testing.T) {
	histDir := filepath.Join(t.TempDir(), "history")
	if got := CalibratePlanFromHistory(t.TempDir(), histDir, "json", "model-a"); got != nil {
		t.Fatalf("missing history calibration = %#v, want nil", got)
	}
	store, err := history.NewStoreWithBackend(histDir, history.BackendJSON)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		_, err := store.RecordRun(eusociacore.RunDiagnostic{
			PipelineID: fmt.Sprintf("run-%d", i),
			Status:     "domain_failed",
			StartedAt:  now.Format(time.RFC3339Nano),
			FinishedAt: now.Add(time.Second).Format(time.RFC3339Nano),
			Steps: []eusociacore.StepDiagnostic{{
				NodeID: fmt.Sprintf("worker-%d", i), Kind: "buckley.worker", Model: "model-a",
				ClaimedLOC: 500, Attempt: 1, Status: "domain_failed",
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	hint := CalibratePlanFromHistory("", histDir, "json", "model-a")
	if hint == nil {
		t.Fatal("expected history calibration hint")
	}
	if hint.SampleCount != 3 || hint.PassRate >= 0.75 || !hint.RecommendTournament || hint.RecommendedMaxToolCalls != 36 {
		t.Fatalf("unexpected calibration hint: %#v", hint)
	}
}

func TestBuildRecoveryWaveEUS(t *testing.T) {
	orig := []byte(`swarm "demo" {
  worker "done" {
    initial_task = "already complete"
  }
  worker "retry" {
    after done
    resources = ["pkg/a.go"]
    max_tool_calls = 30
    initial_task = "implement feature"
  }
}`)
	generated, summary, err := BuildRecoveryWaveEUS(orig, []WaveWorkerOutcome{
		{WorkerID: "done", Succeeded: true},
		{WorkerID: "retry", Error: "verification failed", PartialFiles: []string{"pkg/a.go"}, EscalatedPaths: []string{"pkg/b.go", "pkg/a.go"}, ToolCalls: 34},
	}, ConductorConfig{
		MaxWaves: 4, EscalationModel: "model-escalated", TournamentOnRetry: true,
		VerifyTimeoutSeconds: 45,
	})
	if err != nil {
		t.Fatalf("BuildRecoveryWaveEUS: %v", err)
	}
	compiled, err := CompileSwarm("recovery.eus", generated, CompileOptions{})
	if err != nil {
		t.Fatalf("recovery does not compile: %v\n%s", err, generated)
	}
	workers := compiled.Params["workers"].([]any)
	if len(workers) != 1 {
		t.Fatalf("recovered worker count = %d, want 1", len(workers))
	}
	worker := workers[0].(map[string]any)
	if worker["id"] != "retry" || worker["model"] != "model-escalated" || worker["strategy"] != "tournament" || intValue(worker["tournament_n"]) != 2 {
		t.Fatalf("unexpected recovery worker: %#v", worker)
	}
	if intValue(worker["max_tool_calls"]) != 46 {
		t.Fatalf("max_tool_calls = %v, want 46", worker["max_tool_calls"])
	}
	if _, exists := worker["depends_on"]; exists {
		t.Fatalf("satisfied dependency was not stripped: %#v", worker["depends_on"])
	}
	resources := worker["resources"].([]any)
	if len(resources) != 2 || resources[1] != "pkg/b.go" {
		t.Fatalf("resources = %#v", resources)
	}
	task := worker["initial_task"].(string)
	if !strings.Contains(task, "pkg/a.go") || !strings.Contains(task, "Previous attempt reported") {
		t.Fatalf("missing continuation context: %q", task)
	}
	if compiled.Params["promote_incremental"] != true || intValue(compiled.Params["verify_timeout_seconds"]) != 45 {
		t.Fatalf("missing recovery swarm controls: %#v", compiled.Params)
	}
	if summary.Wave != 1 || summary.SkippedSucceeded != 1 || len(summary.RecoveredWorkers) != 1 || summary.RecoveredWorkers[0] != "retry" || summary.EscalatedModel != "model-escalated" {
		t.Fatalf("unexpected recovery summary: %#v", summary)
	}
}
