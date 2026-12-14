package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

	// emit --target buckley-swarm-json
	out.Reset()
	errBuf.Reset()
	swarmJSONPath := filepath.Join(tmp, "swarm.json")
	if err := runEusociaCLI([]string{"emit", "--target", "buckley-swarm-json", "-o", swarmJSONPath, eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("emit buckley-swarm-json failed: %v (stderr: %s)", err, errBuf.String())
	}
	emittedJSON, err := os.ReadFile(swarmJSONPath)
	if err != nil || !strings.Contains(string(emittedJSON), `"workers"`) {
		t.Fatalf("expected emitted swarm JSON, got %q, %v", string(emittedJSON), err)
	}

	// migrate
	out.Reset()
	migratedPath := filepath.Join(tmp, "migrated.eus")
	if err := runEusociaCLI([]string{"migrate", "-o", migratedPath, swarmJSONPath}, &out, &errBuf); err != nil {
		t.Fatalf("migrate failed: %v", err)
	}
	if err := runEusociaCLI([]string{"check", migratedPath}, &out, &errBuf); err != nil {
		t.Fatalf("check migrated failed: %v", err)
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
