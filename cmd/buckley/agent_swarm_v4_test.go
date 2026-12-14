package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia/compile"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
)

func TestAgentSwarmV4_PlanEntitySlicesAndFileSlicesFlag(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/v4plan\n\ngo 1.22\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "core"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "core", "core.go"), []byte(
		"package core\n\nfunc Alpha() int { return 1 }\nfunc Beta() int { return 2 }\n",
	), 0o644)

	t.Chdir(dir)

	// Default `agent swarm --plan` emits ::decl: entity slices in canonical .eus format.
	out, err := captureSwarmStdout(t, func() error {
		return runAgentSwarm([]string{"--plan", "--goal", "entity refactor", "--targets", "pkg/core/core.go", "--max-entities", "1", "--isolation", "cell", "--effort", "off"})
	})
	if err != nil {
		t.Fatalf("agent swarm --plan failed: %v", err)
	}
	if formatted, ferr := compile.CheckFormat([]byte(out)); ferr != nil || !formatted {
		t.Fatalf("plan output not canonically formatted (%v, formatted=%v):\n%s", ferr, formatted, out)
	}
	compiled, err := pkgeusocia.CompileSwarm("plan.eus", []byte(out), pkgeusocia.CompileOptions{CheckClaims: true})
	if err != nil {
		t.Fatalf("compile plan .eus: %v\n%s", err, out)
	}
	if compiled.Params["isolation"] != "cell" || compiled.Params["effort"] != "off" {
		t.Fatalf("expected isolation=cell effort=off, got %#v", compiled.Params)
	}
	workers := compiled.Params["workers"].([]any)
	if len(workers) != 2 {
		t.Fatalf("entity plan workers = %d, want 2 (%+v)", len(workers), workers)
	}
	if !strings.Contains(out, "::decl:") {
		t.Fatalf("expected ::decl: entity locks in default plan output:\n%s", out)
	}

	// `agent swarm plan --file-slices -o FILE` falls back to whole-file slices and writes .eus to disk.
	planFile := filepath.Join(t.TempDir(), "wave.eus")
	_, err = captureSwarmStdout(t, func() error {
		return runAgentSwarm([]string{"plan", "--file-slices", "--goal", "file refactor", "--targets", "pkg/core/core.go", "-o", planFile})
	})
	if err != nil {
		t.Fatalf("agent swarm plan --file-slices failed: %v", err)
	}
	outBytes, rerr := os.ReadFile(planFile)
	if rerr != nil {
		t.Fatalf("read plan file: %v", rerr)
	}
	outFiles := string(outBytes)
	fileCompiled, err := pkgeusocia.CompileSwarm(planFile, outBytes, pkgeusocia.CompileOptions{CheckClaims: true})
	if err != nil {
		t.Fatalf("compile file plan .eus: %v\n%s", err, outFiles)
	}
	fileWorkers := fileCompiled.Params["workers"].([]any)
	if len(fileWorkers) != 1 || strings.Contains(outFiles, "::decl:") {
		t.Fatalf("expected single whole-file worker without ::decl:, got:\n%s", outFiles)
	}
}

func TestAgentSwarmV4_DashboardTextAndJSON(t *testing.T) {
	workDir := t.TempDir()
	ctlRoot := t.TempDir()
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", ctlRoot)

	swarmDir := filepath.Join(ctlRoot, "sw_dash")
	if err := os.MkdirAll(swarmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rawSnap := []byte(`{
		"swarm_id": "sw_dash",
		"state": "running",
		"workers": [
			{"index": 0, "id": "w1", "state": "completed", "attempts": 1, "model": "ember"},
			{"index": 1, "id": "w2", "state": "running", "attempts": 1, "model": "ember"}
		]
	}`)
	if err := os.WriteFile(filepath.Join(swarmDir, "state.json"), rawSnap, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(swarmDir, "events.jsonl"), []byte(`{"timestamp":"2026-12-13T12:00:00Z","type":"worker.launched","worker_id":"w2","message":"started"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := captureSwarmStdout(t, func() error {
		return runSwarmCtlDashboard(workDir, []string{"sw_dash", "--json"})
	})
	if err != nil {
		t.Fatalf("dashboard --json failed: %v", err)
	}
	var payload struct {
		Summary map[string]int `json:"summary"`
		Events  []any          `json:"events"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("decode dashboard json: %v\n%s", err, out)
	}
	if payload.Summary["total"] != 2 || payload.Summary["completed"] != 1 || payload.Summary["running"] != 1 || len(payload.Events) != 1 {
		t.Fatalf("unexpected dashboard payload: %+v", payload)
	}

	textOut, err := captureSwarmStdout(t, func() error {
		return runSwarmCtlDashboard(workDir, []string{"sw_dash"})
	})
	if err != nil {
		t.Fatalf("dashboard text failed: %v", err)
	}
	if !strings.Contains(textOut, "Dashboard: sw_dash") || !strings.Contains(textOut, "Recent Events:") {
		t.Fatalf("unexpected dashboard text:\n%s", textOut)
	}
}

func captureSwarmStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = old

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	_ = r.Close()
	return buf.String(), runErr
}
