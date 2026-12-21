package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEusociaConduct_DryRunTextAndJSON(t *testing.T) {
	dir := t.TempDir()
	eusPath := filepath.Join(dir, "plan.eus")
	src := `swarm "conduct_smoke" {
  model = "openai/gpt-6-luna"
  isolation = "overlay"
  promote_incremental = true
  verify_timeout_seconds = 420
  auto_continue_partials = true
  max_continuations = 1

  worker "w_one" {
    resources = ["pkg/a.go"]
    initial_task = "inspect a.go"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	var textOut, errOut bytes.Buffer
	if err := runEusociaCLI([]string{"conduct", "--dry-run", "--max-waves", "3", "--tournament-on-retry", "--verify-timeout-seconds", "300", eusPath}, &textOut, &errOut); err != nil {
		t.Fatalf("conduct --dry-run text: %v", err)
	}
	if !strings.Contains(textOut.String(), "max_waves=3") || !strings.Contains(textOut.String(), "tournament_on_retry=true") {
		t.Fatalf("unexpected text output: %s", textOut.String())
	}

	var jsonOut bytes.Buffer
	if err := runEusociaCLI([]string{"conduct", "--dry-run", "--format", "json", "--escalation-model", "openai/gpt-6.2-sol", eusPath}, &jsonOut, &errOut); err != nil {
		t.Fatalf("conduct --dry-run json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal json output: %v\n%s", err, jsonOut.String())
	}
	if payload["dry_run"] != true || payload["initial_workers"] != float64(1) || payload["escalation_model"] != "openai/gpt-6.2-sol" {
		t.Fatalf("unexpected json payload: %#v", payload)
	}
}

func TestEusociaConduct_ValidationErrors(t *testing.T) {
	dir := t.TempDir()
	eusPath := filepath.Join(dir, "plan.eus")
	if err := os.WriteFile(eusPath, []byte(`swarm "s" { worker "w" { initial_task = "hi" } }`), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"conduct", "--max-waves", "0", eusPath}, &out, &errBuf); err == nil {
		t.Fatal("expected error for --max-waves 0")
	}
	if err := runEusociaCLI([]string{"conduct", "--format", "xml", eusPath}, &out, &errBuf); err == nil {
		t.Fatal("expected error for invalid --format")
	}
	if err := runEusociaCLI([]string{"conduct", filepath.Join(dir, "missing.eus")}, &out, &errBuf); err == nil {
		t.Fatal("expected error for missing file")
	}
}
