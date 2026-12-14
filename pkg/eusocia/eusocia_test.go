package eusocia

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func semanticJSONEqual(t *testing.T, aBytes, bBytes []byte) {
	t.Helper()
	var a, b any
	decA := json.NewDecoder(bytes.NewReader(aBytes))
	decA.UseNumber()
	if err := decA.Decode(&a); err != nil {
		t.Fatalf("decode A: %v\n%s", err, string(aBytes))
	}
	decB := json.NewDecoder(bytes.NewReader(bBytes))
	decB.UseNumber()
	if err := decB.Decode(&b); err != nil {
		t.Fatalf("decode B: %v\n%s", err, string(bBytes))
	}
	if !semanticValueEqual(a, b) {
		t.Fatalf("semantic JSON mismatch:\n--- A ---\n%s\n--- B ---\n%s", string(aBytes), string(bBytes))
	}
}

func semanticValueEqual(a, b any) bool {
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
	case json.Number:
		vb, ok := b.(json.Number)
		if !ok {
			return false
		}
		if va.String() == vb.String() {
			return true
		}
		fa, erra := va.Float64()
		fb, errb := vb.Float64()
		return erra == nil && errb == nil && math.Abs(fa-fb) <= 1e-12
	case []any:
		vb, ok := b.([]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for i := range va {
			if !semanticValueEqual(va[i], vb[i]) {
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
			if !semanticValueEqual(valA, valB) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func TestMigrateAndLowerRoundTripAllFieldsAndEdgeCases(t *testing.T) {
	rawJSON := []byte(`{
  "action": "swarm",
  "timeout_seconds": 600,
  "max_concurrency": 3,
  "economy": false,
  "model": "openrouter/meta/muse-ember-1.1:free",
  "effort": "medium",
  "verification_command": "go test ./...",
  "overlay": true,
  "hydrate": "auto",
  "isolation": "overlay",
  "execution_mode": "inproc",
  "verification_wrapper": "local-heavy",
  "swarm_id": "swarm_test_roundtrip",
  "handoff": true,
  "max_retries": 0,
  "fallback_model": "openrouter/qwen/qwen3-coder:free",
  "auto_repair": false,
  "repair_model": "openrouter/meta/muse-ember-1.1:free",
  "max_repair_attempts": 1,
  "commit_policy": "completed",
  "pause_after": ["alpha"],
  "progress": true,
  "auto_commit": false,
  "commit_push": false,
  "worker_defaults": {
    "model": "openrouter/meta/muse-ember-1.1:free",
    "effort": "low",
    "max_model_requests": 12
  },
  "dry_run": true,
  "scratch": false,
  "max_verify_concurrency": 1,
  "model_pool": ["m1", "m2"],
  "promote_by_initiative": true,
  "auto_context": true,
  "quality_gates": [
    {"name": "vet", "command": "go vet ./...", "timeout_seconds": 60, "required": true}
  ],
  "bisect_on_verify_failure": true,
  "allow_self_spawn": false,
  "workers": [
    {
      "id": "alpha",
      "initial_task": "Line 1 with \"quotes\" and ` + "`backticks`" + ` and λ Unicode\nLine 2 preserves indent:\n  - bullet",
      "model": "m-alpha",
      "effort": "high",
      "allowed_tools": [],
      "max_model_requests": 0,
      "max_tool_calls": 20,
      "max_cost_usd": 0.25,
      "timeout_seconds": 120,
      "resources": ["pkg/a/one.go"],
      "verification_command": "go test ./pkg/a",
      "isolation": "none",
      "depends_on": [],
      "hydrate": false,
      "role": "implementer",
      "gate": null,
      "handoff": false,
      "max_retries": 2,
      "fallback_model": null,
      "pause_before": false,
      "auto_commit": true,
      "initiative": "core",
      "auto_context": false,
      "race_models": ["r1", "r2"]
    },
    {
      "id": "beta",
      "depends_on": ["alpha"],
      "resources": ["pkg/b/two.go"],
      "initial_task": "Trailing newline and quote check\"\n"
    },
    {
      "id": "w-1",
      "depends_on": ["defaults", "alpha"],
      "resources": ["pkg/c/three.go"],
      "initial_task": "Contains \"\"\"triple\"\"\" quotes\nand backslash\\"
    },
    {
      "id": "defaults",
      "depends_on": ["alpha"],
      "resources": ["pkg/d/four.go"],
      "initial_task": "Keyword worker identifier"
    },
    {
      "resources": ["pkg/e/five.go"],
      "initial_task": "Anonymous worker with no id"
    }
  ]
}`)

	eusBytes, err := MigrateJSONToEUS(rawJSON)
	if err != nil {
		t.Fatalf("MigrateJSONToEUS: %v", err)
	}
	eusStr := string(eusBytes)
	if !strings.Contains(eusStr, "after alpha\n") {
		t.Fatalf("expected idiomatic `after alpha` in migrated .eus:\n%s", eusStr)
	}
    if !strings.Contains(eusStr, "depends_on = [\"defaults\", \"alpha\"]") {
		t.Fatalf("expected keyword dep `defaults` to remain depends_on list:\n%s", eusStr)
	}
	if !strings.Contains(eusStr, "worker {\n") {
		t.Fatalf("expected anonymous worker block without label:\n%s", eusStr)
	}

	lowered, err := LowerEUSToJSON("roundtrip.eus", eusBytes, LowerOptions{CheckClaims: true})
	if err != nil {
		t.Fatalf("LowerEUSToJSON: %v\nEUS:\n%s", err, eusStr)
	}

	semanticJSONEqual(t, rawJSON, lowered.JSON)

	// Re-verify explicit presence distinctions: false/0/null/[] were NOT dropped.
	var decoded map[string]any
	if err := json.Unmarshal(lowered.JSON, &decoded); err != nil {
		t.Fatalf("unmarshal lowered: %v", err)
	}
	workers := decoded["workers"].([]any)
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

func TestLowerIdiomaticControlsAndDefaults(t *testing.T) {
	src := `
swarm "idiomatic" {
  concurrency = 2
  timeout = 5m
  retry 1

  defaults "worker" {
    model = "openrouter/meta/muse-ember-1.1:free"
    timeout = 90s
    budget = $0.50
  }

  worker "scout" {
    role = "scout"
    resources = ["pkg/a/x.go"]
    initial_task = "inspect"
  }

  worker "impl" {
    after scout
    timeout_seconds = 45
    resources = ["pkg/a/x.go"]
    initial_task = "implement"
  }
}
`
	res, err := LowerEUSToJSON("idiomatic.eus", []byte(src), LowerOptions{CheckClaims: true})
	if err != nil {
		t.Fatalf("LowerEUSToJSON: %v", err)
	}
	if got := PipelineName(res.IR, "idiomatic.eus"); got != "idiomatic" {
		t.Errorf("PipelineName = %q, want idiomatic", got)
	}

	var doc map[string]any
	if err := json.Unmarshal(res.JSON, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if doc["max_concurrency"] != float64(2) || doc["timeout_seconds"] != float64(300) || doc["max_retries"] != float64(1) {
		t.Errorf("swarm control lowering mismatch: %+v", doc)
	}
	if _, bad := doc["timeout"]; bad {
		t.Errorf("raw alias timeout must not be emitted into Buckley JSON")
	}

	workers := doc["workers"].([]any)
	w0 := workers[0].(map[string]any)
	w1 := workers[1].(map[string]any)
	if w0["model"] != "openrouter/meta/muse-ember-1.1:free" || w0["timeout_seconds"] != float64(90) || w0["max_cost_usd"] != 0.5 {
		t.Errorf("w0 defaults/controls = %+v", w0)
	}
	if w1["timeout_seconds"] != float64(45) {
		t.Errorf("explicit timeout_seconds should override defaults timeout: got %v", w1["timeout_seconds"])
	}
	deps := w1["depends_on"].([]any)
	if len(deps) != 1 || deps[0] != "scout" {
		t.Errorf("w1 depends_on = %+v, want [scout]", deps)
	}
}

func TestDetectFormat(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		explicit string
		data     []byte
		want     InputFormat
		wantErr  bool
	}{
		{name: "explicit eus overrides .json", filename: "a.json", explicit: "eus", data: []byte(`{}`), want: FormatEUS},
		{name: "explicit json overrides .eus", filename: "a.eus", explicit: "json", data: []byte(`swarm {}`), want: FormatJSON},
		{name: "invalid explicit", filename: "a.json", explicit: "yaml", data: []byte(`{}`), wantErr: true},
		{name: "ext .eus", filename: "dir/run.eus", explicit: "auto", data: []byte(`unknown`), want: FormatEUS},
		{name: "ext .json", filename: "dir/run.json", data: []byte(`{}`), want: FormatJSON},
		{name: "bom + json never falls back to eus", data: []byte("\xEF\xBB\xBF \n {\"bad json"), want: FormatJSON},
		{name: "eus keyword swarm", data: []byte("  swarm \"x\" {}"), want: FormatEUS},
		{name: "eus line comment", data: []byte("// comment\nswarm {}"), want: FormatEUS},
		{name: "eus hash comment", data: []byte("# comment\nswarm {}"), want: FormatEUS},
		{name: "empty error", data: []byte("   "), wantErr: true},
		{name: "unknown content", data: []byte("random prose"), wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DetectFormat(tc.filename, tc.explicit, tc.data)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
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
	res, err := LowerEUSToJSON("legacy.eus", []byte(src), LowerOptions{})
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

	resOK, err := LowerEUSToJSON("legacy.eus", []byte(src), LowerOptions{AllowSunset: true})
	if err != nil {
		t.Fatalf("expected AllowSunset: true to succeed, got %v", err)
	}
	if len(resOK.JSON) == 0 {
		t.Fatal("expected lowered JSON")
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

	dupID := `{"workers":[{"id":"a","resources":["pkg/x/a.go"]},{"id":"a","resources":["pkg/x/b.go"]}]}`
	if diags := CheckClaims([]byte(dupID)); !hasCode(diags, "BUC1001", eusocia.SeverityError) {
		t.Errorf("expected BUC1001, got %+v", diags)
	}

	unknownDep := `{"workers":[{"id":"a","depends_on":["missing"]}]}`
	if diags := CheckClaims([]byte(unknownDep)); !hasCode(diags, "BUC1002", eusocia.SeverityError) {
		t.Errorf("expected BUC1002, got %+v", diags)
	}

	wholeOverlap := `{"workers":[{"id":"a","resources":["pkg/x/a.go"]},{"id":"b","resources":["pkg/x/a.go"]}]}`
	if diags := CheckClaims([]byte(wholeOverlap)); !hasCode(diags, "BUC1101", eusocia.SeverityError) {
		t.Errorf("expected BUC1101, got %+v", diags)
	}

	declOverlap := `{"workers":[{"id":"a","resources":["pkg/x/a.go::decl:Foo"]},{"id":"b","resources":["pkg/x/a.go::decl:Foo"]}]}`
	if diags := CheckClaims([]byte(declOverlap)); !hasCode(diags, "BUC1102", eusocia.SeverityError) {
		t.Errorf("expected BUC1102, got %+v", diags)
	}

	mixedOverlap := `{"workers":[{"id":"a","resources":["pkg/x/a.go"]},{"id":"b","resources":["pkg/x/a.go::decl:Foo"]}]}`
	if diags := CheckClaims([]byte(mixedOverlap)); !hasCode(diags, "BUC1103", eusocia.SeverityError) {
		t.Errorf("expected BUC1103, got %+v", diags)
	}

	samePkg := `{"workers":[{"id":"a","role":"implementer","resources":["pkg/x/a.go"]},{"id":"b","role":"implementer","resources":["pkg/x/b.go"]}]}`
	diagsSamePkg := CheckClaims([]byte(samePkg))
	if !hasCode(diagsSamePkg, "BUC1105", eusocia.SeverityWarning) || eusocia.HasErrors(diagsSamePkg) {
		t.Errorf("expected BUC1105 warning only, got %+v", diagsSamePkg)
	}

	// Sequential dependencies (direct or transitive) clear overlaps and package warnings.
	ordered := `{"workers":[{"id":"a","resources":["pkg/x/a.go"]},{"id":"mid","depends_on":["a"]},{"id":"b","depends_on":["mid"],"resources":["pkg/x/a.go"]}]}`
	if diags := CheckClaims([]byte(ordered)); len(diags) != 0 {
		t.Errorf("expected transitive dependency to clear claim conflicts, got %+v", diags)
	}
}

func TestDecodeWireJSONRejectsDuplicatesAndTrailingTokens(t *testing.T) {
	if _, err := DecodeWireJSON([]byte(`{"nested":{"a":1,"a":2}}`)); err == nil {
		t.Error("expected duplicate key error")
	}
	if _, err := DecodeWireJSON([]byte(`{"a":1}{"b":2}`)); err == nil {
		t.Error("expected trailing token error")
	}
	if _, err := DecodeWireJSON([]byte(`[1, 2]`)); err == nil {
		t.Error("expected non-object root error")
	}
}

func TestLowerCellIsolationAndEffort(t *testing.T) {
	src := `
swarm "cell_swarm" {
  isolation = "cell"
  effort = "off"
  model = "anthropic/claude-haiku-5-5"
  worker "w1" {
    isolation = "cell"
    effort = "off"
    resources = ["pkg/a/x.go"]
    initial_task = "verify inside cell"
  }
}
`
	res, err := LowerEUSToJSON("cell.eus", []byte(src), LowerOptions{CheckClaims: true})
	if err != nil {
		t.Fatalf("LowerEUSToJSON: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(res.JSON, &obj); err != nil {
		t.Fatal(err)
	}
	if obj["isolation"] != "cell" || obj["effort"] != "off" {
		t.Fatalf("swarm isolation=%v effort=%v", obj["isolation"], obj["effort"])
	}
	ws := obj["workers"].([]any)
	w0 := ws[0].(map[string]any)
	if w0["isolation"] != "cell" || w0["effort"] != "off" {
		t.Fatalf("worker isolation=%v effort=%v", w0["isolation"], w0["effort"])
	}
}
