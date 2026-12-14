package eusocia

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"m31labs.dev/buckley/pkg/overlay"
)

func semanticValueEqual(t *testing.T, path string, a, b any) {
	t.Helper()
	if !semanticEqual(a, b) {
		t.Fatalf("semantic mismatch at %s:\ngot:  %#v\nwant: %#v", path, a, b)
	}
}

func semanticEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch va := a.(type) {
	case bool:
		vb, ok := b.(bool)
		return ok && va == vb
	case string:
		vb, ok := b.(string)
		return ok && va == vb
	case int:
		return numberEqual(float64(va), b)
	case int64:
		return numberEqual(float64(va), b)
	case float64:
		return numberEqual(va, b)
	case []string:
		return sliceEqual(va, b)
	case []any:
		return anySliceEqual(va, b)
	case []map[string]any:
		vb, ok := b.([]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for i := range va {
			if !semanticEqual(va[i], vb[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		vb, ok := b.(map[string]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for k, valA := range va {
			valB, exists := vb[k]
			if !exists {
				return false
			}
			if !semanticEqual(valA, valB) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(a, b)
	}
}

func numberEqual(fa float64, b any) bool {
	switch vb := b.(type) {
	case int:
		return math.Abs(fa-float64(vb)) <= 1e-12
	case int64:
		return math.Abs(fa-float64(vb)) <= 1e-12
	case float64:
		return math.Abs(fa-vb) <= 1e-12
	default:
		return false
	}
}

func sliceEqual(va []string, b any) bool {
	switch vb := b.(type) {
	case []string:
		return reflect.DeepEqual(va, vb)
	case []any:
		if len(va) != len(vb) {
			return false
		}
		for i := range va {
			s, ok := vb[i].(string)
			if !ok || s != va[i] {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func anySliceEqual(va []any, b any) bool {
	switch vb := b.(type) {
	case []any:
		if len(va) != len(vb) {
			return false
		}
		for i := range va {
			if !semanticEqual(va[i], vb[i]) {
				return false
			}
		}
		return true
	case []string:
		return sliceEqual(vb, va)
	default:
		return false
	}
}

func TestRenderAndCompileSwarmRoundTripAllFieldsAndEdgeCases(t *testing.T) {
	want := map[string]any{
		"action":                 "swarm",
		"timeout_seconds":        int64(600),
		"max_concurrency":        int64(3),
		"economy":                false,
		"model":                  "openrouter/meta/muse-ember-1.1:free",
		"effort":                 "medium",
		"verification_command":   "go test ./...",
		"overlay":                true,
		"hydrate":                "auto",
		"isolation":              "cell",
		"execution_mode":         "inproc",
		"verification_wrapper":   "local-heavy",
		"swarm_id":               "swarm_test_roundtrip",
		"handoff":                true,
		"max_retries":            int64(0),
		"fallback_model":         "openrouter/qwen/qwen3-coder:free",
		"auto_repair":            false,
		"repair_model":           "openrouter/meta/muse-ember-1.1:free",
		"max_repair_attempts":    int64(1),
		"commit_policy":          "completed",
		"pause_after":            []any{"alpha"},
		"progress":               true,
		"auto_commit":            false,
		"commit_push":            false,
		"worker_defaults": map[string]any{
			"model":              "openrouter/meta/muse-ember-1.1:free",
			"effort":             "low",
			"max_model_requests": int64(12),
		},
		"dry_run":                  true,
		"scratch":                  false,
		"max_verify_concurrency":   int64(1),
		"model_pool":               []any{"m1", "m2"},
		"promote_by_initiative":    true,
		"auto_context":             true,
		"quality_gates":            []any{map[string]any{"name": "vet", "command": "go vet ./...", "timeout_seconds": int64(60), "required": true}},
		"bisect_on_verify_failure": true,
		"allow_self_spawn":         false,
		"workers": []any{
			map[string]any{
				"id":                   "alpha",
				"initial_task":         "Line 1 with \"quotes\" and `backticks` and λ Unicode\nLine 2 preserves indent:\n  - bullet",
				"model":                "m-alpha",
				"effort":               "off",
				"allowed_tools":        []any{},
				"max_model_requests":   int64(0),
				"max_tool_calls":       int64(20),
				"max_cost_usd":         0.25,
				"timeout_seconds":      int64(120),
				"resources":            []any{"pkg/a/one.go"},
				"verification_command": "go test ./pkg/a",
				"isolation":            "cell",
				"depends_on":           []any{},
				"hydrate":              false,
				"role":                 "implementer",
				"gate":                 nil,
				"handoff":              false,
				"max_retries":          int64(2),
				"fallback_model":       nil,
				"pause_before":         false,
				"auto_commit":          true,
				"initiative":           "core",
				"auto_context":         false,
				"race_models":          []any{"r1", "r2"},
			},
			map[string]any{
				"id":           "beta",
				"depends_on":   []any{"alpha"},
				"resources":    []any{"pkg/b/two.go"},
				"initial_task": "Trailing newline and quote check\"\n",
			},
			map[string]any{
				"id":           "w-1",
				"depends_on":   []any{"defaults", "alpha"},
				"resources":    []any{"pkg/c/three.go"},
				"initial_task": "Contains \"\"\"triple\"\"\" quotes\nand backslash\\",
			},
			map[string]any{
				"id":           "defaults",
				"depends_on":   []any{"alpha"},
				"resources":    []any{"pkg/d/four.go"},
				"initial_task": "Keyword worker identifier",
			},
			map[string]any{
				"resources":    []any{"pkg/e/five.go"},
				"initial_task": "Anonymous worker with no id",
			},
		},
	}

	eusBytes, err := RenderSwarmEUS("roundtrip", want)
	if err != nil {
		t.Fatalf("RenderSwarmEUS: %v", err)
	}
	okFmt, err := compile.CheckFormat(eusBytes)
	if err != nil || !okFmt {
		t.Fatalf("CheckFormat failed (%v, formatted=%v):\n%s", err, okFmt, string(eusBytes))
	}
	eusStr := string(eusBytes)
	if !strings.Contains(eusStr, "after alpha\n") {
		t.Fatalf("expected idiomatic `after alpha` in rendered .eus:\n%s", eusStr)
	}
	if !strings.Contains(eusStr, `depends_on = ["defaults", "alpha"]`) {
		t.Fatalf("expected keyword dep `defaults` to remain depends_on list:\n%s", eusStr)
	}
	if !strings.Contains(eusStr, "worker {\n") {
		t.Fatalf("expected anonymous worker block without label:\n%s", eusStr)
	}

	compiled, err := CompileSwarm("roundtrip.eus", eusBytes, CompileOptions{CheckClaims: true})
	if err != nil {
		t.Fatalf("CompileSwarm: %v\nEUS:\n%s", err, eusStr)
	}
	if !compiled.HasSwarm {
		t.Fatal("expected HasSwarm=true")
	}

	semanticValueEqual(t, "root", compiled.Params, want)

	// Re-verify explicit presence distinctions: false/0/null/[] were NOT dropped.
	workers := compiled.Params["workers"].([]any)
	alpha := workers[0].(map[string]any)
	if v, ok := alpha["gate"]; !ok || v != nil {
		t.Errorf("alpha.gate = %v (present=%v), want explicit null", v, ok)
	}
	if _, hasGate := workers[1].(map[string]any)["gate"]; hasGate {
		t.Errorf("beta.gate should remain omitted")
	}
	if _, hasID := workers[4].(map[string]any)["id"]; hasID {
		t.Errorf("anonymous worker should not synthesize id")
	}
}

func TestRenderPlanEUSRoundTrip(t *testing.T) {
	plan := overlay.SwarmPlan{
		Action:         "swarm",
		Model:          "openrouter/meta/muse-ember-1.1:free",
		Effort:         "off",
		Isolation:      "cell",
		MaxConcurrency: 4,
		Overlay:        true,
		Hydrate:        true,
		Workers: []overlay.PlannedWorker{
			{
				ID:                  "w1_1_pkg_a",
				Resources:           []string{"pkg/a/core.go::decl:Alpha", "pkg/a/core.go::decl:Beta"},
				InitialTask:         "Update Alpha & Beta",
				VerificationCommand: "go test ./pkg/a",
				Hydrate:             true,
			},
			{
				ID:                  "w2_1_cmd_app",
				DependsOn:           []string{"w1_1_pkg_a"},
				Resources:           []string{"cmd/app/main.go"},
				InitialTask:         "Wire caller to updated pkg/a",
				VerificationCommand: "go test ./cmd/app",
				Hydrate:             true,
			},
		},
		Waves: [][]string{{"w1_1_pkg_a"}, {"w2_1_cmd_app"}},
	}

	eusBytes, err := RenderPlanEUS(plan)
	if err != nil {
		t.Fatalf("RenderPlanEUS: %v", err)
	}
	okFmt, err := compile.CheckFormat(eusBytes)
	if err != nil || !okFmt {
		t.Fatalf("CheckFormat failed (%v, ok=%v):\n%s", err, okFmt, string(eusBytes))
	}
	eusStr := string(eusBytes)
	if !strings.Contains(eusStr, "after w1_1_pkg_a") || !strings.Contains(eusStr, `isolation = "cell"`) || !strings.Contains(eusStr, `effort = "off"`) {
		t.Fatalf("rendered plan missing expected fields:\n%s", eusStr)
	}

	res, err := CompileSwarm("plan.eus", eusBytes, CompileOptions{CheckClaims: true})
	if err != nil {
		t.Fatalf("CompileSwarm(plan.eus): %v\n%s", err, eusStr)
	}
	if res.Params["isolation"] != "cell" || res.Params["effort"] != "off" {
		t.Fatalf("compiled plan isolation=%v effort=%v", res.Params["isolation"], res.Params["effort"])
	}
	workers := res.Params["workers"].([]any)
	if len(workers) != 2 {
		t.Fatalf("workers = %d, want 2", len(workers))
	}
	w1 := workers[1].(map[string]any)
	deps := w1["depends_on"].([]any)
	if len(deps) != 1 || deps[0] != "w1_1_pkg_a" {
		t.Fatalf("w1 depends_on = %#v", deps)
	}
}

func TestCompileWorkersStandaloneAndSwarmAndRejectJSON(t *testing.T) {
	standalone := `
worker "extra_a" {
  role = "implementer"
  resources = ["pkg/x/a.go"]
  initial_task = "first standalone"
}
worker "extra_b" {
  after extra_a
  role = "implementer"
  resources = ["pkg/x/a.go"]
  initial_task = "second standalone"
}
`
	ws, _, _, err := CompileWorkers("workers.eus", []byte(standalone), CompileOptions{CheckClaims: true})
	if err != nil {
		t.Fatalf("CompileWorkers standalone: %v", err)
	}
	if len(ws) != 2 || ws[0]["id"] != "extra_a" || ws[1]["id"] != "extra_b" {
		t.Fatalf("unexpected standalone workers: %#v", ws)
	}

	// Standalone worker file must NOT satisfy CompileSwarm.
	if _, err := CompileSwarm("workers.eus", []byte(standalone), CompileOptions{}); err == nil || !strings.Contains(err.Error(), "swarm {") {
		t.Fatalf("expected CompileSwarm to require swarm block, got %v", err)
	}

	// JSON inputs must be rejected explicitly by both entry points.
	if _, err := CompileSwarm("req.json", []byte(`{"workers":[]}`), CompileOptions{}); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Fatalf("expected JSON rejection from CompileSwarm, got %v", err)
	}
	if _, _, _, err := CompileWorkers("w.json", []byte(`[{"initial_task":"x"}]`), CompileOptions{}); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Fatalf("expected JSON rejection from CompileWorkers, got %v", err)
	}
}

func TestCompileIdiomaticControlsParamsAndDefaults(t *testing.T) {
	src := `
param target_pkg: string = "pkg/a/x.go"
param max_c: int = 2

swarm "idiomatic" {
  concurrency = max_c
  timeout = 5m
  retry 1

  defaults "worker" {
    model = "openrouter/meta/muse-ember-1.1:free"
    timeout = 90s
    budget = $0.50
  }

  worker "scout" {
    role = "scout"
    resources = [target_pkg]
    initial_task = "inspect"
  }

  worker "impl" {
    after scout
    timeout_seconds = 45
    resources = [target_pkg]
    initial_task = "implement"
  }
}
`
	res, err := CompileSwarm("idiomatic.eus", []byte(src), CompileOptions{
		CheckClaims: true,
		Params: map[string]eusocia.Value{
			"target_pkg": {Kind: eusocia.ValueString, String: "pkg/b/y.go"},
		},
	})
	if err != nil {
		t.Fatalf("CompileSwarm: %v", err)
	}
	if got := PipelineName(res.IR, "idiomatic.eus"); got != "idiomatic" {
		t.Errorf("PipelineName = %q, want idiomatic", got)
	}

	doc := res.Params
	if doc["max_concurrency"] != int64(2) || doc["timeout_seconds"] != int64(300) || doc["max_retries"] != int64(1) {
		t.Errorf("swarm control lowering mismatch: %+v", doc)
	}
	if _, bad := doc["timeout"]; bad {
		t.Errorf("raw alias timeout must not be emitted into Buckley params")
	}

	workers := doc["workers"].([]any)
	w0 := workers[0].(map[string]any)
	w1 := workers[1].(map[string]any)
	if w0["model"] != "openrouter/meta/muse-ember-1.1:free" || w0["timeout_seconds"] != int64(90) || w0["max_cost_usd"] != 0.5 {
		t.Errorf("w0 defaults/controls = %+v", w0)
	}
	if w0Res := w0["resources"].([]any); len(w0Res) != 1 || w0Res[0] != "pkg/b/y.go" {
		t.Errorf("expected bound param target_pkg = pkg/b/y.go, got %#v", w0Res)
	}
	if w1["timeout_seconds"] != int64(45) {
		t.Errorf("explicit timeout_seconds should override defaults timeout: got %v", w1["timeout_seconds"])
	}
	deps := w1["depends_on"].([]any)
	if len(deps) != 1 || deps[0] != "scout" {
		t.Errorf("w1 depends_on = %+v, want [scout]", deps)
	}
}

func TestSunsetGateEUS1702(t *testing.T) {
	src := `
lifecycle {
  status = "sunset"
  reason = "replaced by v2.eus"
}
swarm "legacy" {
  worker "w" {
    initial_task = "noop"
  }
}
`
	res, err := CompileSwarm("legacy.eus", []byte(src), CompileOptions{})
	if err == nil {
		t.Fatal("expected EUS1702 error without AllowSunset")
	}
	var has1702 bool
	for _, d := range res.Diagnostics {
		if d.Code == "EUS1702" && d.Severity == eusocia.SeverityError {
			has1702 = true
		}
	}
	if !has1702 {
		t.Fatalf("expected EUS1702 error diagnostic, got %+v", res.Diagnostics)
	}

	resOK, err := CompileSwarm("legacy.eus", []byte(src), CompileOptions{AllowSunset: true})
	if err != nil {
		t.Fatalf("expected AllowSunset: true to succeed, got %v", err)
	}
	if len(resOK.Params) == 0 {
		t.Fatal("expected compiled params")
	}
}

func TestCheckClaimsMatrix(t *testing.T) {
	hasCode := func(diags []eusocia.Diagnostic, code string, sev eusocia.Severity) bool {
		for _, d := range diags {
			if d.Code == code && d.Severity == sev {
				return true
			}
		}
		return false
	}

	dupID := []any{
		map[string]any{"id": "a", "resources": []any{"pkg/x/a.go"}},
		map[string]any{"id": "a", "resources": []any{"pkg/x/b.go"}},
	}
	if diags := CheckClaims(dupID); !hasCode(diags, "BUC1001", eusocia.SeverityError) {
		t.Errorf("expected BUC1001, got %+v", diags)
	}

	unknownDep := []any{
		map[string]any{"id": "a", "depends_on": []any{"missing"}},
	}
	if diags := CheckClaims(unknownDep); !hasCode(diags, "BUC1002", eusocia.SeverityError) {
		t.Errorf("expected BUC1002, got %+v", diags)
	}

	wholeOverlap := []any{
		map[string]any{"id": "a", "resources": []any{"pkg/x/a.go"}},
		map[string]any{"id": "b", "resources": []any{"pkg/x/a.go"}},
	}
	if diags := CheckClaims(wholeOverlap); !hasCode(diags, "BUC1101", eusocia.SeverityError) {
		t.Errorf("expected BUC1101, got %+v", diags)
	}

	declOverlap := []any{
		map[string]any{"id": "a", "resources": []any{"pkg/x/a.go::decl:Foo"}},
		map[string]any{"id": "b", "resources": []any{"pkg/x/a.go::decl:Foo"}},
	}
	if diags := CheckClaims(declOverlap); !hasCode(diags, "BUC1102", eusocia.SeverityError) {
		t.Errorf("expected BUC1102, got %+v", diags)
	}

	mixedOverlap := []any{
		map[string]any{"id": "a", "resources": []any{"pkg/x/a.go"}},
		map[string]any{"id": "b", "resources": []any{"pkg/x/a.go::decl:Foo"}},
	}
	if diags := CheckClaims(mixedOverlap); !hasCode(diags, "BUC1103", eusocia.SeverityError) {
		t.Errorf("expected BUC1103, got %+v", diags)
	}

	samePkg := []any{
		map[string]any{"id": "a", "role": "implementer", "resources": []any{"pkg/x/a.go"}},
		map[string]any{"id": "b", "role": "implementer", "resources": []any{"pkg/x/b.go"}},
	}
	diagsSamePkg := CheckClaims(samePkg)
	if !hasCode(diagsSamePkg, "BUC1105", eusocia.SeverityWarning) || eusocia.HasErrors(diagsSamePkg) {
		t.Errorf("expected BUC1105 warning only, got %+v", diagsSamePkg)
	}

	ordered := []any{
		map[string]any{"id": "a", "resources": []any{"pkg/x/a.go"}},
		map[string]any{"id": "mid", "depends_on": []any{"a"}},
		map[string]any{"id": "b", "depends_on": []any{"mid"}, "resources": []any{"pkg/x/a.go"}},
	}
	if diags := CheckClaims(ordered); len(diags) != 0 {
		t.Errorf("expected transitive dependency to clear claim conflicts, got %+v", diags)
	}
}

func TestRenderWorkerEUS(t *testing.T) {
	b, err := RenderWorkerEUS(map[string]any{
		"id":           "w1",
		"role":         "implementer",
		"resources":    []string{"pkg/a/x.go"},
		"initial_task": fmt.Sprintf("update %s", "alpha"),
	})
	if err != nil {
		t.Fatalf("RenderWorkerEUS: %v", err)
	}
	if !strings.Contains(string(b), `worker "w1"`) || !strings.Contains(string(b), `initial_task = "update alpha"`) {
		t.Fatalf("unexpected RenderWorkerEUS:\n%s", string(b))
	}
}
