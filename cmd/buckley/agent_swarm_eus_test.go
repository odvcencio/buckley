package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/history"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestAgentSwarmEusCompileAndHistory(t *testing.T) {
	workDir := t.TempDir()
	eusSrc := []byte(`
param shared_file: string = "pkg/a/x.go"

swarm "cli-wave" {
  model = "openrouter/meta/muse-ember-1.1:free"
  max_concurrency = 2

  worker "a" {
    role = "implementer"
    resources = [shared_file]
    initial_task = "first"
  }
  worker "b" {
    after a
    role = "implementer"
    resources = [shared_file]
    initial_task = "second"
  }
}
`)
	params, compiled, err := compileSwarmRequest("wave.eus", eusSrc, false, workDir, map[string]eusocia.Value{
		"shared_file": {Kind: eusocia.ValueString, String: "pkg/a/y.go"},
	})
	if err != nil {
		t.Fatalf("compileSwarmRequest(.eus): %v", err)
	}
	if compiled == nil || compiled.IR == nil {
		t.Fatal("expected compiled Result with IR for .eus input")
	}
	workers, ok := params["workers"].([]any)
	if !ok || len(workers) != 2 {
		t.Fatalf("workers = %#v, want 2 workers", params["workers"])
	}
	w0 := workers[0].(map[string]any)
	if resList := w0["resources"].([]any); len(resList) != 1 || resList[0] != "pkg/a/y.go" {
		t.Fatalf("expected bound param resource pkg/a/y.go, got %#v", resList)
	}

	// Overlapping parallel workers fail claim checks cleanly.
	badEus := []byte(`
swarm "bad" {
  worker "a" { resources = ["pkg/a/x.go"] initial_task = "one" }
  worker "b" { resources = ["pkg/a/x.go"] initial_task = "two" }
}
`)
	if _, _, err := compileSwarmRequest("bad.eus", badEus, false, workDir, nil); err == nil || !strings.Contains(err.Error(), "BUC1101") {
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
	if _, _, err := compileSwarmRequest("old.eus", sunsetEus, false, workDir, nil); err == nil || !strings.Contains(err.Error(), "EUS1702") {
		t.Fatalf("expected EUS1702 error without allowSunset, got %v", err)
	}
	if _, _, err := compileSwarmRequest("old.eus", sunsetEus, true, workDir, nil); err != nil {
		t.Fatalf("expected allowSunset=true to pass, got %v", err)
	}

	// Raw JSON input is explicitly rejected.
	if _, _, err := compileSwarmRequest("req.json", []byte(`{"workers":[{"initial_task":"hi","model":"m"}]}`), false, workDir, nil); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Fatalf("expected JSON rejection error, got %v", err)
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
	if err := recordSwarmEusociaHistory(workDir, filepath.Join(workDir, "wave.eus"), compiled.IR, res, nil, start, time.Now()); err != nil {
		t.Fatalf("recordSwarmEusociaHistory: %v", err)
	}

	store, err := history.NewStore(filepath.Join(workDir, ".eusocia", "history"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	q, err := store.Query(history.QueryFilter{PipelineID: pkgeusocia.PipelineName(compiled.IR, "wave.eus")})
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

func TestValidateSwarmEnvelopeAndBridgeHygieneWave4(t *testing.T) {
	params, err := validateSwarmEnvelope(map[string]any{
		"workers":           []any{},
		"timeout_seconds":   float64(30),
		"max_concurrency":   float64(4),
		"strategy":          "Tournament",
		"tournament_n":      3,
		"tournament_models": []any{"m-a", "m-b"},
		"verify_mode":       "Adversarial",
		"turn_window":       8,
		"fold_tool_calls":   10,
		"on_scope_fault":    "Escalate",
	})
	if err != nil {
		t.Fatalf("validateSwarmEnvelope valid combinators: %v", err)
	}
	if params["strategy"] != "tournament" || params["verify_mode"] != "adversarial" ||
		params["context_fold_tool_calls"] != 10 || params["on_scope_fault"] != "escalate" {
		t.Fatalf("normalized combinator params = %+v", params)
	}

	if batchParams, err := validateSwarmEnvelope(map[string]any{
		"workers":     []any{},
		"verify_mode": "Batch",
	}); err != nil || batchParams["verify_mode"] != "batch" {
		t.Fatalf("expected batch verify_mode to pass, got params=%+v err=%v", batchParams, err)
	}

	for name, env := range map[string]map[string]any{
		"neg_timeout":     {"workers": []any{}, "timeout_seconds": -1.0},
		"nan_timeout":     {"workers": []any{}, "timeout_seconds": math.NaN()},
		"inf_timeout":     {"workers": []any{}, "timeout_seconds": math.Inf(1)},
		"frac_concur":     {"workers": []any{}, "max_concurrency": 2.5},
		"neg_concur":      {"workers": []any{}, "max_concurrency": -1},
		"bad_strategy":    {"workers": []any{}, "strategy": "random"},
		"bad_verify_mode": {"workers": []any{}, "verify_mode": "chaos"},
		"bad_fault_mode":  {"workers": []any{}, "on_scope_fault": "ignore"},
		"bad_tourn_n":     {"workers": []any{}, "tournament_n": 9},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := validateSwarmEnvelope(env); err == nil {
				t.Fatalf("expected validation error for %s", name)
			}
		})
	}

	models := extractSwarmModels(map[string]any{
		"model":             "m-top",
		"fallback_model":    "openrouter/deepseek/deepseek-v4.1-flash-1214",
		"tournament_models": []string{"m-t1", "m-top"},
		"workers": []any{
			map[string]any{
				"model":             "m-w1",
				"tournament_models": []any{"m-t2", "m-t1"},
			},
		},
	})
	wantModels := []string{"m-top", "openrouter/deepseek/deepseek-v4.1-flash-1214", "m-t1", "m-w1", "m-t2"}
	if !reflect.DeepEqual(models, wantModels) {
		t.Fatalf("extractSwarmModels = %v, want %v", models, wantModels)
	}

	// Negative cost clamping & explicit cost_known: false preservation.
	if got := eusSwarmCostMicros(map[string]any{"cost_usd": -1.25}); got != 0 {
		t.Fatalf("negative cost_usd micros = %d, want 0", got)
	}
	if usd, known := swarmDataCostUSD(map[string]any{
		"cost":     map[string]any{"total_cost_usd": 0.05, "cost_known": false},
		"cost_usd": 0.99,
	}); known || usd != 0.05 {
		t.Fatalf("explicit cost_known=false = (usd=%v, known=%v), want (0.05, false)", usd, known)
	}

	// Evidence ref deduplication and whitespace/empty trimming.
	refs := eusSwarmEvidenceRefs(map[string]any{
		"evidence_refs": []any{" ev-1 ", "", "ev-2", "ev-1", "   "},
	})
	if !reflect.DeepEqual(refs, []string{"ev-1", "ev-2"}) {
		t.Fatalf("eusSwarmEvidenceRefs = %v, want [ev-1 ev-2]", refs)
	}
}

func TestSwarmWorkerProfilesCLIAndEnvelope(t *testing.T) {
	params, err := validateSwarmEnvelope(map[string]any{
		"workers": []any{},
		"profile": "Scout",
	})
	if err != nil {
		t.Fatalf("validateSwarmEnvelope(profile=Scout): %v", err)
	}
	if params["profile"] != "recon" {
		t.Fatalf("normalized profile = %#v, want recon", params["profile"])
	}
	if _, err := validateSwarmEnvelope(map[string]any{"workers": []any{}, "profile": "bogus"}); err == nil {
		t.Fatal("expected error for unknown envelope profile")
	}

	var buf bytes.Buffer
	if err := runSwarmCtlProfilesTo(nil, &buf); err != nil {
		t.Fatalf("runSwarmCtlProfilesTo(all): %v", err)
	}
	for _, want := range []string{"recon", "planner", "implementer", "tester", "auditor", "debugger", "docs"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("profiles table missing %q:\n%s", want, buf.String())
		}
	}

	buf.Reset()
	if err := runSwarmCtlProfilesTo([]string{"--json", "architect"}, &buf); err != nil {
		t.Fatalf("runSwarmCtlProfilesTo(--json architect): %v", err)
	}
	var prof pkgeusocia.WorkerProfile
	if err := json.Unmarshal(buf.Bytes(), &prof); err != nil || prof.Name != "planner" || prof.WriteScope != pkgeusocia.ProfileWriteEUS {
		t.Fatalf("single profile JSON = (%+v, %v)", prof, err)
	}

	// runSwarmCtlPlan --profile recon emits profile = "recon" and overlay = false.
	planWS := t.TempDir()
	if err := os.MkdirAll(filepath.Join(planWS, "pkg", "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(planWS, "pkg", "demo", "x.go"), []byte("package demo\nfunc X() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outEUS := filepath.Join(planWS, "recon.eus")
	if err := runSwarmCtlPlan(planWS, []string{"--dir", planWS, "--profile", "recon", "--targets", "pkg/demo", "--output", outEUS}); err != nil {
		t.Fatalf("runSwarmCtlPlan(--profile recon): %v", err)
	}
	eusBytes, err := os.ReadFile(outEUS)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(eusBytes), `profile = "recon"`) || !strings.Contains(string(eusBytes), `overlay = false`) {
		t.Fatalf("unexpected recon plan output:\n%s", string(eusBytes))
	}
}

func TestValidateSwarmEnvelope_CellGatewayFields(t *testing.T) {
	params, err := validateSwarmEnvelope(map[string]any{
		"workers":           []any{map[string]any{"initial_task": "probe"}},
		"isolation":         "cell",
		"egress":            "gateway",
		"network_allowlist": []any{},
		"gateway_rules":     []any{map[string]any{"host": "api.example.com", "scheme": "https"}},
		"image":             "alpine:latest",
		"secrets":           []any{"OPENAI_API_KEY"},
	})
	if err != nil {
		t.Fatalf("validateSwarmEnvelope valid cell gateway fields: %v", err)
	}
	if params["egress"] != "gateway" {
		t.Fatalf("egress = %#v, want gateway", params["egress"])
	}
	allowlist, ok := params["network_allowlist"].([]string)
	if !ok || len(allowlist) != 0 {
		t.Fatalf("network_allowlist = %#v, want empty []string", params["network_allowlist"])
	}
	if params["image"] != "alpine:latest" {
		t.Fatalf("image = %#v, want alpine:latest", params["image"])
	}
	if _, err := validateSwarmEnvelope(map[string]any{
		"workers": []any{},
		"egress":  "bogus",
	}); err == nil {
		t.Fatal("expected error for invalid egress mode")
	}

	eusSrc := `swarm "cell_gw" {
  model = "openai/gpt-6-luna"
  execution_mode = "inproc"
  isolation = "cell"
  egress = "gateway"
  network_allowlist = []
  worker "w1" {
    resources = ["pkg/scratch/test.go"]
    initial_task = "check"
  }
}`
	compiled, err := pkgeusocia.CompileSwarm("cell_gw.eus", []byte(eusSrc), pkgeusocia.CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarm: %v", err)
	}
	validated, err := validateSwarmEnvelope(compiled.Params)
	if err != nil {
		t.Fatalf("validateSwarmEnvelope(compiled .eus): %v", err)
	}
	if validated["egress"] != "gateway" {
		t.Fatalf("compiled egress = %#v, want gateway", validated["egress"])
	}
}
