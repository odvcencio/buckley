package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/history"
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
