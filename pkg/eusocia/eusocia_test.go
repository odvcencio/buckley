package eusocia

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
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
		"action":               "swarm",
		"timeout_seconds":      int64(600),
		"max_concurrency":      int64(3),
		"economy":              false,
		"model":                "openrouter/meta/muse-ember-1.1:free",
		"effort":               "medium",
		"verification_command": "go test ./...",
		"overlay":              true,
		"hydrate":              "auto",
		"isolation":            "cell",
		"execution_mode":       "inproc",
		"verification_wrapper": "local-heavy",
		"swarm_id":             "swarm_test_roundtrip",
		"handoff":              true,
		"max_retries":          int64(0),
		"fallback_model":       "openrouter/qwen/qwen3-coder:free",
		"auto_repair":          false,
		"repair_model":         "openrouter/meta/muse-ember-1.1:free",
		"max_repair_attempts":  int64(1),
		"commit_policy":        "completed",
		"pause_after":          []any{"alpha"},
		"progress":             true,
		"auto_commit":          false,
		"commit_push":          false,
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

	sweetPlan := overlay.SwarmPlan{
		Action:               "swarm",
		Model:                "openai/gpt-6-luna",
		Profile:              "implementer",
		Isolation:            "overlay",
		ExecutionMode:        "inproc",
		VerifyMode:           "standard",
		MaxConcurrency:       8,
		MinConcurrency:       4,
		MaxVerifyConcurrency: 3,
		Elastic:              true,
		MinFreeMemMB:         1536,
		Overlay:              true,
		Hydrate:              true,
		Workers: []overlay.PlannedWorker{{
			ID:                  "w1",
			Resources:           []string{"pkg/a/a.go::decl:Alpha"},
			InitialTask:         "Update Alpha",
			VerificationCommand: "go test ./pkg/a -run '^(TestAlpha)$'",
			Hydrate:             true,
		}},
	}
	sweetBytes, err := RenderPlanEUS(sweetPlan)
	if err != nil {
		t.Fatalf("RenderPlanEUS sweet: %v", err)
	}
	sweetStr := string(sweetBytes)
	for _, want := range []string{`execution_mode = "inproc"`, `verify_mode = "standard"`, `max_concurrency = 8`, `min_concurrency = 4`, `max_verify_concurrency = 3`, `elastic = true`, `min_free_mem_mb = 1536`} {
		if !strings.Contains(sweetStr, want) {
			t.Fatalf("rendered sweet plan missing %q:\n%s", want, sweetStr)
		}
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

func TestCompileSwarmRejectsWorkerOnlyAttributesAtSwarmLevel(t *testing.T) {
	invalid := `swarm {
  max_tool_calls = 16
}`
	res, err := CompileSwarm("invalid.eus", []byte(invalid), CompileOptions{})
	if err == nil {
		t.Fatal("expected swarm-level worker attribute to fail")
	}
	if !strings.Contains(err.Error(), "BUC1106") || !strings.Contains(err.Error(), "worker_defaults") {
		t.Fatalf("expected BUC1106 guidance, got %v", err)
	}
	found := false
	for _, d := range res.Diagnostics {
		if d.Code == "BUC1106" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected BUC1106 diagnostic, got %#v", res.Diagnostics)
	}

	validDefaults := `swarm {
  worker_defaults = { max_tool_calls = 16 }
}`
	if _, err := CompileSwarm("defaults.eus", []byte(validDefaults), CompileOptions{}); err != nil {
		t.Fatalf("worker_defaults max_tool_calls should be valid: %v", err)
	}

	validWorker := `swarm {
  worker "impl" {
    max_tool_calls = 16
  }
}`
	if _, err := CompileSwarm("worker.eus", []byte(validWorker), CompileOptions{}); err != nil {
		t.Fatalf("worker max_tool_calls should be valid: %v", err)
	}
}

func TestCompileSwarmAcceptsVMIsolation(t *testing.T) {
	src := `swarm "vm_iso" {
  isolation = "vm"
  execution_mode = "inproc"
  worker "w1" {
    initial_task = "run isolated"
    isolation = "vm"
  }
}`
	res, err := CompileSwarm("vm.eus", []byte(src), CompileOptions{})
	if err != nil {
		t.Fatalf("expected isolation=vm to compile, got %v", err)
	}
	if res.Params["isolation"] != "vm" {
		t.Fatalf("params isolation = %v, want vm", res.Params["isolation"])
	}
	workers, ok := res.Params["workers"].([]any)
	if !ok || len(workers) != 1 {
		t.Fatalf("worker isolation = %#v, want 1 vm worker", res.Params["workers"])
	}
	w, ok := workers[0].(map[string]any)
	if !ok || w["isolation"] != "vm" {
		t.Fatalf("worker isolation = %#v, want vm", workers[0])
	}
}

func TestCompileSwarmVerifyTimeoutAndPromoteIncremental(t *testing.T) {
	src := `
swarm "attributes" {
  timeout_seconds = 600
  verify_timeout_seconds = 300
  promote_by_initiative = true
  promote_incremental = true
  worker "w" {
    resources = ["a.go"]
    initial_task = "test"
  }
}
`
	res, err := CompileSwarm("attributes.eus", []byte(src), CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarm: %v", err)
	}
	if res.Params["verify_timeout_seconds"] != int64(300) || res.Params["promote_incremental"] != true {
		t.Fatalf("new swarm attributes lowered incorrectly: verify_timeout_seconds=%#v promote_incremental=%#v", res.Params["verify_timeout_seconds"], res.Params["promote_incremental"])
	}

	rendered, err := RenderSwarmEUS("attributes", res.Params)
	if err != nil {
		t.Fatalf("RenderSwarmEUS: %v", err)
	}
	renderedText := string(rendered)
	if strings.Index(renderedText, "timeout_seconds = 600") >= strings.Index(renderedText, "verify_timeout_seconds = 300") {
		t.Errorf("canonical rendering should place verify_timeout_seconds after timeout_seconds:\n%s", renderedText)
	}
	if !strings.Contains(renderedText, "promote_incremental = true") {
		t.Errorf("canonical rendering missing promote_incremental:\n%s", renderedText)
	}
	roundTrip, err := CompileSwarm("attributes_roundtrip.eus", rendered, CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarm rendered attributes: %v\n%s", err, renderedText)
	}
	if roundTrip.Params["verify_timeout_seconds"] != int64(300) || roundTrip.Params["promote_incremental"] != true {
		t.Fatalf("new swarm attributes did not round-trip: verify_timeout_seconds=%#v promote_incremental=%#v", roundTrip.Params["verify_timeout_seconds"], roundTrip.Params["promote_incremental"])
	}

	for _, invalid := range []struct {
		name string
		attr string
	}{
		{name: "verify timeout", attr: `verify_timeout_seconds = "300"`},
		{name: "incremental promotion", attr: `promote_incremental = 1`},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			bad := []byte("swarm \"bad\" {\n  " + invalid.attr + "\n}")
			if _, err := CompileSwarm("bad_attribute.eus", bad, CompileOptions{}); err == nil {
				t.Fatalf("expected invalid type to be rejected for %s", invalid.name)
			}
		})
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

func TestCompileSwarmRaceModels(t *testing.T) {
	src := `
swarm "s" {
  race "r" {
    worker "a" {
      model = "m1"
      initial_task = "task a"
      resources = ["a.go"]
      verification_command = "go test ./..."
      isolation = "cell"
    }
    worker "b" {
      model = "m2"
      initial_task = "task b"
      resources = ["b.go"]
    }
  }
}
`
	res, err := CompileSwarm("race.eus", []byte(src), CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarm race: %v", err)
	}
	if res.HasPipelineNodes {
		t.Fatalf("standalone race swarm must not be a pipeline")
	}
	workers, ok := res.Params["workers"].([]any)
	if !ok || len(workers) != 1 {
		t.Fatalf("workers = %#v, want one collapsed race worker", res.Params["workers"])
	}
	w := workers[0].(map[string]any)
	if w["id"] != "r" {
		t.Fatalf("race worker id = %v, want r", w["id"])
	}
	models, ok := w["race_models"].([]any)
	if !ok || len(models) != 2 || models[0] != "m1" || models[1] != "m2" {
		t.Fatalf("race_models = %#v, want [m1 m2]", w["race_models"])
	}
	if w["initial_task"] != "task a" || w["verification_command"] != "go test ./..." || w["isolation"] != "cell" {
		t.Fatalf("race worker must inherit first worker fields: %#v", w)
	}
	if resRes := w["resources"].([]any); len(resRes) != 1 || resRes[0] != "a.go" {
		t.Fatalf("race worker resources = %#v, want first worker resources", w["resources"])
	}
}

func TestCompileSwarmLoopAutoRepair(t *testing.T) {
	src := `
swarm "s" {
  loop "l"(max = 2) {
    verify "v" {
      command = "go test ./..."
    }
    worker "fix" {
      initial_task = "fix it"
      resources = ["x.go"]
    }
  } until state.ok
}
`
	res, err := CompileSwarm("loop.eus", []byte(src), CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarm loop: %v", err)
	}
	if res.HasPipelineNodes {
		t.Fatalf("loop inside a standalone swarm must not be a pipeline: %#v", res.Params)
	}
	if res.Params["auto_repair"] != true {
		t.Fatalf("auto_repair = %v, want true: %#v", res.Params["auto_repair"], res.Params)
	}
	if got, ok := res.Params["max_repair_attempts"].(int64); !ok || got != 2 {
		t.Fatalf("max_repair_attempts = %#v, want int64(2)", res.Params["max_repair_attempts"])
	}
	workers := res.Params["workers"].([]any)
	if len(workers) != 1 {
		t.Fatalf("workers = %#v, want the loop worker only", workers)
	}
	w := workers[0].(map[string]any)
	if w["id"] != "fix" {
		t.Fatalf("worker id = %v, want fix", w["id"])
	}
	if w["verification_command"] != "go test ./..." {
		t.Fatalf("worker verification_command = %v, want verify inheritance", w["verification_command"])
	}
}

func TestCompileSwarmScatterExpansion(t *testing.T) {
	src := `
swarm "s" {
  scatter "sc"(max = 3, from = ["a.go", "b.go"]) {
    worker "w" {
      initial_task = item
      model = "m1"
    }
  }
}
`
	res, err := CompileSwarm("scatter.eus", []byte(src), CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarm scatter: %v", err)
	}
	if res.HasPipelineNodes {
		t.Fatalf("scatter inside a standalone swarm must not be a pipeline")
	}
	workers := res.Params["workers"].([]any)
	if len(workers) != 2 {
		t.Fatalf("workers = %#v, want 2 expanded workers", workers)
	}
	for i, wantTask := range []string{"a.go", "b.go"} {
		w := workers[i].(map[string]any)
		wantID := fmt.Sprintf("w-%d", i+1)
		if w["id"] != wantID {
			t.Fatalf("workers[%d].id = %v, want %s", i, w["id"], wantID)
		}
		if w["initial_task"] != wantTask {
			t.Fatalf("workers[%d].initial_task = %v, want %s", i, w["initial_task"], wantTask)
		}
	}
	overflow := `
swarm "s" {
  scatter "sc"(max = 1, from = ["a.go", "b.go"]) {
    worker "w" {
      initial_task = item
    }
  }
}
`
	if _, err := CompileSwarm("scatter-overflow.eus", []byte(overflow), CompileOptions{}); err == nil || !strings.Contains(err.Error(), "EUS1405") {
		t.Fatalf("expected EUS1405 overflow error, got %v", err)
	}
}

func TestCompileSwarmInlineApprovePauseBefore(t *testing.T) {
	src := `
swarm "s" {
  worker "a" {
    initial_task = "first"
    resources = ["a.go"]
  }
  approve "gate" {
    after a
  }
  worker "b" {
    after gate
    initial_task = "second"
    resources = ["b.go"]
  }
  pause "hold" {
    after b
  }
  worker "c" {
    after hold
    initial_task = "third"
    resources = ["c.go"]
  }
}
`
	res, err := CompileSwarm("gate.eus", []byte(src), CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarm approve/pause: %v", err)
	}
	if res.HasPipelineNodes {
		t.Fatalf("inline approve/pause inside a standalone swarm must not be a pipeline")
	}
	workers := res.Params["workers"].([]any)
	if len(workers) != 3 {
		t.Fatalf("workers = %#v, want a, b, c without gate workers", workers)
	}
	byID := make(map[string]map[string]any, len(workers))
	for _, raw := range workers {
		wm := raw.(map[string]any)
		byID[wm["id"].(string)] = wm
	}
	b := byID["b"]
	if b["pause_before"] != true {
		t.Fatalf("b.pause_before = %v, want true: %#v", b["pause_before"], b)
	}
	if deps := b["depends_on"]; deps == nil {
		t.Fatalf("b.depends_on missing, want transitive dep a: %#v", b)
	} else if depList, ok := deps.([]any); !ok || len(depList) != 1 || depList[0] != "a" {
		t.Fatalf("b.depends_on = %#v, want [a] propagated through gate", deps)
	}
	c := byID["c"]
	if c["pause_before"] != true {
		t.Fatalf("c.pause_before = %v, want true: %#v", c["pause_before"], c)
	}
	if deps, ok := c["depends_on"].([]any); !ok || len(deps) != 1 || deps[0] != "b" {
		t.Fatalf("c.depends_on = %#v, want [b] propagated through hold", c["depends_on"])
	}
}

func TestCompileSwarmNodeExprPortOutputs(t *testing.T) {
	src := `
swarm "s" {
  worker "w" {
    initial_task = "placeholder"
    resources = ["w.go"]
  }
}
`
	res, err := CompileEUS("node.eus", []byte(src), CompileOptions{})
	if err != nil {
		t.Fatalf("CompileEUS: %v", err)
	}
	var swarmNode *eusocia.Node
	var workerNode eusocia.Node
	foundWorker := false
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		for i := range r.Nodes {
			n := &r.Nodes[i]
			if n.Kind.Name == "swarm" && swarmNode == nil {
				swarmNode = n
			}
			if n.Kind.Name == "worker" && !foundWorker {
				workerNode = *n
				foundWorker = true
			}
		}
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	walk(&res.IR.Root)
	if swarmNode == nil || !foundWorker {
		t.Fatalf("expected swarm and worker nodes in IR")
	}
	portExpr := func(port string) eusocia.Expr {
		return eusocia.Expr{Kind: eusocia.ExprPort, Ident: "prep", Port: port}
	}
	litExpr := eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "pre-"}}
	summaryExpr := portExpr("summary")
	binaryExpr := eusocia.Expr{Kind: eusocia.ExprBinary, Op: "+", Left: &litExpr, Right: &summaryExpr}
	resLit := eusocia.Value{Kind: eusocia.ValueString, String: "w.go"}
	resourcesExpr := eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{{Kind: eusocia.ExprLiteral, Literal: &resLit}}}
	workerNode.Config = []eusocia.Attribute{
		{Name: "initial_task", Value: portExpr("summary")},
		{Name: "artifact", Value: portExpr("artifact")},
		{Name: "evidence", Value: portExpr("evidence")},
		{Name: "stdout", Value: portExpr("stdout")},
		{Name: "role", Value: binaryExpr},
		{Name: "fallback_model", Value: eusocia.Expr{Kind: eusocia.ExprPort, Ident: "missing", Port: "summary"}},
		{Name: "resources", Value: resourcesExpr},
	}
	upstream := map[string]map[string]eusocia.Value{
		"root.p.prep": {
			"summary":  {Kind: eusocia.ValueString, String: "prep done"},
			"artifact": {Kind: eusocia.ValueArtifactRef, ArtifactRef: "art-123"},
			"evidence": {Kind: eusocia.ValueArtifactRef, ArtifactRef: "ev-456"},
			"stdout":   {Kind: eusocia.ValueString, String: "ok output"},
		},
	}
	out, err := CompileSwarmNode(swarmNode, []eusocia.Node{workerNode}, nil, nil, nil, upstream, CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarmNode: %v", err)
	}
	if out["action"] != "swarm" {
		t.Fatalf("action = %v, want swarm", out["action"])
	}
	workers := out["workers"].([]any)
	if len(workers) != 1 {
		t.Fatalf("workers = %#v, want 1", workers)
	}
	w := workers[0].(map[string]any)
	want := map[string]any{
		"initial_task":   "prep done",
		"artifact":       "art-123",
		"evidence":       "ev-456",
		"stdout":         "ok output",
		"role":           "pre-prep done",
		"fallback_model": "missing.summary",
	}
	for key, wantVal := range want {
		if w[key] != wantVal {
			t.Errorf("%s = %#v, want %#v", key, w[key], wantVal)
		}
	}
}

