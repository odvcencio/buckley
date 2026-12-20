package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
	"m31labs.dev/buckley/pkg/agentcoord"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestEusociaCLISubcommands(t *testing.T) {
	tmp := t.TempDir()
	eusPath := filepath.Join(tmp, "swarm.eus")
	src := `
swarm "demo" {
  model = "openrouter/meta/muse-ember-1.1:free"
  worker "w1" {
    resources = ["pkg/a/x.go"]
    initial_task = "check"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write swarm.eus: %v", err)
	}

	var out, errBuf bytes.Buffer

	// check
	if err := runEusociaCLI([]string{"check", "--format", "json", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("check failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), `"valid": true`) {
		t.Fatalf("unexpected check output: %s", out.String())
	}

	// fmt -w & fmt --check
	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"fmt", "-w", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("fmt -w failed: %v", err)
	}
	if err := runEusociaCLI([]string{"fmt", "--check", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("fmt --check failed: %v", err)
	}

	// emit --target eusocia-ir-json (and default emit)
	out.Reset()
	errBuf.Reset()
	irJSONPath := filepath.Join(tmp, "swarm.ir.json")
	if err := runEusociaCLI([]string{"emit", "--target", "eusocia-ir-json", "-o", irJSONPath, eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("emit eusocia-ir-json failed: %v (stderr: %s)", err, errBuf.String())
	}
	irBytes, err := os.ReadFile(irJSONPath)
	if err != nil || !strings.Contains(string(irBytes), `"eusocia.ir/v1"`) {
		t.Fatalf("expected emitted Eusocia IR JSON, got %q, %v", string(irBytes), err)
	}

	// buckley eusocia run on a dry_run = true swarm .eus file (text & json)
	drySwarmPath := filepath.Join(tmp, "dry_swarm.eus")
	drySwarmSrc := `
swarm "drydemo" {
  model = "openrouter/meta/muse-ember-1.1:free"
  dry_run = true
  worker "w1" {
    resources = ["pkg/a/x.go"]
    initial_task = "inspect"
  }
}
`
	if err := os.WriteFile(drySwarmPath, []byte(drySwarmSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"run", "--dir", tmp, drySwarmPath}, &out, &errBuf); err != nil {
		t.Fatalf("eusocia run swarm (text) failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "Swarm: drydemo") || !strings.Contains(out.String(), "Succeeded: true") {
		t.Fatalf("unexpected eusocia run swarm text output:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"run", "--dir", tmp, "--format", "json", drySwarmPath}, &out, &errBuf); err != nil {
		t.Fatalf("eusocia run swarm (json) failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), `"dry_run": true`) {
		t.Fatalf("expected dry_run JSON result from eusocia run swarm:\n%s", out.String())
	}

	// emit --target github-actions
	out.Reset()
	ghaPath := filepath.Join(tmp, "ci.eus")
	ghaSrc := `
pipeline "ci" {
  shell "test" {
    command = "go test ./..."
  }
}
`
	if err := os.WriteFile(ghaPath, []byte(ghaSrc), 0o644); err != nil {
		t.Fatalf("write ci.eus: %v", err)
	}
	if err := runEusociaCLI([]string{"emit", "--target", "github-actions", ghaPath}, &out, &errBuf); err != nil {
		t.Fatalf("emit github-actions failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "jobs:") {
		t.Fatalf("expected GitHub Actions YAML, got:\n%s", out.String())
	}

	// explain
	out.Reset()
	if err := runEusociaCLI([]string{"explain", "--format", "json", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("explain failed: %v", err)
	}
	if !strings.Contains(out.String(), `"semantic_hash"`) {
		t.Fatalf("expected semantic_hash in explain JSON: %s", out.String())
	}

	// run + history + sunset
	out.Reset()
	histDir := filepath.Join(tmp, "hist")
	localPath := filepath.Join(tmp, "local.eus")
	localSrc := `
pipeline "localrun" {
  shell "write" {
    command = "printf hi > done.txt"
  }
}
`
	if err := os.WriteFile(localPath, []byte(localSrc), 0o644); err != nil {
		t.Fatalf("write local.eus: %v", err)
	}
	if err := runEusociaCLI([]string{"run", "--dir", tmp, "--history-dir", histDir, "--format", "json", localPath}, &out, &errBuf); err != nil {
		t.Fatalf("run failed: %v (stderr: %s)", err, errBuf.String())
	}
	var receipt struct {
		Succeeded bool   `json:"succeeded"`
		RunID     string `json:"run_id"`
	}
	if err := json.Unmarshal(out.Bytes(), &receipt); err != nil || !receipt.Succeeded {
		t.Fatalf("unexpected run receipt %q (%v)", out.String(), err)
	}

	out.Reset()
	if err := runEusociaCLI([]string{"history", "--dir", histDir, "--pipeline", "localrun"}, &out, &errBuf); err != nil {
		t.Fatalf("history failed: %v", err)
	}
	if !strings.Contains(out.String(), "Runs: 1") {
		t.Fatalf("expected Runs: 1 in history, got:\n%s", out.String())
	}

	out.Reset()
	if err := runEusociaCLI([]string{"sunset", "--dir", histDir, "--pipeline", "localrun", "--reason", "done", "--replaced-by", "v2.eus", localPath}, &out, &errBuf); err != nil {
		t.Fatalf("sunset failed: %v", err)
	}
	if !strings.Contains(out.String(), "RunsFolded: 1") {
		t.Fatalf("expected RunsFolded: 1, got:\n%s", out.String())
	}
}

func TestEusociaV03ParamsHistoryVerbsAndCacheGC(t *testing.T) {
	tmp := t.TempDir()
	histDir := filepath.Join(tmp, ".eusocia", "history")
	cacheDir := filepath.Join(tmp, ".eusocia", "cache")
	eusPath := filepath.Join(tmp, "verify.eus")
	src := `
param target: string = "./..."
param count: int = 1
param flag: bool = false
pipeline "verify" {
  shell "ok" {
    command = "printf ok > out.txt"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"check", "--param", "target=./pkg", "--param", "count=2", "--param", "flag=true", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("check --param: %v (stderr: %s)", err, errBuf.String())
	}

	out.Reset()
	if err := runEusociaCLI([]string{"run", "--dir", tmp, "--history-dir", histDir, "--cache-dir", cacheDir, "--param", "target=./a", "--format", "json", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("run 1: %v (stderr: %s)", err, errBuf.String())
	}
	time.Sleep(15 * time.Millisecond)
	cutoff := time.Now().UTC().Format(time.RFC3339Nano)
	time.Sleep(15 * time.Millisecond)

	out.Reset()
	if err := runEusociaCLI([]string{"run", "--dir", tmp, "--history-dir", histDir, "--cache-dir", cacheDir, "--no-cache", "--param", "target=./b", "--format", "json", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("run 2: %v (stderr: %s)", err, errBuf.String())
	}

	out.Reset()
	if err := runEusociaCLI([]string{"history", "at", "--dir", histDir, "--pipeline", "verify", "--at", cutoff, "--format", "json"}, &out, &errBuf); err != nil {
		t.Fatalf("history at: %v", err)
	}
	var q history.QueryResult
	if err := json.Unmarshal(out.Bytes(), &q); err != nil || q.TotalRuns != 1 {
		t.Fatalf("history at = (%v, %+v), want TotalRuns=1", err, q)
	}

	store, err := history.NewStore(histDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordResolution(history.ResolutionRecord{
		PipelineID:  "verify",
		Diagnostic:  "WAL revision mismatch",
		FixCommit:   "deadbeef",
		Explanation: "Publish revision after commit",
	}); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := runEusociaCLI([]string{"history", "flush", "--dir", histDir}, &out, &errBuf); err != nil {
		t.Fatalf("history flush: %v", err)
	}
	out.Reset()
	if err := runEusociaCLI([]string{"history", "search", "--dir", histDir, "--pipeline", "verify", "--format", "json", "verify"}, &out, &errBuf); err != nil {
		t.Fatalf("history search: %v", err)
	}
	if !strings.Contains(out.String(), `"pipeline_id": "verify"`) {
		t.Fatalf("expected verify hit in search JSON: %s", out.String())
	}
	out.Reset()
	if err := runEusociaCLI([]string{"history", "recall", "--dir", histDir, "--pipeline", "verify", "--format", "json", "WAL revision"}, &out, &errBuf); err != nil {
		t.Fatalf("history recall: %v", err)
	}
	if !strings.Contains(out.String(), "deadbeef") {
		t.Fatalf("expected deadbeef resolution in recall output: %s", out.String())
	}

	out.Reset()
	if err := runEusociaCLI([]string{"cache", "gc", "--dir", cacheDir, "--max-age", "0s"}, &out, &errBuf); err != nil {
		t.Fatalf("cache gc: %v", err)
	}
	if !strings.Contains(out.String(), "ActionsRemoved:") {
		t.Fatalf("unexpected cache gc output: %s", out.String())
	}
}

func TestEusociaRunExecutesIsolatedCellSandbox(t *testing.T) {
	tmp := t.TempDir()
	histDir := filepath.Join(tmp, ".eusocia", "history")
	eusPath := filepath.Join(tmp, "cell.eus")
	if err := os.WriteFile(filepath.Join(tmp, "host.txt"), []byte("keep-host"), 0o644); err != nil {
		t.Fatal(err)
	}
	iso := "workspace"
	if runtime.GOOS == "linux" {
		iso = "hardened"
	}
	src := `
pipeline "cellsandbox" {
  cell "sandbox" {
    isolation = "` + iso + `"
    network = "none"
    command = "printf cell-ok > host.txt && printf new > cell_out.txt"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"run", "--dir", tmp, "--history-dir", histDir, "--format", "json", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("run cell failed: %v (stderr: %s out: %s)", err, errBuf.String(), out.String())
	}
	if !strings.Contains(out.String(), `"succeeded": true`) {
		t.Fatalf("expected succeeded receipt: %s", out.String())
	}
	if got, _ := os.ReadFile(filepath.Join(tmp, "host.txt")); string(got) != "keep-host" {
		t.Fatalf("host.txt was modified by isolated cell: %q", string(got))
	}
	if _, err := os.Stat(filepath.Join(tmp, "cell_out.txt")); !os.IsNotExist(err) {
		t.Fatalf("cell_out.txt leaked into host workspace")
	}
}

func TestEusociaDurableRunsApproveSignalResume(t *testing.T) {
	tmp := t.TempDir()
	runsDir := filepath.Join(tmp, ".eusocia", "runs")
	histDir := filepath.Join(tmp, ".eusocia", "history")
	eusPath := filepath.Join(tmp, "release.eus")
	src := `
pipeline "release" {
  shell "prep" {
    command = "printf x >> prep.count && echo ready"
  }
  approve "gate" {
    after prep
    message = "Approve deploy?"
  }
  pause "wait_go" {
    after gate
    signal = "go"
  }
  shell "deploy" {
    after wait_go
    env = { WHO = gate.decided_by, PAY = wait_go.payload }
    command = "printf 'done:%s:%s' \"$WHO\" \"$PAY\" > deployed.txt"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"run", "--dir", tmp, "--runs-dir", runsDir, "--history-dir", histDir, "--format", "json", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("run 1 failed: %v (stderr: %s)", err, errBuf.String())
	}
	var r1 struct {
		RunID  string `json:"run_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(out.Bytes(), &r1); err != nil || r1.RunID == "" || r1.Status != "waiting" {
		t.Fatalf("run 1 = (%+v, %v)", r1, err)
	}

	out.Reset()
	if err := runEusociaCLI([]string{"runs", "--runs-dir", runsDir, "--status", "waiting", "--format", "json"}, &out, &errBuf); err != nil {
		t.Fatalf("runs failed: %v", err)
	}
	if !strings.Contains(out.String(), r1.RunID) {
		t.Fatalf("runs output missing %s: %s", r1.RunID, out.String())
	}

	out.Reset()
	if err := runEusociaCLI([]string{"approve", "--runs-dir", runsDir, "--by", "alice", "--reason", "ok", r1.RunID}, &out, &errBuf); err != nil {
		t.Fatalf("approve failed: %v", err)
	}

	out.Reset()
	if err := runEusociaCLI([]string{"resume", "--dir", tmp, "--runs-dir", runsDir, "--history-dir", histDir, "--format", "json", r1.RunID, eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("resume 1 failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), `"wait_signal": "go"`) {
		t.Fatalf("expected wait_signal go after resume 1: %s", out.String())
	}

	out.Reset()
	if err := runEusociaCLI([]string{"signal", "--runs-dir", runsDir, "--payload", "v1", r1.RunID, "go"}, &out, &errBuf); err != nil {
		t.Fatalf("signal failed: %v", err)
	}

	out.Reset()
	if err := runEusociaCLI([]string{"resume", "--dir", tmp, "--runs-dir", runsDir, "--history-dir", histDir, "--format", "json", r1.RunID, eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("resume 2 failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), `"succeeded": true`) {
		t.Fatalf("expected succeeded resume 2: %s", out.String())
	}
	if cnt, _ := os.ReadFile(filepath.Join(tmp, "prep.count")); string(cnt) != "x" {
		t.Fatalf("prep step re-executed: count=%q, want x", string(cnt))
	}
	if got, _ := os.ReadFile(filepath.Join(tmp, "deployed.txt")); string(got) != "done:alice:v1" {
		t.Fatalf("deployed.txt = %q, want done:alice:v1", string(got))
	}
}

func TestEusociaMixedPipelineSwarmApproveResume(t *testing.T) {
	tmp := t.TempDir()
	runsDir := filepath.Join(tmp, ".eusocia", "runs")
	histDir := filepath.Join(tmp, ".eusocia", "history")
	eusPath := filepath.Join(tmp, "mixed.eus")
	src := `
pipeline "mixed" {
  shell "prep" {
    command = "printf x >> prep.count && echo ready"
  }
  swarm "impl" {
    after prep
    model = "openrouter/meta/muse-ember-1.1:free"
    worker "w1" {
      resources = ["impl.go"]
      initial_task = "do impl"
    }
  }
  approve "ship" {
    after impl
    message = "Approve ship?"
  }
  shell "post" {
    after ship
    env = { S = impl.summary, OK = impl.ok, EV = impl.evidence }
    command = "printf '%s|%s|%s' \"$S\" \"$OK\" \"$EV\" > post.txt"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	prevRunner := eusociaSwarmRunner
	t.Cleanup(func() { eusociaSwarmRunner = prevRunner })
	calls := 0
	eusociaSwarmRunner = func(ctx context.Context, workDir string, params map[string]any) (*builtin.Result, error) {
		calls++
		return &builtin.Result{
			Success: true,
			Data: map[string]any{
				"workers":       []any{map[string]any{"id": "w1", "state": "ok"}},
				"changed_files": []string{"impl.go"},
				"evidence_refs": []string{"ev-123"},
				"summary":       "impl done",
			},
		}, nil
	}

	var out, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"run", "--dir", tmp, "--runs-dir", runsDir, "--history-dir", histDir, "--format", "json", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("run 1 failed: %v (stderr: %s)", err, errBuf.String())
	}
	var r1 struct {
		RunID  string `json:"run_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(out.Bytes(), &r1); err != nil || r1.RunID == "" || r1.Status != "waiting" {
		t.Fatalf("run 1 = (%+v, %v)", r1, err)
	}
	if calls != 1 {
		t.Fatalf("swarm calls after run 1 = %d, want 1", calls)
	}
	if cnt, _ := os.ReadFile(filepath.Join(tmp, "prep.count")); string(cnt) != "x" {
		t.Fatalf("prep.count = %q, want x", string(cnt))
	}
	if _, serr := os.Stat(filepath.Join(tmp, "post.txt")); !os.IsNotExist(serr) {
		t.Fatalf("post.txt exists before approve/resume (stat err: %v)", serr)
	}

	out.Reset()
	if err := runEusociaCLI([]string{"approve", "--runs-dir", runsDir, "--by", "alice", "--reason", "ok", r1.RunID}, &out, &errBuf); err != nil {
		t.Fatalf("approve failed: %v (stderr: %s)", err, errBuf.String())
	}

	out.Reset()
	if err := runEusociaCLI([]string{"resume", "--dir", tmp, "--runs-dir", runsDir, "--history-dir", histDir, "--format", "json", r1.RunID, eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("resume failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), `"succeeded": true`) {
		t.Fatalf("expected succeeded resume: %s", out.String())
	}
	if calls != 1 {
		t.Fatalf("swarm calls after resume = %d, want 1 (swarm must replay without re-running)", calls)
	}
	if cnt, _ := os.ReadFile(filepath.Join(tmp, "prep.count")); string(cnt) != "x" {
		t.Fatalf("prep step re-executed: count=%q, want x", string(cnt))
	}
	if got, _ := os.ReadFile(filepath.Join(tmp, "post.txt")); string(got) != "impl done|true|ev-123" {
		t.Fatalf("post.txt = %q, want %q", string(got), "impl done|true|ev-123")
	}
}

func TestEusociaPauseStopCancelStatusAndImplicitResume(t *testing.T) {
	tmp := t.TempDir()
	runsDir := filepath.Join(tmp, ".eusocia", "runs")
	histDir := filepath.Join(tmp, ".eusocia", "history")
	eusPath := filepath.Join(tmp, "paramflow.eus")
	src := `
param tag: string = "default"
pipeline "paramflow" {
  shell "prep" {
    command = "printf ready > prep.txt"
  }
  approve "gate" {
    after prep
    message = "proceed?"
  }
  shell "finish" {
    after gate
    env = { TAG = tag }
    command = "printf '%s' \"$TAG\" > finish.txt"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"run", "--dir", tmp, "--runs-dir", runsDir, "--history-dir", histDir, "--param", "tag=release-v05", "--format", "json", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("run failed: %v (stderr: %s)", err, errBuf.String())
	}
	var r1 struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(out.Bytes(), &r1); err != nil || r1.RunID == "" {
		t.Fatalf("unmarshal run_id: %v (%s)", err, out.String())
	}

	out.Reset()
	if err := runEusociaCLI([]string{"status", "--dir", tmp, "--runs-dir", runsDir, "--events", "--format", "json", r1.RunID}, &out, &errBuf); err != nil {
		t.Fatalf("status json failed: %v", err)
	}
	if !strings.Contains(out.String(), `"run_started"`) || !strings.Contains(out.String(), `"node_waiting"`) {
		t.Fatalf("expected events in status json: %s", out.String())
	}
	out.Reset()
	if err := runEusociaCLI([]string{"status", "--dir", tmp, "--runs-dir", runsDir, "--events", r1.RunID}, &out, &errBuf); err != nil {
		t.Fatalf("status text failed: %v", err)
	}
	if !strings.Contains(out.String(), "WaitingNode:") || !strings.Contains(out.String(), "run_started") {
		t.Fatalf("unexpected status text output:\n%s", out.String())
	}

	out.Reset()
	if err := runEusociaCLI([]string{"pause", "--dir", tmp, "--runs-dir", runsDir, "--reason", "check", "--format", "json", r1.RunID}, &out, &errBuf); err != nil {
		t.Fatalf("pause failed: %v", err)
	}
	if !strings.Contains(out.String(), `"pause_requested": true`) {
		t.Fatalf("expected pause_requested true: %s", out.String())
	}

	out.Reset()
	if err := runEusociaCLI([]string{"approve", "--runs-dir", runsDir, "--by", "draco", r1.RunID}, &out, &errBuf); err != nil {
		t.Fatalf("approve failed: %v", err)
	}

	// Implicit resume WITHOUT <file.eus> or --param preserves source path & saved param!
	out.Reset()
	if err := runEusociaCLI([]string{"resume", "--dir", tmp, "--runs-dir", runsDir, "--history-dir", histDir, "--format", "json", r1.RunID}, &out, &errBuf); err != nil {
		t.Fatalf("implicit resume failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), `"succeeded": true`) {
		t.Fatalf("expected succeeded implicit resume: %s", out.String())
	}
	if got, _ := os.ReadFile(filepath.Join(tmp, "finish.txt")); string(got) != "release-v05" {
		t.Fatalf("finish.txt = %q, want release-v05 (saved param lost)", string(got))
	}

	// Test stop / cancel alias on a second waiting run
	out.Reset()
	if err := runEusociaCLI([]string{"run", "--dir", tmp, "--runs-dir", runsDir, "--history-dir", histDir, "--format", "json", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("run 2 failed: %v", err)
	}
	var r2 struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(out.Bytes(), &r2); err != nil || r2.RunID == "" {
		t.Fatalf("unmarshal r2: %v", err)
	}
	out.Reset()
	if err := runEusociaCLI([]string{"stop", "--dir", tmp, "--runs-dir", runsDir, "--reason", "abort", "--format", "json", r2.RunID}, &out, &errBuf); err != nil {
		t.Fatalf("stop failed: %v", err)
	}
	if !strings.Contains(out.String(), `"status": "canceled"`) {
		t.Fatalf("expected canceled status after stop: %s", out.String())
	}
	out.Reset()
	if err := runEusociaCLI([]string{"cancel", "--dir", tmp, "--runs-dir", runsDir, r2.RunID}, &out, &errBuf); err != nil {
		t.Fatalf("cancel alias failed: %v", err)
	}

	// Test Buckley swarm fallback status via BUCKLEY_SWARM_CONTROL_DIR
	swarmRoot := t.TempDir()
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", swarmRoot)
	swarmDir := filepath.Join(swarmRoot, "swarm_demo_ctl")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	snapJSON := `{"swarm_id":"swarm_demo_ctl","work_dir":"` + filepath.ToSlash(tmp) + `","state":"running","paused":false,"pid":1234,"workers":[{"index":0,"id":"w1","state":"running","model":"m"}]}`
	if err := os.WriteFile(filepath.Join(swarmDir, "state.json"), []byte(snapJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runEusociaCLI([]string{"status", "--dir", tmp, "--runs-dir", runsDir, "swarm_demo_ctl"}, &out, &errBuf); err != nil {
		t.Fatalf("swarm fallback status failed: %v", err)
	}
	if !strings.Contains(out.String(), "SwarmID: swarm_demo_ctl") || !strings.Contains(out.String(), "worker w1") {
		t.Fatalf("unexpected swarm fallback status output:\n%s", out.String())
	}
}

func TestEusociaSwarmCostMicrosHistoryAndStatusFallback(t *testing.T) {
	gotMicros := eusSwarmCostMicros(map[string]any{
		"cost": builtin.SwarmCostSummary{
			TotalCostUSD: 0.0042,
			CostKnown:    true,
			CostSource:   "provider",
		},
	})
	if gotMicros != 4200 {
		t.Fatalf("eusSwarmCostMicros(0.0042) = %d, want 4200", gotMicros)
	}

	tmp := t.TempDir()
	histDir := filepath.Join(tmp, "hist")
	eusPath := filepath.Join(tmp, "cost_swarm.eus")
	src := `
swarm "costed" {
  model = "openrouter/meta/muse-ember-1.1:free"
  worker "w1" {
    resources = ["a.go"]
    initial_task = "work"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	res := &builtin.Result{
		Success: true,
		Data: map[string]any{
			"workers": []map[string]any{
				{
					"index": 0,
					"id":    "w1",
					"state": "completed",
					"usage": agentcoord.WorkerUsage{
						InputTokens: 100,
						CostUSD:     0.0015,
						CostKnown:   true,
						CostSource:  "provider",
					},
				},
				{
					"index": 1,
					"id":    "w2",
					"state": "completed",
					"usage": agentcoord.WorkerUsage{
						InputTokens: 200,
						CostUSD:     0.0027,
						CostKnown:   true,
						CostSource:  "provider",
					},
				},
			},
			"usage": agentcoord.WorkerUsage{
				InputTokens: 300,
				CostUSD:     0.0042,
				CostKnown:   true,
				CostSource:  "provider",
			},
			"cost": builtin.SwarmCostSummary{
				TotalCostUSD: 0.0042,
				CostKnown:    true,
				CostSource:   "provider",
			},
		},
	}
	t0 := time.Now().UTC().Add(-time.Second)
	t1 := t0.Add(time.Second)
	if err := recordSwarmEusociaHistoryTo(tmp, histDir, "json", "costed", eusPath, nil, res, nil, t0, t1); err == nil {
		// nil IR is a no-op; test with compiled IR next
	}
	var out, errBuf bytes.Buffer
	compiled, err := pkgeusocia.CompileEUS(eusPath, []byte(src), pkgeusocia.CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := recordSwarmEusociaHistoryTo(tmp, histDir, "json", "costed", eusPath, compiled.IR, res, nil, t0, t1); err != nil {
		t.Fatalf("recordSwarmEusociaHistoryTo: %v", err)
	}
	store, err := history.NewStoreWithBackend(histDir, history.BackendJSON)
	if err != nil {
		t.Fatal(err)
	}
	q, err := store.Query(history.QueryFilter{PipelineID: "costed"})
	if err != nil || len(q.DetailedRuns) != 1 {
		t.Fatalf("Query = (%+v, %v)", q, err)
	}
	if q.TotalCostMicrosUSD != 4200 || q.DetailedRuns[0].TotalCostMicrosUSD != 4200 {
		t.Fatalf("TotalCostMicrosUSD = (agg=%d run=%d), want 4200", q.TotalCostMicrosUSD, q.DetailedRuns[0].TotalCostMicrosUSD)
	}
	if len(q.DetailedRuns[0].Steps) != 2 || q.DetailedRuns[0].Steps[0].CostMicrosUSD != 1500 || q.DetailedRuns[0].Steps[1].CostMicrosUSD != 2700 {
		t.Fatalf("step costs = %+v, want [1500, 2700]", q.DetailedRuns[0].Steps)
	}

	swarmRoot := t.TempDir()
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", swarmRoot)
	swarmDir := filepath.Join(swarmRoot, "swarm_cost_cli")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	snapJSON := `{"swarm_id":"swarm_cost_cli","work_dir":"` + filepath.ToSlash(tmp) + `","state":"completed","paused":false,"pid":1234,"workers":[{"index":0,"id":"w1","state":"completed","model":"m","usage":{"cost_usd":0.0042,"cost_known":true}}],"usage":{"cost_usd":0.0042,"cost_known":true},"cost":{"total_cost_usd":0.0042,"cost_known":true}}`
	if err := os.WriteFile(filepath.Join(swarmDir, "state.json"), []byte(snapJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"status", "--dir", tmp, "swarm_cost_cli"}, &out, &errBuf); err != nil {
		t.Fatalf("eusocia status swarm cost fallback failed: %v", err)
	}
	if !strings.Contains(out.String(), "Cost: $0.004200") || !strings.Contains(out.String(), "cost=$0.004200") {
		t.Fatalf("expected swarm status cost lines, got:\n%s", out.String())
	}
}

func TestEusociaRenderReceiptCostAndLiveRPCNonFallback(t *testing.T) {
	var out bytes.Buffer
	receipt := eusocia.Receipt{
		RunID:         "run_1",
		TargetID:      local.TargetID,
		Succeeded:     true,
		CostMicrosUSD: 4250,
	}
	if err := renderBuckleyEusociaReceipt(receipt, nil, "text", &out); err != nil {
		t.Fatalf("renderBuckleyEusociaReceipt: %v", err)
	}
	if !strings.Contains(out.String(), "Cost: $0.004250") {
		t.Fatalf("receipt missing formatted USD cost:\n%s", out.String())
	}

	workDir := t.TempDir()
	swarmRoot := t.TempDir()
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", swarmRoot)
	swarmDir := filepath.Join(swarmRoot, "live_rpc_err")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sockDir, err := os.MkdirTemp("", "bkl-rpc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "c.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"live conflict: still busy"}`))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	state := fmt.Sprintf(`{"swarm_id":"live_rpc_err","work_dir":%q,"state":"running","pid":%d,"socket_path":%q}`,
		filepath.ToSlash(workDir), os.Getpid(), sockPath)
	if err := os.WriteFile(filepath.Join(swarmDir, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}

	calledColdFallback := false
	prevRunner := eusociaSwarmRunner
	eusociaSwarmRunner = func(ctx context.Context, wd string, params map[string]any) (*builtin.Result, error) {
		calledColdFallback = true
		return &builtin.Result{Success: true}, nil
	}
	t.Cleanup(func() { eusociaSwarmRunner = prevRunner })

	var resOut, resErr bytes.Buffer
	rerr := runEusociaExecOrResume([]string{"--dir", workDir, "--runs-dir", t.TempDir(), "live_rpc_err"}, true, &resOut, &resErr)
	if rerr == nil || !strings.Contains(rerr.Error(), "live conflict") {
		t.Fatalf("expected live RPC error, got %v", rerr)
	}
	if calledColdFallback {
		t.Fatal("must not fall back to cold-launching swarm on live RPC error")
	}
}

func TestEusociaCLITemplatesAndExplainAdvisories(t *testing.T) {
	var out, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"templates"}, &out, &errBuf); err != nil {
		t.Fatalf("templates text: %v (stderr: %s)", err, errBuf.String())
	}
	for _, ref := range []string{"@package-sweep", "@adversarial-fix", "@provider-adapter", "@plan-wave"} {
		if !strings.Contains(out.String(), ref) {
			t.Fatalf("templates text missing %s:\n%s", ref, out.String())
		}
	}

	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"templates", "--format", "json"}, &out, &errBuf); err != nil {
		t.Fatalf("templates json: %v", err)
	}
	var tplList []struct {
		Name string `json:"name"`
		Ref  string `json:"ref"`
	}
	if err := json.Unmarshal(out.Bytes(), &tplList); err != nil || len(tplList) < 4 {
		t.Fatalf("templates json decode = (%+v, %v)", tplList, err)
	}

	// Verify check & explain against @template refs (using local temp workspace for @package-sweep and @plan-wave).
	pkgWS := t.TempDir()
	for _, rel := range []string{"pkg/one/a.go", "pkg/two/b.go"} {
		full := filepath.Join(pkgWS, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("package "+filepath.Base(filepath.Dir(rel))+"\nfunc F() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tpl := range []string{"@adversarial-fix", "@provider-adapter"} {
		out.Reset()
		errBuf.Reset()
		if err := runEusociaCLI([]string{"check", tpl}, &out, &errBuf); err != nil {
			t.Fatalf("check %s failed: %v (stderr: %s)", tpl, err, errBuf.String())
		}
		out.Reset()
		errBuf.Reset()
		if err := runEusociaCLI([]string{"explain", tpl}, &out, &errBuf); err != nil {
			t.Fatalf("explain %s failed: %v (stderr: %s)", tpl, err, errBuf.String())
		}
	}
	for _, tpl := range []string{"@package-sweep", "@plan-wave"} {
		out.Reset()
		errBuf.Reset()
		if err := runEusociaCLI([]string{"check", tpl, "--dir", pkgWS, "--param", "target_dir=pkg"}, &out, &errBuf); err != nil {
			t.Fatalf("check %s failed: %v (stderr: %s)", tpl, err, errBuf.String())
		}
		out.Reset()
		errBuf.Reset()
		if err := runEusociaCLI([]string{"explain", tpl, "--dir", pkgWS, "--param", "target_dir=pkg"}, &out, &errBuf); err != nil {
			t.Fatalf("explain %s failed: %v (stderr: %s)", tpl, err, errBuf.String())
		}
	}

	// Corkscrew sizing advisor: pure explain (never creates .eusocia) + empirical bucket warning.
	ws := t.TempDir()
	bigSrc := strings.Repeat("// line\n", 2000)
	if err := os.WriteFile(filepath.Join(ws, "big.go"), []byte("package big\n"+bigSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	eusPath := filepath.Join(ws, "oversized.eus")
	src := `swarm "oversized" {
  model = "m-cheap"
  worker "w_big" {
    resources = ["big.go"]
    initial_task = "refactor big.go"
  }
}`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"explain", "--dir", ws, eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("explain zero-history failed: %v", err)
	}
	if !strings.Contains(out.String(), "Sizing Advisories:") || !strings.Contains(out.String(), ">1800") {
		t.Fatalf("expected >1800 LOC sizing advisory in output:\n%s", out.String())
	}

	// Sweet-spot advisories: sub-optimal recon / overlay / batch / low max_tool_calls triggers warnings; sweet-spot stays silent.
	suboptimalPath := filepath.Join(ws, "suboptimal_recon.eus")
	var subRecon strings.Builder
	subRecon.WriteString("swarm \"recon\" {\n  model = \"openai/gpt-6-luna\"\n  profile = \"recon\"\n  isolation = \"none\"\n  max_concurrency = 2\n")
	for i := 0; i < 8; i++ {
		fmt.Fprintf(&subRecon, "  worker \"r%d\" { initial_task = \"scan\" }\n", i)
	}
	subRecon.WriteString("}\n")
	if err := os.WriteFile(suboptimalPath, []byte(subRecon.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"explain", "--dir", ws, suboptimalPath}, &out, &errBuf); err != nil {
		t.Fatalf("explain suboptimal_recon failed: %v", err)
	}
	if !strings.Contains(out.String(), "max_concurrency to 32..64") {
		t.Fatalf("expected recon sweet-spot advisory in:\n%s", out.String())
	}

	subOverlayPath := filepath.Join(ws, "suboptimal_overlay.eus")
	subOverlay := `swarm "ov" {
  model = "openai/gpt-6-luna"
  isolation = "overlay"
  verify_mode = "batch"
  max_concurrency = 8
  max_verify_concurrency = 6
  verification_command = "auto"
  worker "w0" { max_tool_calls = 10 initial_task = "a" }
  worker "w1" { initial_task = "b" }
  worker "w2" { initial_task = "c" }
  worker "w3" { initial_task = "d" }
}`
	if err := os.WriteFile(subOverlayPath, []byte(subOverlay), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"explain", "--dir", ws, subOverlayPath}, &out, &errBuf); err != nil {
		t.Fatalf("explain suboptimal_overlay failed: %v", err)
	}
	for _, want := range []string{`execution_mode = "inproc"`, `commit_policy = "completed"`} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected overlay sweet-spot advisory containing %q in:\n%s", want, out.String())
		}
	}

	sweetPath := filepath.Join(ws, "sweet.eus")
	sweet := `swarm "sweet" {
  model = "openai/gpt-6-luna"
  execution_mode = "inproc"
  isolation = "overlay"
  verify_mode = "standard"
  verification_command = "auto"
  commit_policy = "completed"
  max_concurrency = 8
  min_concurrency = 4
  max_verify_concurrency = 3
  elastic = true
  min_free_mem_mb = 1536
  worker "w0" { max_tool_calls = 20 initial_task = "a" }
  worker "w1" { max_tool_calls = 20 initial_task = "b" }
  worker "w2" { max_tool_calls = 20 initial_task = "c" }
  worker "w3" { max_tool_calls = 20 initial_task = "d" }
}`
	if err := os.WriteFile(sweetPath, []byte(sweet), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"explain", "--dir", ws, sweetPath}, &out, &errBuf); err != nil {
		t.Fatalf("explain sweet failed: %v", err)
	}
	if strings.Contains(out.String(), "sweet-spot advisory") {
		t.Fatalf("expected zero sweet-spot advisories for calibrated config, got:\n%s", out.String())
	}
	if _, err := os.Stat(filepath.Join(ws, ".eusocia")); !os.IsNotExist(err) {
		t.Fatalf("explain must remain pure and not create .eusocia (stat err: %v)", err)
	}

	histDir := filepath.Join(ws, ".eusocia", "history")
	store, err := history.NewStore(histDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	now := time.Now().UTC()
	for i := 0; i < 2; i++ {
		if _, err := store.RecordRun(eusocia.RunDiagnostic{
			PipelineID: "oversized",
			Status:     "domain_failed",
			StartedAt:  now.Format(time.RFC3339Nano),
			FinishedAt: now.Add(time.Second).Format(time.RFC3339Nano),
			Steps: []eusocia.StepDiagnostic{
				{NodeID: fmt.Sprintf("fail_%d", i), Kind: "buckley.worker", Model: "m-cheap", ClaimedLOC: 2100, Attempt: 1, Status: "domain_failed"},
				{NodeID: fmt.Sprintf("ok_%d", i), Kind: "buckley.worker", Model: "m-cheap", ClaimedLOC: 450, Attempt: 1, Status: "ok"},
			},
		}); err != nil {
			t.Fatalf("RecordRun: %v", err)
		}
	}

	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"explain", "--dir", ws, "--history-dir", histDir, eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("explain calibrated failed: %v", err)
	}
	if !strings.Contains(out.String(), "0% pass rate") || !strings.Contains(out.String(), "100%") {
		t.Fatalf("expected calibrated history pass rates in advisory:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"explain", "--dir", ws, "--history-dir", histDir, "--format", "json", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("explain calibrated json failed: %v", err)
	}
	var explainDoc map[string]any
	if err := json.Unmarshal(out.Bytes(), &explainDoc); err != nil {
		t.Fatalf("explain json unmarshal: %v\n%s", err, out.String())
	}
	advs, ok := explainDoc["sizing_advisories"].([]any)
	if !ok || len(advs) == 0 {
		t.Fatalf("expected non-empty sizing_advisories in JSON explain: %+v", explainDoc)
	}
}

func TestEusociaCLIEmitSlurmAndHandlersAndFaultPatchResume(t *testing.T) {
	ws := t.TempDir()
	slurmEus := filepath.Join(ws, "cluster.eus")
	if err := os.WriteFile(slurmEus, []byte(`
pipeline "train_eval" {
  shell "prep" {
    command = "echo ready"
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"emit", "--target", "slurm", slurmEus}, &out, &errBuf); err != nil {
		t.Fatalf("emit slurm failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "#SBATCH") {
		t.Fatalf("expected #SBATCH directives in slurm output:\n%s", out.String())
	}

	// canopy.plan + buckley.fw.exec local execution + --workspace-digest none
	pkgDir := filepath.Join(ws, "pkg", "mod1")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "mod.go"), []byte("package mod1\nfunc Ping() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	handlersEus := filepath.Join(ws, "handlers.eus")
	if err := os.WriteFile(handlersEus, []byte(`
pipeline "handlers_demo" {
  buckley.canopy.plan "plan_step" {
    path = "pkg/mod1"
    goal = "audit mod1"
  }
  buckley.fw.exec "gate_step" {
    after plan_step
    command = "printf fw_ok > fw_out.txt"
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"run", "--dir", ws, "--workspace-digest", "none", "--no-cache", handlersEus}, &out, &errBuf); err != nil {
		t.Fatalf("handlers run failed: %v (stderr: %s)", err, errBuf.String())
	}
	if got, err := os.ReadFile(filepath.Join(ws, "fw_out.txt")); err != nil || string(got) != "fw_ok" {
		t.Fatalf("fw_out.txt = (%q, %v), want fw_ok", string(got), err)
	}

	// Fault trap propagation -> durable waiting -> patched .eus -> resume --allow-patch.
	runsDir := filepath.Join(ws, "runs")
	histDir := filepath.Join(ws, "hist")
	faultEus := filepath.Join(ws, "fault_flow.eus")
	if err := os.WriteFile(faultEus, []byte(`
pipeline "fault_flow" {
  swarm "work" {
    model = "m-cheap"
    worker "w1" {
      resources = ["a.go"]
      initial_task = "fix a"
    }
  }
  shell "done" {
    after work
    command = "printf resumed_ok > done.txt"
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	prevRunner := eusociaSwarmRunner
	t.Cleanup(func() { eusociaSwarmRunner = prevRunner })
	attempt := 0
	eusociaSwarmRunner = func(ctx context.Context, wd string, params map[string]any) (*builtin.Result, error) {
		attempt++
		if attempt == 1 {
			return &builtin.Result{
				Success: false,
				Error:   "scope fault on pkg/extra.go",
				Data: map[string]any{
					"workers": []any{map[string]any{"id": "w1", "state": "faulted"}},
					"faults": []builtin.SwarmFaultDigest{{
						WorkerID:           "w1",
						Kind:               "scope_fault",
						Reason:             "needs pkg/extra.go",
						RequestedResources: []string{"pkg/extra.go"},
						PausedDependents:   []string{"w2"},
					}},
				},
			}, nil
		}
		return &builtin.Result{
			Success: true,
			Data: map[string]any{
				"workers": []any{map[string]any{"id": "w1", "state": "completed"}},
				"summary": "widened and completed",
			},
		}, nil
	}

	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"run", "--dir", ws, "--runs-dir", runsDir, "--history-dir", histDir, "--workspace-digest", "none", "--format", "json", faultEus}, &out, &errBuf); err != nil {
		t.Fatalf("fault run failed: %v (stderr: %s)", err, errBuf.String())
	}
	var faultRun struct {
		RunID    string `json:"run_id"`
		Status   string `json:"status"`
		WaitKind string `json:"wait_kind"`
	}
	if err := json.Unmarshal(out.Bytes(), &faultRun); err != nil || faultRun.Status != "waiting" || faultRun.WaitKind != "scope_fault" {
		t.Fatalf("fault run receipt = (%+v, %v)", faultRun, err)
	}
	jStore, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := jStore.LoadState(faultRun.RunID)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := st.Faults["root.fault_flow.work"]
	if !ok || rec.FaultKind != "scope_fault" || len(rec.Resources) != 1 || rec.Resources[0] != "pkg/extra.go" {
		t.Fatalf("recorded journal faults = %+v", st.Faults)
	}

	// Patch .eus (widening claim -> different SemanticPlanHash) and resume with --allow-patch.
	if err := os.WriteFile(faultEus, []byte(`
pipeline "fault_flow" {
  swarm "work" {
    model = "m-cheap"
    worker "w1" {
      resources = ["a.go", "pkg/extra.go"]
      initial_task = "fix a and extra"
    }
  }
  shell "done" {
    after work
    command = "printf resumed_ok > done.txt"
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if err := runEusociaCLI([]string{"resume", "--dir", ws, "--runs-dir", runsDir, "--history-dir", histDir, "--workspace-digest", "none", "--allow-patch", "--format", "json", faultRun.RunID, faultEus}, &out, &errBuf); err != nil {
		t.Fatalf("resume --allow-patch failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), `"succeeded": true`) {
		t.Fatalf("expected resume --allow-patch to succeed, got:\n%s", out.String())
	}
	if got, err := os.ReadFile(filepath.Join(ws, "done.txt")); err != nil || string(got) != "resumed_ok" {
		t.Fatalf("done.txt = (%q, %v), want resumed_ok", string(got), err)
	}
}

func TestRunEusociaCLI_HistorySupportsHistoryDir(t *testing.T) {
	histDir := t.TempDir()
	var out, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"history", "--history-dir", histDir, "--backend", "corkscrew", "--format", "json"}, &out, &errBuf); err != nil {
		t.Fatalf("eusocia history --history-dir failed: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), `"TotalRuns": 0`) {
		t.Fatalf("unexpected history JSON output:\n%s", out.String())
	}
}

func TestRecordSwarmEusociaJournal_VisibleInRunsAndStatus(t *testing.T) {
	runsDir := t.TempDir()
	workDir := t.TempDir()
	ir := &eusocia.IR{}
	started := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	finished := started.Add(3 * time.Second)
	result := &builtin.Result{
		Success: true,
		Data: map[string]any{
			"swarm_id": "swarm_journal_test_1",
			"cost":     map[string]any{"total_cost_usd": 0.0025},
			"workers": []map[string]any{
				{"id": "w_one", "state": "completed", "model": "openai/gpt-6-luna"},
				{"id": "w_two", "state": "completed", "model": "openai/gpt-6-luna"},
			},
		},
	}
	if err := recordSwarmEusociaJournal(runsDir, workDir, "journal_swarm", "test.eus", ir, nil, result, nil, started, finished); err != nil {
		t.Fatalf("recordSwarmEusociaJournal: %v", err)
	}

	var runsOut, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"runs", "--runs-dir", runsDir, "--format", "json"}, &runsOut, &errBuf); err != nil {
		t.Fatalf("eusocia runs: %v (stderr: %s)", err, errBuf.String())
	}
	var runs []journal.RunState
	if err := json.Unmarshal(runsOut.Bytes(), &runs); err != nil {
		t.Fatalf("decode runs JSON: %v\n%s", err, runsOut.String())
	}
	if len(runs) != 1 || runs[0].RunID != "swarm_journal_test_1" || runs[0].Status != "ok" {
		t.Fatalf("runs = %+v, want 1 ok run swarm_journal_test_1", runs)
	}
	if runs[0].TotalCostMicros != 2500 {
		t.Fatalf("TotalCostMicros = %d, want 2500", runs[0].TotalCostMicros)
	}

	var statusOut bytes.Buffer
	errBuf.Reset()
	if err := runEusociaCLI([]string{"status", "--runs-dir", runsDir, "--events", "--format", "json", "swarm_journal_test_1"}, &statusOut, &errBuf); err != nil {
		t.Fatalf("eusocia status: %v (stderr: %s)", err, errBuf.String())
	}
	if !strings.Contains(statusOut.String(), `"w_one"`) || !strings.Contains(statusOut.String(), `"w_two"`) || !strings.Contains(statusOut.String(), `"run_completed"`) {
		t.Fatalf("status JSON missing expected nodes/events:\n%s", statusOut.String())
	}
}
