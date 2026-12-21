package main

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func compileTestSwarm(t *testing.T, src string) (map[string]any, error) {
	t.Helper()
	params, _, err := compileSwarmRequest("test.eus", []byte(src), false, "", nil)
	return params, err
}

func TestCompileSwarmRequest_ExplicitEmptyListsPropagated(t *testing.T) {
	params, err := compileTestSwarm(t, `
swarm {
  timeout_seconds = 5
  worker {
    model = "m"
    initial_task = "t"
    allowed_tools = []
    resources = []
  }
}
`)
	if err != nil {
		t.Fatal(err)
	}
	workers := params["workers"].([]any)
	w := workers[0].(map[string]any)
	if v, ok := w["allowed_tools"].([]any); !ok || v == nil || len(v) != 0 {
		t.Fatalf("allowed_tools = %#v, want non-nil empty", w["allowed_tools"])
	}
	if v, ok := w["resources"].([]any); !ok || v == nil || len(v) != 0 {
		t.Fatalf("resources = %#v, want non-nil empty", w["resources"])
	}
	if params["timeout_seconds"] != float64(5) {
		t.Fatalf("timeout = %#v", params["timeout_seconds"])
	}
}

func TestCompileSwarmRequest_Valid(t *testing.T) {
	params, err := compileTestSwarm(t, `
swarm {
  timeout_seconds = 120
  worker {
    model = "openrouter/meta/muse-ember-1.1:free"
    initial_task = "Review auth"
    effort = "minimal"
    max_model_requests = 2
  }
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if params["action"] != "swarm" {
		t.Fatalf("action = %v", params["action"])
	}
	workers, ok := params["workers"].([]any)
	if !ok || len(workers) != 1 {
		t.Fatalf("workers = %#v, want []any of len 1", params["workers"])
	}
	first, ok := workers[0].(map[string]any)
	if !ok || first["initial_task"] != "Review auth" {
		t.Fatalf("workers[0] = %#v", workers[0])
	}
	if params["timeout_seconds"] != float64(120) {
		t.Fatalf("timeout_seconds = %#v, want float64(120)", params["timeout_seconds"])
	}
}

func TestCompileSwarmRequest_TopLevelControlsPassthroughAndDefaults(t *testing.T) {
	params, err := compileTestSwarm(t, `
swarm {
  action = "swarm"
  timeout_seconds = 120
  max_concurrency = 2
  economy = true
  worker {
    model = "m"
    initial_task = "t"
  }
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if params["max_concurrency"] != float64(2) {
		t.Fatalf("max_concurrency = %#v, want float64(2)", params["max_concurrency"])
	}
	if params["economy"] != true {
		t.Fatalf("economy = %#v, want true", params["economy"])
	}
	params, err = compileTestSwarm(t, `
swarm {
  worker {
    model = "m"
    initial_task = "t"
  }
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := params["max_concurrency"]; present {
		t.Fatalf("absent max_concurrency must stay absent: %#v", params)
	}
	if _, present := params["economy"]; present {
		t.Fatalf("absent economy must stay absent: %#v", params)
	}
}

func TestCompileSwarmRequest_SharedModelAndEffortForwardedWithoutModifyingWorkers(t *testing.T) {
	params, err := compileTestSwarm(t, `
swarm {
  action = "swarm"
  model = "openrouter/meta/muse-ember-1.1:free"
  effort = "minimal"
  worker "one" {
    initial_task = "one"
  }
  worker "two" {
    initial_task = "two"
    model = "other"
    effort = "high"
  }
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if params["model"] != "openrouter/meta/muse-ember-1.1:free" {
		t.Fatalf("model = %#v", params["model"])
	}
	if params["effort"] != "minimal" {
		t.Fatalf("effort = %#v", params["effort"])
	}
	workers := params["workers"].([]any)
	first := workers[0].(map[string]any)
	if _, present := first["model"]; present {
		t.Fatalf("first worker model must stay absent: %#v", first)
	}
	if _, present := first["effort"]; present {
		t.Fatalf("first worker effort must stay absent: %#v", first)
	}
	second := workers[1].(map[string]any)
	if second["model"] != "other" || second["effort"] != "high" {
		t.Fatalf("second worker = %#v", second)
	}
}

func TestCompileSwarmRequest_SharedModelAndEffortAbsentStayAbsent(t *testing.T) {
	params, err := compileTestSwarm(t, `
swarm {
  worker {
    initial_task = "t"
    model = "m"
  }
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := params["model"]; present {
		t.Fatalf("absent model must stay absent: %#v", params)
	}
	if _, present := params["effort"]; present {
		t.Fatalf("absent effort must stay absent: %#v", params)
	}
}

func TestCompileSwarmRequest_RejectsSharedModelAndEffort(t *testing.T) {
	for name, input := range map[string]string{
		"model_blank":   `swarm { workers = [] model = "   " }`,
		"model_empty":   `swarm { workers = [] model = "" }`,
		"model_null":    `swarm { workers = [] model = null }`,
		"model_number":  `swarm { workers = [] model = 1 }`,
		"model_bool":    `swarm { workers = [] model = true }`,
		"model_dup":     `swarm { workers = [] model = "a" model = "b" }`,
		"effort_blank":  `swarm { workers = [] effort = "\t " }`,
		"effort_empty":  `swarm { workers = [] effort = "" }`,
		"effort_null":   `swarm { workers = [] effort = null }`,
		"effort_number": `swarm { workers = [] effort = 1 }`,
		"effort_bool":   `swarm { workers = [] effort = true }`,
		"effort_dup":    `swarm { workers = [] effort = "a" effort = "b" }`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := compileTestSwarm(t, input); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestCompileSwarmRequest_VerificationCommand(t *testing.T) {
	params, err := compileTestSwarm(t, `
swarm {
  workers = []
  verification_command = "  go test ./...  "
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if got := params["verification_command"]; got != "go test ./..." {
		t.Fatalf("verification_command = %#v, want %q", got, "go test ./...")
	}
	params, err = compileTestSwarm(t, `swarm { workers = [] }`)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := params["verification_command"]; present {
		t.Fatalf("absent verification_command must stay absent: %#v", params)
	}
	for name, input := range map[string]string{
		"blank":     `swarm { workers = [] verification_command = "   " }`,
		"empty":     `swarm { workers = [] verification_command = "" }`,
		"null":      `swarm { workers = [] verification_command = null }`,
		"number":    `swarm { workers = [] verification_command = 1 }`,
		"bool":      `swarm { workers = [] verification_command = true }`,
		"duplicate": `swarm { workers = [] verification_command = "a" verification_command = "b" }`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := compileTestSwarm(t, input); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestCompileSwarmRequest_Rejects(t *testing.T) {
	for name, input := range map[string]string{
		"json_object":            `{"workers":[]}`,
		"no_swarm_block":         `pipeline "p" { shell "s" { command = "true" } }`,
		"unknown":                `swarm { workers = [] bogus = 1 }`,
		"action":                 `swarm { action = "run" workers = [] }`,
		"dup_timeout":            `swarm { workers = [] timeout_seconds = 1 timeout_seconds = 2 }`,
		"dup_model":              `swarm { worker { model = "a" model = "b" initial_task = "t" } }`,
		"action_null":            `swarm { action = null workers = [] }`,
		"action_number":          `swarm { action = 1 workers = [] }`,
		"workers_null":           `swarm { workers = null }`,
		"workers_not_objects":    `swarm { workers = [1] }`,
		"timeout_string":         `swarm { workers = [] timeout_seconds = "120" }`,
		"max_concurrency_string": `swarm { workers = [] max_concurrency = "2" }`,
		"max_concurrency_null":   `swarm { workers = [] max_concurrency = null }`,
		"max_concurrency_bool":   `swarm { workers = [] max_concurrency = true }`,
		"max_concurrency_dup":    `swarm { workers = [] max_concurrency = 1 max_concurrency = 2 }`,
		"economy_string":         `swarm { workers = [] economy = "true" }`,
		"economy_null":           `swarm { workers = [] economy = null }`,
		"economy_number":         `swarm { workers = [] economy = 1 }`,
		"economy_dup":            `swarm { workers = [] economy = true economy = false }`,
		"timeout_null":           `swarm { workers = [] timeout_seconds = null }`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := compileTestSwarm(t, input); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestCompileSwarmRequest_OverlayIsolationVerificationWrapper(t *testing.T) {
	params, err := compileTestSwarm(t, `
swarm {
  workers = []
  overlay = true
  isolation = "overlay"
  verification_wrapper = "local-heavy"
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if envParams, envErr := validateSwarmEnvelope(map[string]any{
		"workers":   []any{},
		"isolation": " overlay ",
	}); envErr != nil || envParams["isolation"] != "overlay" {
		t.Fatalf("validateSwarmEnvelope whitespace trim = (%+v, %v), want isolation=overlay", envParams, envErr)
	}
	if params["overlay"] != true {
		t.Fatalf("overlay = %#v, want true", params["overlay"])
	}
	if params["isolation"] != "overlay" {
		t.Fatalf("isolation = %#v, want %q", params["isolation"], "overlay")
	}
	if params["verification_wrapper"] != "local-heavy" {
		t.Fatalf("verification_wrapper = %#v, want %q", params["verification_wrapper"], "local-heavy")
	}
	for input, want := range map[string]any{
		`swarm { workers = [] overlay = false }`:    false,
		`swarm { workers = [] overlay = "auto" }`:   "auto",
		`swarm { workers = [] overlay = " AUTO " }`: "auto",
		`swarm { workers = [] overlay = "Auto" }`:   "auto",
	} {
		params, err := compileTestSwarm(t, input)
		if err != nil {
			t.Fatalf("%s: %v", input, err)
		}
		if params["overlay"] != want {
			t.Fatalf("%s overlay = %#v, want %#v", input, params["overlay"], want)
		}
	}
	for _, mode := range []string{"none", "shared", "overlay", "cell"} {
		params, err := compileTestSwarm(t, `swarm { workers = [] isolation = "`+mode+`" }`)
		if err != nil {
			t.Fatalf("isolation %q: %v", mode, err)
		}
		if params["isolation"] != mode {
			t.Fatalf("isolation = %#v, want %q", params["isolation"], mode)
		}
	}
	params, err = compileTestSwarm(t, `swarm { workers = [] verification_wrapper = "" }`)
	if err != nil {
		t.Fatalf("empty verification_wrapper (valid per ValidateVerificationWrapper): %v", err)
	}
	if got, present := params["verification_wrapper"]; !present || got != "" {
		t.Fatalf("empty verification_wrapper = %#v present=%v, want present empty string", got, present)
	}
	params, err = compileTestSwarm(t, `swarm { workers = [] }`)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"overlay", "isolation", "verification_wrapper"} {
		if _, present := params[key]; present {
			t.Fatalf("absent %s must stay absent: %#v", key, params)
		}
	}
}

func TestCompileSwarmRequest_RejectsOverlayIsolationVerificationWrapper(t *testing.T) {
	for name, input := range map[string]string{
		"overlay_string_yes":          `swarm { workers = [] overlay = "yes" }`,
		"overlay_string_true":         `swarm { workers = [] overlay = "true" }`,
		"overlay_string_empty":        `swarm { workers = [] overlay = "" }`,
		"overlay_number":              `swarm { workers = [] overlay = 1 }`,
		"overlay_null":                `swarm { workers = [] overlay = null }`,
		"overlay_dup":                 `swarm { workers = [] overlay = true overlay = false }`,
		"isolation_empty":             `swarm { workers = [] isolation = "" }`,
		"isolation_blank":             `swarm { workers = [] isolation = "   " }`,
		"isolation_bogus":             `swarm { workers = [] isolation = "bogus" }`,
		"isolation_number":            `swarm { workers = [] isolation = 1 }`,
		"isolation_null":              `swarm { workers = [] isolation = null }`,
		"isolation_bool":              `swarm { workers = [] isolation = true }`,
		"isolation_dup":               `swarm { workers = [] isolation = "none" isolation = "shared" }`,
		"verification_wrapper_bogus":  `swarm { workers = [] verification_wrapper = "bogus-wrapper" }`,
		"verification_wrapper_number": `swarm { workers = [] verification_wrapper = 1 }`,
		"verification_wrapper_null":   `swarm { workers = [] verification_wrapper = null }`,
		"verification_wrapper_bool":   `swarm { workers = [] verification_wrapper = true }`,
		"verification_wrapper_dup":    `swarm { workers = [] verification_wrapper = "local-heavy" verification_wrapper = "local-heavy" }`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := compileTestSwarm(t, input); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestAgentSwarm_OverlayFlagConflicts(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want []string
	}{
		"overlay_and_no_overlay":            {[]string{"--overlay", "--no-overlay"}, []string{"--overlay", "--no-overlay"}},
		"no_overlay_and_overlay":            {[]string{"--no-overlay", "--overlay"}, []string{"--overlay", "--no-overlay"}},
		"entities_and_overlay":              {[]string{"--entities", "pkg/example/example.go", "--overlay"}, []string{"--entities", "--overlay"}},
		"entities_and_verification_wrapper": {[]string{"--verification-wrapper=local-heavy", "--entities", "pkg/example/example.go"}, []string{"--entities", "--verification-wrapper"}},
		"entities_and_isolation":            {[]string{"--isolation", "overlay", "--entities", "pkg/example/example.go"}, []string{"--entities", "--isolation"}},
		"recover_and_overlay":               {[]string{"--recover-swarm=abc", "--overlay"}, []string{"--recover-swarm"}},
		"recover_and_verification_wrapper":  {[]string{"--verification-wrapper=local-heavy", "--recover-swarm=abc"}, []string{"--recover-swarm"}},
		"isolation_invalid":                 {[]string{"--isolation", "bogus"}, []string{"--isolation"}},
		"isolation_invalid_equals":          {[]string{"--isolation=bogus"}, []string{"--isolation"}},
		"isolation_missing":                 {[]string{"--isolation"}, []string{"--isolation"}},
		"verification_wrapper_invalid":      {[]string{"--verification-wrapper=bogus-wrapper"}, []string{"--verification-wrapper"}},
		"verification_wrapper_missing":      {[]string{"--verification-wrapper"}, []string{"--verification-wrapper"}},
	} {
		t.Run(name, func(t *testing.T) {
			err := runAgentSwarm(tc.args)
			if err == nil {
				t.Fatalf("args %v: expected error", tc.args)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("args %v err = %q, want substring %q", tc.args, err, want)
				}
			}
		})
	}
}

func TestAgentSwarm_VerificationWrapperFlagParsing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.eus")
	for name, args := range map[string][]string{
		"verification_wrapper_equals":   {"--verification-wrapper=local-heavy", "--file", missing},
		"verification_wrapper_separate": {"--verification-wrapper", "local-heavy", "--file", missing},
		"isolation_equals":              {"--isolation=overlay", "--file", missing},
		"isolation_separate":            {"--isolation", "shared", "--file", missing},
		"overlay":                       {"--overlay", "--file", missing},
		"no_overlay":                    {"--no-overlay", "--file", missing},
		"positional_file":               {"--isolation=cell", missing},
	} {
		t.Run(name, func(t *testing.T) {
			err := runAgentSwarm(args)
			if err == nil || !strings.Contains(err.Error(), "read swarm request") {
				t.Fatalf("args %v err = %v, want read swarm request error proving flags parsed", args, err)
			}
		})
	}
}

func TestACPToolRisk_DeclaredVerificationCommand(t *testing.T) {
	vt := builtin.NewWorkspaceVerificationTool(&builtin.ShellCommandTool{})
	vt.SetDeclaredCommand("./scripts/test.sh")
	reg := tool.NewRegistry()
	reg.Register(vt)
	if got := acpToolRiskImpact(reg, "run_verification", map[string]any{"command": "./scripts/test.sh"}); got != tool.ImpactModifying {
		t.Fatalf("run_verification declared = %v, want %v", got, tool.ImpactModifying)
	}
	if got := acpToolRiskImpact(reg, "run_shell", map[string]any{"command": "./scripts/test.sh"}); got != tool.ImpactDestructive {
		t.Fatalf("run_shell declared = %v, want %v", got, tool.ImpactDestructive)
	}
}

func TestCompileSwarmRequest_Hydrate(t *testing.T) {
	for name, tc := range map[string]struct {
		input string
		want  any
	}{
		"true":         {`swarm { workers = [] hydrate = true }`, true},
		"false":        {`swarm { workers = [] hydrate = false }`, false},
		"auto_upper":   {`swarm { workers = [] hydrate = "AUTO" }`, "auto"},
		"auto_trimmed": {`swarm { workers = [] hydrate = " Auto " }`, "auto"},
	} {
		t.Run(name, func(t *testing.T) {
			params, err := compileTestSwarm(t, tc.input)
			if err != nil {
				t.Fatalf("compileTestSwarm(%s): %v", tc.input, err)
			}
			if params["hydrate"] != tc.want {
				t.Fatalf("hydrate = %v, want %v", params["hydrate"], tc.want)
			}
		})
	}
	if _, err := compileTestSwarm(t, `swarm { workers = [] hydrate = "yes" }`); err == nil {
		t.Fatal("expected error for hydrate \"yes\"")
	}
}

func TestAgentSwarm_HydrateFlagConflicts(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want []string
	}{
		"hydrate_and_no_hydrate": {[]string{"--hydrate", "--no-hydrate"}, []string{"--hydrate", "--no-hydrate"}},
		"entities_and_hydrate":   {[]string{"--entities", "foo.go", "--hydrate"}, []string{"--entities", "--hydrate"}},
	} {
		t.Run(name, func(t *testing.T) {
			err := runAgentSwarm(tc.args)
			if err == nil {
				t.Fatalf("args %v: expected error", tc.args)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("args %v err = %q, want substring %q", tc.args, err, want)
				}
			}
		})
	}
}

func TestValidateSwarmEnvelope_AutoContinuation(t *testing.T) {
	base := func() map[string]any { return map[string]any{"workers": []any{}} }
	for _, value := range []bool{true, false} {
		env := base()
		env["auto_continue_partials"] = value
		params, err := validateSwarmEnvelope(env)
		if err != nil || params["auto_continue_partials"] != value {
			t.Fatalf("auto_continue_partials=%v: params=%v err=%v", value, params, err)
		}
	}
	for _, value := range []any{"true", 1, nil} {
		env := base()
		env["auto_continue_partials"] = value
		if _, err := validateSwarmEnvelope(env); err == nil {
			t.Fatalf("expected auto_continue_partials=%v to be rejected", value)
		}
	}
	for _, value := range []int{0, 1, 3} {
		env := base()
		env["max_continuations"] = value
		params, err := validateSwarmEnvelope(env)
		if err != nil || params["max_continuations"] != value {
			t.Fatalf("max_continuations=%d: params=%v err=%v", value, params, err)
		}
	}
	for _, value := range []any{-1, 4, 1.5, "1"} {
		env := base()
		env["max_continuations"] = value
		if _, err := validateSwarmEnvelope(env); err == nil {
			t.Fatalf("expected max_continuations=%v to be rejected", value)
		}
	}
}

func TestValidateSwarmEnvelope_MinConcurrencyAndElastic(t *testing.T) {
	base := func() map[string]any { return map[string]any{"workers": []any{}} }
	for name, tc := range map[string]struct {
		elastic any
		want    any
	}{
		"true":         {true, true},
		"false":        {false, false},
		"auto":         {"auto", "auto"},
		"auto_upper":   {"AUTO", "auto"},
		"auto_trimmed": {" Auto ", "auto"},
	} {
		t.Run("elastic_"+name, func(t *testing.T) {
			env := base()
			env["elastic"] = tc.elastic
			params, err := validateSwarmEnvelope(env)
			if err != nil {
				t.Fatalf("validateSwarmEnvelope(elastic=%v): %v", tc.elastic, err)
			}
			if params["elastic"] != tc.want {
				t.Fatalf("elastic = %v, want %v", params["elastic"], tc.want)
			}
		})
	}
	for _, bad := range []any{"yes", 1, 0} {
		env := base()
		env["elastic"] = bad
		if _, err := validateSwarmEnvelope(env); err == nil {
			t.Fatalf("expected error for elastic=%v", bad)
		}
	}

	env := base()
	env["min_concurrency"] = 2
	env["max_concurrency"] = 4
	params, err := validateSwarmEnvelope(env)
	if err != nil {
		t.Fatalf("validateSwarmEnvelope(min_concurrency=2): %v", err)
	}
	if params["min_concurrency"] != 2 {
		t.Fatalf("min_concurrency = %v, want 2", params["min_concurrency"])
	}
	for name, mutate := range map[string]func(map[string]any){
		"zero":             func(e map[string]any) { e["min_concurrency"] = 0 },
		"negative":         func(e map[string]any) { e["min_concurrency"] = -1 },
		"fractional":       func(e map[string]any) { e["min_concurrency"] = 1.5 },
		"string":           func(e map[string]any) { e["min_concurrency"] = "2" },
		"exceeds_max":      func(e map[string]any) { e["min_concurrency"] = 5; e["max_concurrency"] = 4 },
		"exceeds_max_at_0": func(e map[string]any) { e["min_concurrency"] = 5; e["max_concurrency"] = 0 },
	} {
		t.Run("min_concurrency_"+name, func(t *testing.T) {
			e := base()
			if name == "exceeds_max_at_0" {
				// max_concurrency=0 means unbounded in the envelope, so this is valid; handled below.
				mutate(e)
				if _, err := validateSwarmEnvelope(e); err != nil {
					t.Fatalf("expected no error for min=5 max=0 (unbounded), got %v", err)
				}
				return
			}
			mutate(e)
			if _, err := validateSwarmEnvelope(e); err == nil {
				t.Fatalf("expected error for envelope %v", e)
			}
		})
	}
}

func TestCompileSwarmRequest_VerificationTimeoutAndIncrementalPromotion(t *testing.T) {
	for name, tc := range map[string]struct {
		value string
		want  float64
		valid bool
	}{
		"zero":      {"0", 0, true},
		"positive":  {"300", 300, true},
		"negative":  {"-1", 0, false},
		"nan":       {"NaN", 0, false},
		"string":    {`"300"`, 0, false},
	} {
		t.Run("verify_timeout_seconds_"+name, func(t *testing.T) {
			src := "swarm {\n  verify_timeout_seconds = " + tc.value + "\n  worker {\n    model = \"m\"\n    initial_task = \"t\"\n  }\n}\n"
			params, err := compileTestSwarm(t, src)
			if !tc.valid {
				if err == nil {
					t.Fatalf("expected verify_timeout_seconds=%s to be rejected", tc.value)
				}
				return
			}
			if err != nil {
				t.Fatalf("compile verify_timeout_seconds=%s: %v", tc.value, err)
			}
			if params["verify_timeout_seconds"] != tc.want {
				t.Fatalf("verify_timeout_seconds = %#v, want %v", params["verify_timeout_seconds"], tc.want)
			}
		})
	}
	for name, tc := range map[string]struct {
		value string
		want  bool
		valid bool
	}{
		"true":     {"true", true, true},
		"false":    {"false", false, true},
		"non_bool": {"1", false, false},
	} {
		t.Run("promote_incremental_"+name, func(t *testing.T) {
			src := "swarm {\n  promote_incremental = " + tc.value + "\n  worker {\n    model = \"m\"\n    initial_task = \"t\"\n  }\n}\n"
			params, err := compileTestSwarm(t, src)
			if !tc.valid {
				if err == nil {
					t.Fatalf("expected promote_incremental=%s to be rejected", tc.value)
				}
				return
			}
			if err != nil {
				t.Fatalf("compile promote_incremental=%s: %v", tc.value, err)
			}
			if params["promote_incremental"] != tc.want {
				t.Fatalf("promote_incremental = %#v, want %v", params["promote_incremental"], tc.want)
			}
		})
	}
}

func TestAgentSwarm_ElasticMinConcurrencyFlagConflicts(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want []string
	}{
		"elastic_and_no_elastic":      {[]string{"--elastic", "--no-elastic"}, []string{"--elastic", "--no-elastic"}},
		"elastic_auto_and_no_elastic": {[]string{"--elastic=auto", "--no-elastic"}, []string{"--elastic", "--no-elastic"}},
		"elastic_invalid":             {[]string{"--elastic=bogus"}, []string{"invalid --elastic"}},
		"entities_and_elastic":        {[]string{"--entities", "foo.go", "--elastic"}, []string{"--entities", "--elastic"}},
		"entities_and_min":            {[]string{"--entities", "foo.go", "--min-concurrency", "2"}, []string{"--entities"}},
		"entities_and_verify_timeout": {[]string{"--entities", "foo.go", "--verify-timeout-seconds", "300"}, []string{"--entities"}},
		"entities_and_promote_incremental": {[]string{"--entities", "foo.go", "--promote-incremental"}, []string{"--entities"}},
		"recover_and_elastic":         {[]string{"--recover-swarm=x", "--elastic"}, []string{"--recover-swarm"}},
		"min_zero":                    {[]string{"--min-concurrency", "0"}, []string{"--min-concurrency"}},
		"min_negative_equals":         {[]string{"--min-concurrency=-1"}, []string{"--min-concurrency"}},
		"min_not_a_number":            {[]string{"--min-concurrency", "abc"}, []string{"--min-concurrency"}},
		"min_exceeds_max":             {[]string{"--min-concurrency", "5", "--max-concurrency", "2"}, []string{"--min-concurrency", "--max-concurrency"}},
	} {
		t.Run(name, func(t *testing.T) {
			err := runAgentSwarm(tc.args)
			if err == nil {
				t.Fatalf("args %v: expected error", tc.args)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("args %v err = %q, want substring %q", tc.args, err, want)
				}
			}
		})
	}
}

func TestSwarmProfileInspectPrintsDefaults(t *testing.T) {
	var buf strings.Builder
	if err := runSwarmCtlProfilesTo([]string{"implementer"}, &buf); err != nil {
		t.Fatalf("runSwarmCtlProfilesTo(implementer): %v", err)
	}
	out := buf.String()
	for _, want := range []string{"DefaultEffort: low", "DefaultAutoContext: true"} {
		if !strings.Contains(out, want) {
			t.Fatalf("profile output missing %q, got:\n%s", want, out)
		}
	}
}

func TestCompileSwarmRequest_V2Fields(t *testing.T) {
	params, err := compileTestSwarm(t, `
swarm {
  workers = []
  swarm_id = "sw_v2"
  verification_command = "auto"
  handoff = true
  max_retries = 2
  fallback_model = "strong-model"
  auto_repair = true
  repair_model = "repair-model"
  max_repair_attempts = 1
  commit_policy = "COMPLETED"
  pause_after = ["stage1"]
  progress = true
  auto_commit = true
  commit_push = false
}
`)
	if err != nil {
		t.Fatalf("compileTestSwarm v2: %v", err)
	}
	if params["swarm_id"] != "sw_v2" || params["verification_command"] != "auto" || params["commit_policy"] != "completed" {
		t.Fatalf("unexpected v2 normalized params: %+v", params)
	}
	if params["max_retries"] != 2 || params["auto_commit"] != true || params["commit_push"] != false {
		t.Fatalf("unexpected v2 scalar params: %+v", params)
	}

	for _, bad := range []string{
		`swarm { workers = [] commit_policy = "bogus" }`,
		`swarm { workers = [] max_retries = 9 }`,
		`swarm { workers = [] auto_commit = "yes" }`,
		`swarm { workers = [] max_repair_attempts = 5 }`,
		`swarm { workers = [] pause_after = [""] }`,
	} {
		if _, err := compileTestSwarm(t, bad); err == nil {
			t.Errorf("expected compileTestSwarm(%s) error", bad)
		}
	}
}

func TestAgentSwarm_V2FlagConflicts(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"auto_commit_conflict", []string{"--auto-commit", "--no-auto-commit"}},
		{"detach_resume_conflict", []string{"--detach", "--resume", "sw1"}},
		{"detach_entities_conflict", []string{"--detach", "--entities", "foo.go"}},
		{"resume_file_conflict", []string{"--resume", "sw1", "--file", "req.eus"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := runAgentSwarm(tc.args); err == nil {
				t.Fatalf("args %v expected error", tc.args)
			}
		})
	}
}

func TestAgentSwarm_ExecutionModeFlagAndEnvelope(t *testing.T) {
	for _, mode := range []string{"auto", "INPROC", "process"} {
		params, err := compileTestSwarm(t, `swarm { execution_mode = "`+mode+`" workers = [] }`)
		if err != nil {
			t.Fatalf("compileTestSwarm(%q): %v", mode, err)
		}
		if got, _ := params["execution_mode"].(string); got != strings.ToLower(mode) {
			t.Fatalf("execution_mode = %q, want %q", got, strings.ToLower(mode))
		}
	}
	if _, err := compileTestSwarm(t, `swarm { execution_mode = "bogus" workers = [] }`); err == nil {
		t.Fatal("expected error for bogus execution_mode")
	}
	if err := runAgentSwarm([]string{"--execution-mode", "bogus"}); err == nil {
		t.Fatal("expected CLI error for invalid --execution-mode")
	}
	if err := runAgentSwarm([]string{"--execution-mode=inproc", "--entities", "foo.go"}); err == nil {
		t.Fatal("expected CLI error combining --execution-mode and --entities")
	}
}

func TestExtractSwarmModels(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params map[string]any
		want   []string
	}{
		{
			name:   "nil_params",
			params: nil,
			want:   nil,
		},
		{
			name:   "empty_params",
			params: map[string]any{},
			want:   nil,
		},
		{
			name: "empty_collections",
			params: map[string]any{
				"model_pool":      []string{},
				"worker_defaults": map[string]any{},
				"workers":         []any{},
			},
			want: nil,
		},
		{
			name: "top_level_defaults_pool_workers_and_race_models_deduped_in_order",
			params: map[string]any{
				"model":           " top ",
				"fallback_model":  "fallback",
				"repair_model":    "repair",
				"model_pool":      []string{"pool-a", "top", " pool-b "},
				"worker_defaults": map[string]any{"model": "default"},
				"workers": []any{
					map[string]any{
						"model":          "worker-a",
						"fallback_model": "worker-fallback",
						"race_models":    []any{"race-a", "worker-a", " race-b "},
					},
					map[string]any{
						"model":       "fallback",
						"race_models": []string{"race-c", "pool-a"},
					},
					"not-a-worker",
				},
			},
			want: []string{"top", "fallback", "repair", "pool-a", "pool-b", "default", "worker-a", "worker-fallback", "race-a", "race-b", "race-c"},
		},
		{
			name: "blank_and_non_string_values_ignored",
			params: map[string]any{
				"model":           "  ",
				"fallback_model":  42,
				"repair_model":    nil,
				"model_pool":      []any{"", "  ", 7, "pool", nil},
				"worker_defaults": map[string]any{"model": ""},
				"workers": []any{
					map[string]any{"model": 123, "fallback_model": " wf ", "race_models": []any{"", "race"}},
					map[string]any{"model": "wf"},
				},
			},
			want: []string{"pool", "wf", "race"},
		},
		{
			name: "typed_workers_slice",
			params: map[string]any{
				"workers": []map[string]any{
					{"model": "typed", "race_models": []string{"typed-race", "typed"}},
				},
			},
			want: []string{"typed", "typed-race"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractSwarmModels(tc.params); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("extractSwarmModels(%#v) = %#v, want %#v", tc.params, got, tc.want)
			}
		})
	}
}