func TestCompileEUSPipelineNodesAndDownstreamPorts(t *testing.T) {
	src := `
pipeline "p" {
  shell "prep" {}
  swarm "swarm" {
    worker "a" {
      initial_task = "work"
      resources = ["a.go"]
    }
  }
  swarm "next" {
    worker "b" {
      initial_task = swarm.summary
      artifact = swarm.artifact
      evidence = swarm.evidence
      gate = swarm.ok
      resources = ["b.go"]
    }
  }
  shell "after" {}
}
`
	res, err := CompileEUS("pipeline.eus", []byte(src), CompileOptions{})
	if err != nil {
		t.Fatalf("CompileEUS pipeline: %v", err)
	}
	if !res.HasSwarm {
		t.Fatalf("expected HasSwarm for pipeline file")
	}
	if !res.HasPipelineNodes {
		t.Fatalf("expected HasPipelineNodes for pipeline with shell and multiple swarms")
	}
	workers := res.Params["workers"].([]any)
	var downstream map[string]any
	for _, raw := range workers {
		wm := raw.(map[string]any)
		if wm["id"] == "b" {
			downstream = wm
		}
	}
	if downstream == nil {
		t.Fatalf("downstream worker b missing: %#v", workers)
	}
	want := map[string]any{
		"initial_task": "swarm.summary",
		"artifact":     "swarm.artifact",
		"evidence":     "swarm.evidence",
		"gate":         "swarm.ok",
	}
	for key, wantVal := range want {
		if downstream[key] != wantVal {
			t.Errorf("%s = %#v, want %s", key, downstream[key], wantVal)
		}
	}
}

