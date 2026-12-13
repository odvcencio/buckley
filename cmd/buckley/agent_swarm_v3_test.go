package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSwarmParams_V3Fields(t *testing.T) {
	payload := []byte(`{
		"max_concurrency": 12,
		"max_verify_concurrency": 4,
		"dry_run": true,
		"scratch": false,
		"promote_by_initiative": true,
		"auto_context": "auto",
		"model_pool": ["m-fast-1", "m-fast-2"],
		"worker_defaults": {"role": "scout", "max_model_requests": 8},
		"workers": [
			{"id": "w1", "initiative": "core", "initial_task": "inspect"}
		]
	}`)
	params, err := parseSwarmParams(payload)
	if err != nil {
		t.Fatalf("parseSwarmParams: %v", err)
	}
	if params["dry_run"] != true {
		t.Fatalf("dry_run = %v, want true", params["dry_run"])
	}
	if params["scratch"] != false {
		t.Fatalf("scratch = %v, want false", params["scratch"])
	}
	if params["max_verify_concurrency"] != 4 {
		t.Fatalf("max_verify_concurrency = %v, want 4", params["max_verify_concurrency"])
	}
	if params["promote_by_initiative"] != true {
		t.Fatalf("promote_by_initiative = %v, want true", params["promote_by_initiative"])
	}
	if params["auto_context"] != "auto" {
		t.Fatalf("auto_context = %v, want auto", params["auto_context"])
	}
	pool, ok := params["model_pool"].([]string)
	if !ok || len(pool) != 2 || pool[0] != "m-fast-1" {
		t.Fatalf("model_pool = %#v", params["model_pool"])
	}
	if _, ok := params["worker_defaults"].(map[string]any); !ok {
		t.Fatalf("worker_defaults = %#v", params["worker_defaults"])
	}

	bad := []byte(`{"max_verify_concurrency": -1, "workers": [{"model": "m", "initial_task": "x"}]}`)
	if _, err := parseSwarmParams(bad); err == nil {
		t.Fatal("expected error for negative max_verify_concurrency")
	}
}

func TestIsSwarmControlSubcommand_V3(t *testing.T) {
	for _, sub := range []string{"list", "status", "watch", "wait", "steer", "enrich", "redirect", "recall", "pause", "resume", "add", "abort", "plan", "diff", "scratch", "grant-scope"} {
		if !isSwarmControlSubcommand(sub) {
			t.Fatalf("expected %q to be a swarm control subcommand", sub)
		}
	}
	if isSwarmControlSubcommand("unknown-sub") {
		t.Fatal("unexpected true for unknown-sub")
	}
}

func TestRunAgentSwarm_DryRunAndNoScratchFlags(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	reqPath := filepath.Join(t.TempDir(), "swarm.json")
	req := `{
		"workers": [
			{"id": "w1", "model": "m1", "initial_task": "task one"}
		]
	}`
	if err := os.WriteFile(reqPath, []byte(req), 0o600); err != nil {
		t.Fatal(err)
	}

	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := runAgentSwarm([]string{"--dry-run", "--no-scratch", "--max-verify-concurrency", "2", "--promote-by-initiative", "--file", reqPath})
	_ = w.Close()
	os.Stdout = origStdout
	if runErr != nil {
		t.Fatalf("runAgentSwarm: %v", runErr)
	}
	buf := make([]byte, 16*1024)
	n, _ := r.Read(buf)
	_ = r.Close()
	out := string(buf[:n])
	if !strings.Contains(out, `"dry_run":true`) || !strings.Contains(out, `"scratch_enabled":false`) || !strings.Contains(out, `"max_verify_concurrency":2`) {
		t.Fatalf("unexpected dry-run stdout: %s", out)
	}
}