func TestCheckClaimsCycleDetectionAndCaseInsensitiveRoles(t *testing.T) {
	cyclic := []any{
		map[string]any{"id": "a", "depends_on": []string{"b"}, "resources": []string{"a.go"}},
		map[string]any{"id": "b", "depends_on": []string{"a"}, "resources": []string{"b.go"}},
	}
	diags := CheckClaims(cyclic)
	found := false
	for _, d := range diags {
		if d.Code == "BUC1003" && d.Severity == eusocia.SeverityError {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected BUC1003 cycle error diagnostic, got %+v", diags)
	}

	roUpper := []any{
		map[string]any{"id": "s1", "role": " SCOUT ", "resources": []string{"shared.go"}},
		map[string]any{"id": "r1", "role": "Reviewer", "resources": []string{"other.go"}},
	}
	for _, d := range CheckClaims(roUpper) {
		if d.Code == "BUC1105" {
			t.Fatalf("did not expect writable BUC1105 warning for read-only roles, got %+v", d)
		}
	}
}

func TestCompileEUSLoopAndExprHardening(t *testing.T) {
	regMissingPort := eusocia.Expr{Kind: eusocia.ExprPort, Ident: "prep", Port: ""}
	if _, err := exprToGoValue(regMissingPort, "initial_task", nil, nil); err == nil {
		t.Fatalf("expected error for incomplete ExprPort with empty port")
	}

	badAdd := eusocia.Expr{
		Kind:  eusocia.ExprBinary,
		Op:    "+",
		Left:  &eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "n="}},
		Right: &eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueInt, Int: 2}},
	}
	if _, err := exprToGoValue(badAdd, "initial_task", nil, nil); err == nil {
		t.Fatalf("expected type mismatch error for string + int")
	}

	goodAdd := eusocia.Expr{
		Kind:  eusocia.ExprBinary,
		Op:    "+",
		Left:  &eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueInt, Int: 2}},
		Right: &eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueInt, Int: 3}},
	}
	sum, err := exprToGoValue(goodAdd, "max_retries", nil, nil)
	if err != nil || sum != int64(5) {
		t.Fatalf("exprToGoValue(2+3) = (%#v, %v), want int64(5)", sum, err)
	}

	unbounded := &eusocia.Region{Kind: eusocia.RegionLoop, Label: "l"}
	lowerer := &swarmLowerer{swarmObj: map[string]any{}, byNodeID: map[string][]*collectedWorker{}, nodeKinds: map[string]string{}}
	if err := lowerer.handleLoopRegion(unbounded, ""); err == nil {
		t.Fatalf("expected unbounded loop error when MaxBound <= 0")
	}

	conflicting := &eusocia.Region{Kind: eusocia.RegionLoop, Label: "l2", MaxBound: 3}
	lowerer.swarmObj["max_repair_attempts"] = int64(2)
	if err := lowerer.handleLoopRegion(conflicting, ""); err == nil {
		t.Fatalf("expected conflicting loop bound error")
	}
}

func TestSwarmLowerer_AddWorkerDeduplicatesSourceIDs(t *testing.T) {
	l := &swarmLowerer{
		byNodeID:  make(map[string][]*collectedWorker),
		nodeKinds: make(map[string]string),
		usedIDs:   make(map[string]bool),
	}
	ids := []string{"source", "node", "", "source", "node", "sentinel"}
	before := append([]string(nil), ids...)
	worker := l.addWorker(eusocia.Node{ID: "node"}, map[string]any{"id": "oak"}, ids[:5]...)
	if !reflect.DeepEqual(ids, before) {
		t.Fatalf("registration mutated the source array: %q", ids)
	}
	if len(l.workers) != 1 || len(l.byNodeID) != 2 {
		t.Fatalf("registered %d workers under %d IDs", len(l.workers), len(l.byNodeID))
	}
	for _, id := range []string{"source", "node"} {
		if got := l.byNodeID[id]; len(got) != 1 || got[0] != worker {
			t.Fatalf("expected one registration under %q, got %v", id, got)
		}
	}
}

func TestCompileEUSPreservesExplicitPauseBeforeFalse(t *testing.T) {
	src := `
swarm "s" {
  worker "a" {
    initial_task = "first"
    resources = ["a.go"]
  }
  approve "hold" {
    after a
  }
  worker "b" {
    after hold
    initial_task = "second"
    resources = ["b.go"]
    pause_before = false
  }
}
`
	res, err := CompileSwarm("gate_false.eus", []byte(src), CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarm: %v", err)
	}
	workers := res.Params["workers"].([]any)
	var b map[string]any
	for _, raw := range workers {
		wm := raw.(map[string]any)
		if wm["id"] == "b" {
			b = wm
		}
	}
	if b == nil {
		t.Fatalf("worker b missing")
	}
	if b["pause_before"] != false {
		t.Fatalf("b.pause_before = %#v, want explicit false preserved", b["pause_before"])
	}
}

func TestBuckleyDialectStaticTypesAndEnums(t *testing.T) {
	badInt := `swarm "s" {
  worker "w" {
    max_retries = "two"
    resources = ["a.go"]
  }
}`
	if _, err := CompileEUS("bad_int.eus", []byte(badInt), CompileOptions{}); err == nil || !strings.Contains(err.Error(), "EUS1201") {
		t.Fatalf("expected EUS1201 for bad max_retries type, got %v", err)
	}

	badElem := `swarm "s" {
  worker "w" {
    resources = [123]
  }
}`
	if _, err := CompileEUS("bad_elem.eus", []byte(badElem), CompileOptions{}); err == nil || !strings.Contains(err.Error(), "EUS1201") {
		t.Fatalf("expected EUS1201 for non-path list element, got %v", err)
	}

	badStrategy := `swarm "s" {
  worker "w" {
    strategy = "unknown"
    resources = ["a.go"]
  }
}`
	if _, err := CompileEUS("bad_enum.eus", []byte(badStrategy), CompileOptions{}); err == nil || !strings.Contains(err.Error(), "EUS1202") {
		t.Fatalf("expected EUS1202 for invalid strategy enum, got %v", err)
	}

	okCombinator := `swarm "s" {
  execution_mode = "INPROC"
  commit_policy = "COMPLETED"
  hydrate = "auto"
  worker "w" {
    strategy = "tournament"
    tournament_n = 3
    verify_mode = "adversarial"
    context_fold_tool_calls = 10
    turn_window = 8
    on_scope_fault = "escalate"
    hydrate = false
    resources = ["a.go"]
    initial_task = "fix"
  }
}`
	res, err := CompileEUS("ok_comb.eus", []byte(okCombinator), CompileOptions{CheckClaims: true})
	if err != nil {
		t.Fatalf("expected valid combinator config, got %v", err)
	}
	workers := res.Params["workers"].([]any)
	w0 := workers[0].(map[string]any)
	if w0["strategy"] != "tournament" || w0["verify_mode"] != "adversarial" || w0["on_scope_fault"] != "escalate" {
		t.Fatalf("unexpected combinator fields: %+v", w0)
	}

	batchConfig := `swarm "batch_verify" {
  isolation = "overlay"
  verify_mode = "batch"
  worker "w" {
    resources = ["a.go"]
    initial_task = "fix"
  }
}`
	batchRes, err := CompileEUS("batch_verify.eus", []byte(batchConfig), CompileOptions{CheckClaims: true})
	if err != nil {
		t.Fatalf("expected valid batch verify_mode config, got %v", err)
	}
	if batchRes.Params["verify_mode"] != "batch" {
		t.Fatalf("batch verify_mode = %v, want batch", batchRes.Params["verify_mode"])
	}
}

func TestFormatDiagnosticsSummaryCoalescingAndHints(t *testing.T) {
	diags := []eusocia.Diagnostic{
		{
			Code:     "EUS1001",
			Severity: eusocia.SeverityError,
			Message:  "syntax error",
			Hint:     "use triple quotes \"\"\"...\"\"\"",
			Primary:  eusocia.Span{File: "swarm.eus", StartLine: 4, StartCol: 3},
		},
		{
			Code:     "EUS1001",
			Severity: eusocia.SeverityError,
			Message:  "syntax error recovery 1",
			Primary:  eusocia.Span{File: "swarm.eus", StartLine: 5, StartCol: 1},
		},
		{
			Code:     "EUS1001",
			Severity: eusocia.SeverityError,
			Message:  "syntax error recovery 2",
			Primary:  eusocia.Span{File: "swarm.eus", StartLine: 6, StartCol: 1},
		},
		{
			Code:     "EUS1202",
			Severity: eusocia.SeverityError,
			Message:  "bad enum",
			Hint:     "allowed values: fail, escalate",
			Primary:  eusocia.Span{File: "swarm.eus", StartLine: 9, StartCol: 5},
		},
	}
	out := formatDiagnosticsSummary(diags)
	if !strings.Contains(out, "swarm.eus:4:3") || !strings.Contains(out, "EUS1001") {
		t.Fatalf("expected file:line:col formatting, got %q", out)
	}
	if !strings.Contains(out, "use triple quotes") {
		t.Fatalf("expected diagnostic hint preserved, got %q", out)
	}
	if strings.Contains(out, "recovery 1") || strings.Contains(out, "recovery 2") {
		t.Fatalf("expected adjacent EUS1001 cascade coalesced, got %q", out)
	}
	if !strings.Contains(out, "EUS1202") || !strings.Contains(out, "allowed values") {
		t.Fatalf("expected distinct trailing diagnostic kept, got %q", out)
	}
}

func TestCompileEUSDynamicForEachCanopyPlanAndTemplates(t *testing.T) {
	ws := t.TempDir()
	for _, rel := range []string{"pkg/alpha/a.go", "pkg/beta/b.go"} {
		full := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		src := "package " + filepath.Base(filepath.Dir(rel)) + "\nfunc Hello() int { return 1 }\n"
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	src := `swarm "pkg_fanout" {
  for_each target in canopy.plan(path = "pkg", mode = "package") {
    worker "${target.id}" {
      resources = [target.resource]
      fold_tool_calls = 6
      initial_task = "Check ${target.package} (${target.path})"
    }
  }
}`
	res, err := CompileEUS("fanout.eus", []byte(src), CompileOptions{WorkDir: ws, CheckClaims: true})
	if err != nil {
		t.Fatalf("CompileEUS for_each canopy.plan: %v", err)
	}
	workers := res.Params["workers"].([]any)
	if len(workers) < 2 {
		t.Fatalf("expected >= 2 expanded workers, got %d (%+v)", len(workers), workers)
	}
	first := workers[0].(map[string]any)
	if first["context_fold_tool_calls"] != int64(6) {
		t.Fatalf("fold_tool_calls normalization = %#v, want 6", first["context_fold_tool_calls"])
	}
	specs := CollectSwarmWorkerSpecs(res.IR, nil, ws)
	if len(specs) != len(workers) {
		t.Fatalf("CollectSwarmWorkerSpecs len = %d, want %d", len(specs), len(workers))
	}

	// Overlapping non-readonly claim across dynamic fanout triggers Stage-2 CheckClaims error.
	overlap := `swarm "overlap_fanout" {
  for_each target in canopy.plan(path = "pkg", mode = "package") {
    worker "${target.id}" {
      resources = ["pkg/shared.go"]
      initial_task = "collide"
    }
  }
}`
	if _, err := CompileEUS("overlap.eus", []byte(overlap), CompileOptions{WorkDir: ws, CheckClaims: true}); err == nil || !strings.Contains(err.Error(), "BUC1101") {
		t.Fatalf("expected BUC1101 claim barrier error, got %v", err)
	}

	templates := ListTemplates()
	if len(templates) != 4 {
		t.Fatalf("ListTemplates count = %d, want 4", len(templates))
	}
	for _, tpl := range templates {
		name, body, ok, rerr := ResolveTemplate("@" + tpl.Name)
		if !ok || rerr != nil || len(body) == 0 {
			t.Fatalf("ResolveTemplate(%q) = (%q, len=%d, %v, %v)", tpl.Name, name, len(body), ok, rerr)
		}
		var params map[string]eusocia.Value
		if tpl.Name == "package-sweep" || tpl.Name == "plan-wave" {
			params = map[string]eusocia.Value{"target_dir": {Kind: eusocia.ValueString, String: "pkg"}}
		}
		res, err := CompileEUS(name, body, CompileOptions{WorkDir: ws, CheckClaims: true, Params: params})
		if err != nil {
			t.Fatalf("CompileEUS(template %q): %v", tpl.Name, err)
		}
		for _, d := range res.Diagnostics {
			if d.Code == "EUS1304" {
				t.Errorf("template %q emitted unexpected EUS1304: %s", tpl.Name, d.Format())
			}
		}
	}
}

func TestCheckClaims_HostValidation(t *testing.T) {
	okWorkers := []any{
		map[string]any{"id": "w1", "host": "local"},
		map[string]any{"id": "w2", "host": "auto"},
		map[string]any{"id": "w3", "host": "peer:alice@box:/repo"},
		map[string]any{"id": "w4", "host": "remote:gpu-1"},
	}
	if diags := CheckClaims(okWorkers); len(diags) != 0 {
		t.Fatalf("valid hosts emitted diagnostics: %+v", diags)
	}
	badWorkers := []any{
		map[string]any{"id": "w_bad", "host": "ssh://bad"},
		map[string]any{"id": "w_empty", "host": "peer:"},
	}
	diags := CheckClaims(badWorkers)
	if len(diags) != 2 || diags[0].Code != "BUC1107" || diags[1].Code != "BUC1107" {
		t.Fatalf("expected 2 BUC1107 diagnostics, got %+v", diags)
	}
}

func TestStubberProfileAndMinConcurrencyElastic(t *testing.T) {
	for _, name := range []string{"stubber", "contract", " CONTRACT ", "Stubber"} {
		p, ok := ResolveWorkerProfile(name)
		if !ok || p.Name != "stubber" {
			t.Fatalf("ResolveWorkerProfile(%q) = (%+v, %v), want stubber", name, p, ok)
		}
		if len(p.Aliases) != 1 || p.Aliases[0] != "contract" || p.Category != "implementation" || p.WriteScope != ProfileWriteCode {
			t.Fatalf("stubber identity mismatch: %+v", p)
		}
		if !reflect.DeepEqual(p.AllowedTools, implementerTools) {
			t.Fatalf("stubber AllowedTools = %v, want implementerTools", p.AllowedTools)
		}
		if p.DefaultEffort != "low" || !p.DefaultAutoContext || p.DefaultContextFoldToolCalls != 0 || p.DefaultOnScopeFault != "escalate" {
			t.Fatalf("stubber defaults mismatch: %+v", p)
		}
		if !strings.Contains(p.PromptGuidance, "Contract stubber role") || !strings.Contains(p.PromptGuidance, "run_verification") {
			t.Fatalf("stubber guidance mismatch: %q", p.PromptGuidance)
		}
	}
	// DefaultEffort / DefaultAutoContext already present on implementer as well.
	imp, ok := ResolveWorkerProfile("implementer")
	if !ok || imp.DefaultEffort != "low" || !imp.DefaultAutoContext {
		t.Fatalf("implementer defaults = (%+v, %v)", imp, ok)
	}
	found := map[string]bool{}
	for _, n := range ValidWorkerProfileNames() {
		found[n] = true
	}
	if !found["stubber"] || !found["contract"] {
		t.Fatalf("ValidWorkerProfileNames missing stubber/contract: %v", ValidWorkerProfileNames())
	}
	// Dialect swarm attributes.
	swarmAttrs := BuckleyDialect().Schema().Kinds["swarm"].Attributes
	if spec, ok := swarmAttrs["min_concurrency"]; !ok || spec.Type.Kind != eusocia.TypeInt {
		t.Fatalf("dialect min_concurrency spec = %+v present=%v", spec, ok)
	}
	if spec, ok := swarmAttrs["elastic"]; !ok || spec.Type.Kind != eusocia.TypeKind("any") {
		t.Fatalf("dialect elastic spec = %+v present=%v", spec, ok)
	}
	profEnum := BuckleyDialect().Schema().Kinds["swarm"].Attributes["profile"].Enum
	hasStub, hasContract := false, false
	for _, e := range profEnum {
		hasStub = hasStub || e == "stubber"
		hasContract = hasContract || e == "contract"
	}
	if !hasStub || !hasContract {
		t.Fatalf("profile enum missing stubber/contract: %v", profEnum)
	}

	okSrc := `swarm "s" {
  min_concurrency = 2
  elastic = "AUTO"
  worker "w" {
    profile = "contract"
    resources = ["a.go"]
    initial_task = "stub"
  }
}`
	res, err := CompileSwarm("elastic.eus", []byte(okSrc), CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarm elastic AUTO: %v", err)
	}
	if res.Params["min_concurrency"] != int64(2) || res.Params["elastic"] != "AUTO" {
		t.Fatalf("lowered min_concurrency/elastic = %#v", res.Params)
	}

	boolSrc := `swarm "s" {
  min_concurrency = 1
  elastic = true
  worker "w" { initial_task = "x" }
}`
	res2, err := CompileSwarm("elastic2.eus", []byte(boolSrc), CompileOptions{})
	if err != nil || res2.Params["elastic"] != true || res2.Params["min_concurrency"] != int64(1) {
		t.Fatalf("elastic bool compile = (%#v, %v)", res2.Params, err)
	}

	for _, tc := range []struct{ src, want string }{
		{`swarm "s" { min_concurrency = 0 worker "w" { initial_task = "x" } }`, "min_concurrency"},
		{`swarm "s" { min_concurrency = -1 worker "w" { initial_task = "x" } }`, "min_concurrency"},
		{`swarm "s" { elastic = "yes" worker "w" { initial_task = "x" } }`, "elastic"},
		{`swarm "s" { elastic = 3 worker "w" { initial_task = "x" } }`, "elastic"},
	} {
		if _, err := CompileSwarm("bad.eus", []byte(tc.src), CompileOptions{}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("expected %q validation error for %q, got %v", tc.want, tc.src, err)
		}
	}

	// Rendering preserves and round-trips both attributes.
	rendered, err := RenderSwarmEUS("s", map[string]any{
		"min_concurrency": int64(2),
		"elastic":         "auto",
		"workers":         []any{map[string]any{"id": "w", "initial_task": "x"}},
	})
	if err != nil {
		t.Fatalf("RenderSwarmEUS: %v", err)
	}
	if !strings.Contains(string(rendered), "min_concurrency = 2") || !strings.Contains(string(rendered), `elastic = "auto"`) {
		t.Fatalf("rendered missing min_concurrency/elastic:\n%s", rendered)
	}
	rt, err := CompileSwarm("rt.eus", rendered, CompileOptions{})
	if err != nil || rt.Params["min_concurrency"] != int64(2) || rt.Params["elastic"] != "auto" {
		t.Fatalf("round-trip = (%#v, %v) rendered:\n%s", rt.Params, err, rendered)
	}
	if _, err := RenderSwarmEUS("s", map[string]any{"min_concurrency": int64(0)}); err == nil || !strings.Contains(err.Error(), "min_concurrency") {
		t.Fatalf("render min_concurrency=0 err = %v", err)
	}
	if _, err := RenderSwarmEUS("s", map[string]any{"elastic": "bogus"}); err == nil || !strings.Contains(err.Error(), "elastic") {
		t.Fatalf("render elastic bogus err = %v", err)
	}
}

func TestWorkerProfilesRegistryAndWriteGuards(t *testing.T) {
	profiles := ListWorkerProfiles()
	if len(profiles) != 13 {
		t.Fatalf("ListWorkerProfiles len = %d, want 13", len(profiles))
	}
	// Mutating the returned copy must not affect canonical registry entries.
	profiles[0].AllowedTools[0] = "tampered"
	recon, ok := ResolveWorkerProfile(" SCOUT ")
	if !ok || recon.Name != "recon" || recon.WriteScope != ProfileWriteNone {
		t.Fatalf("ResolveWorkerProfile(scout) = (%+v, %v)", recon, ok)
	}
	if len(recon.AllowedTools) == 0 || recon.AllowedTools[0] == "tampered" {
		t.Fatalf("ListWorkerProfiles returned shallow slice")
	}
	for alias, wantName := range map[string]string{
		"architect":  "planner",
		"red":        "tester",
		"cleanup":    "refactorer",
		"security":   "auditor",
		"triage":     "debugger",
		"documenter": "docs",
	} {
		got, ok := ResolveWorkerProfile(alias)
		if !ok || got.Name != wantName {
			t.Fatalf("ResolveWorkerProfile(%q) = (%q, %v), want %q", alias, got.Name, ok, wantName)
		}
	}

	writeCases := []struct {
		scope   ProfileWriteScope
		path    string
		wantErr bool
	}{
		{ProfileWriteNone, "pkg/foo.go", true},
		{ProfileWriteCode, "pkg/foo.go", false},
		{ProfileWriteTests, "pkg/foo_test.go", false},
		{ProfileWriteTests, "testdata/input.json", false},
		{ProfileWriteTests, "tests/e2e.py", false},
		{ProfileWriteTests, "pkg/foo.go", true},
		{ProfileWriteDocs, "README.md", false},
		{ProfileWriteDocs, "docs/guide/arch.txt", false},
		{ProfileWriteDocs, "pkg/foo.go", true},
		{ProfileWriteEUS, "waves/plan.eus", false},
		{ProfileWriteEUS, "pkg/foo.go", true},
	}
	for _, tc := range writeCases {
		err := CheckProfileWritePath(tc.scope, tc.path)
		if (err != nil) != tc.wantErr {
			t.Errorf("CheckProfileWritePath(%q, %q) err=%v, wantErr=%v", tc.scope, tc.path, err, tc.wantErr)
		}
	}

	// Dialect rejects unknown profile attribute with EUS1202.
	bad := `swarm "bad_prof" {
  profile = "necromancer"
  worker "w1" { initial_task = "noop" }
}`
	if _, err := CompileEUS("bad_prof.eus", []byte(bad), CompileOptions{}); err == nil || !strings.Contains(err.Error(), "EUS1202") {
		t.Fatalf("expected EUS1202 on unknown profile, got %v", err)
	}

	// Concurrent read-only workers may inspect the same claimed file without BUC1101.
	roSameFile := []any{
		map[string]any{"id": "rec", "profile": "recon", "resources": []string{"pkg/shared.go"}},
		map[string]any{"id": "aud", "profile": "auditor", "resources": []string{"pkg/shared.go"}},
	}
	if diags := CheckClaims(roSameFile); len(diags) != 0 {
		t.Fatalf("read-only concurrent overlap should produce 0 diagnostics, got %+v", diags)
	}

	// Writable + read-only overlap on the same file still triggers BUC1101.
	mixedWriteRead := []any{
		map[string]any{"id": "rec", "profile": "recon", "resources": []string{"pkg/shared.go"}},
		map[string]any{"id": "imp", "profile": "implementer", "resources": []string{"pkg/shared.go"}},
	}
	diags := CheckClaims(mixedWriteRead)
	foundBUC1101 := false
	for _, d := range diags {
		if d.Code == "BUC1101" && d.Severity == eusocia.SeverityError {
			foundBUC1101 = true
			break
		}
	}
	if !foundBUC1101 {
		t.Fatalf("writable vs read-only overlap expected BUC1101, got %+v", diags)
	}
}
