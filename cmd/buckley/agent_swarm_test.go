package main

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestParseSwarmParams_ExplicitEmptyListsPropagated(t *testing.T) {
	params, err := parseSwarmParams([]byte(`{"action":"swarm","workers":[{"model":"m","initial_task":"t","allowed_tools":[],"resources":[]}],"timeout_seconds":5}`))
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

func TestParseSwarmParams_Valid(t *testing.T) {
	params, err := parseSwarmParams([]byte(`{"workers":[{"model":"openrouter/meta/muse-ember-1.1:free","initial_task":"Review auth","effort":"minimal","max_model_requests":2}],"timeout_seconds":120}`))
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

func TestParseSwarmParams_TopLevelControlsPassthroughAndDefaults(t *testing.T) {
	params, err := parseSwarmParams([]byte(`{"action":"swarm","workers":[{"model":"m","initial_task":"t"}],"timeout_seconds":120,"max_concurrency":2,"economy":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if params["max_concurrency"] != float64(2) {
		t.Fatalf("max_concurrency = %#v, want float64(2)", params["max_concurrency"])
	}
	if params["economy"] != true {
		t.Fatalf("economy = %#v, want true", params["economy"])
	}
	params, err = parseSwarmParams([]byte(`{"workers":[{"model":"m","initial_task":"t"}]}`))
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

func TestParseSwarmParams_SharedModelAndEffortForwardedWithoutModifyingWorkers(t *testing.T) {
	params, err := parseSwarmParams([]byte(`{"action":"swarm","model":"openrouter/meta/muse-ember-1.1:free","effort":"minimal","workers":[{"initial_task":"one"},{"initial_task":"two","model":"other","effort":"high"}]}`))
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

func TestParseSwarmParams_SharedModelAndEffortAbsentStayAbsent(t *testing.T) {
	params, err := parseSwarmParams([]byte(`{"workers":[{"initial_task":"t","model":"m"}]}`))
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

func TestParseSwarmParams_RejectsSharedModelAndEffort(t *testing.T) {
	for name, input := range map[string]string{
		"model_blank":   `{"workers":[],"model":"   "}`,
		"model_empty":   `{"workers":[],"model":""}`,
		"model_null":    `{"workers":[],"model":null}`,
		"model_number":  `{"workers":[],"model":1}`,
		"model_bool":    `{"workers":[],"model":true}`,
		"model_dup":     `{"workers":[],"model":"a","model":"b"}`,
		"effort_blank":  `{"workers":[],"effort":"\t "}`,
		"effort_empty":  `{"workers":[],"effort":""}`,
		"effort_null":   `{"workers":[],"effort":null}`,
		"effort_number": `{"workers":[],"effort":1}`,
		"effort_bool":   `{"workers":[],"effort":true}`,
		"effort_dup":    `{"workers":[],"effort":"a","effort":"b"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseSwarmParams([]byte(input)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestParseSwarmParams_VerificationCommand(t *testing.T) {
	params, err := parseSwarmParams([]byte(`{"workers":[],"verification_command":"  go test ./...  "}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := params["verification_command"]; got != "go test ./..." {
		t.Fatalf("verification_command = %#v, want %q", got, "go test ./...")
	}
	params, err = parseSwarmParams([]byte(`{"workers":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, present := params["verification_command"]; present {
		t.Fatalf("absent verification_command must stay absent: %#v", params)
	}
	for name, input := range map[string]string{
		"blank":     `{"workers":[],"verification_command":"   "}`,
		"empty":     `{"workers":[],"verification_command":""}`,
		"null":      `{"workers":[],"verification_command":null}`,
		"number":    `{"workers":[],"verification_command":1}`,
		"bool":      `{"workers":[],"verification_command":true}`,
		"duplicate": `{"workers":[],"verification_command":"a","verification_command":"b"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseSwarmParams([]byte(input)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestParseSwarmParams_Rejects(t *testing.T) {
	for name, input := range map[string]string{
		"trailing":               `{"workers":[]} {}`,
		"unknown":                `{"workers":[],"bogus":1}`,
		"action":                 `{"action":"run","workers":[]}`,
		"array":                  `[]`,
		"dup_top":                `{"workers":[],"workers":[]}`,
		"dup_model":              `{"workers":[{"model":"a","model":"b","initial_task":"t"}]}`,
		"dup_timeout":            `{"workers":[],"timeout_seconds":1,"timeout_seconds":2}`,
		"dup_escaped":            "{\"workers\":[{\"model\":\"a\",\"mod\\u0065l\":\"b\",\"initial_task\":\"t\"}]}",
		"dup_nested_resources":   `{"workers":[{"initial_task":"t","model":"m","resources":[{"a":1,"a":2}]}]}`,
		"dup_cap":                `{"workers":[{"initial_task":"t","model":"m","max_model_requests":1,"max_model_requests":2}]}`,
		"dup_tools":              `{"workers":[{"initial_task":"t","model":"m","allowed_tools":[],"allowed_tools":["x"]}]}`,
		"action_null":            `{"action":null,"workers":[]}`,
		"action_number":          `{"action":1,"workers":[]}`,
		"workers_null":           `{"workers":null}`,
		"workers_not_objects":    `{"workers":[1]}`,
		"timeout_string":         `{"workers":[],"timeout_seconds":"120"}`,
		"max_concurrency_string": `{"workers":[],"max_concurrency":"2"}`,
		"max_concurrency_null":   `{"workers":[],"max_concurrency":null}`,
		"max_concurrency_bool":   `{"workers":[],"max_concurrency":true}`,
		"max_concurrency_dup":    `{"workers":[],"max_concurrency":1,"max_concurrency":2}`,
		"economy_string":         `{"workers":[],"economy":"true"}`,
		"economy_null":           `{"workers":[],"economy":null}`,
		"economy_number":         `{"workers":[],"economy":1}`,
		"economy_dup":            `{"workers":[],"economy":true,"economy":false}`,
		"timeout_null":           `{"workers":[],"timeout_seconds":null}`,
		"wrong_case":             `{"Workers":[{"model":"m","initial_task":"t"}]}`,
		"workers_wrong_case":     `{"Workers":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseSwarmParams([]byte(input)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestParseSwarmParams_OverlayIsolationVerificationWrapper(t *testing.T) {
	params, err := parseSwarmParams([]byte(`{"workers":[],"overlay":true,"isolation":" overlay ","verification_wrapper":"local-heavy"}`))
	if err != nil {
		t.Fatal(err)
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
		`{"workers":[],"overlay":false}`:    false,
		`{"workers":[],"overlay":"auto"}`:   "auto",
		`{"workers":[],"overlay":" AUTO "}`: "auto",
		`{"workers":[],"overlay":"Auto"}`:   "auto",
	} {
		params, err := parseSwarmParams([]byte(input))
		if err != nil {
			t.Fatalf("%s: %v", input, err)
		}
		if params["overlay"] != want {
			t.Fatalf("%s overlay = %#v, want %#v", input, params["overlay"], want)
		}
	}
	for _, mode := range []string{"none", "shared", "overlay"} {
		params, err := parseSwarmParams([]byte(`{"workers":[],"isolation":"` + mode + `"}`))
		if err != nil {
			t.Fatalf("isolation %q: %v", mode, err)
		}
		if params["isolation"] != mode {
			t.Fatalf("isolation = %#v, want %q", params["isolation"], mode)
		}
	}
	params, err = parseSwarmParams([]byte(`{"workers":[],"verification_wrapper":""}`))
	if err != nil {
		t.Fatalf("empty verification_wrapper (valid per ValidateVerificationWrapper): %v", err)
	}
	if got, present := params["verification_wrapper"]; !present || got != "" {
		t.Fatalf("empty verification_wrapper = %#v present=%v, want present empty string", got, present)
	}
	params, err = parseSwarmParams([]byte(`{"workers":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"overlay", "isolation", "verification_wrapper"} {
		if _, present := params[key]; present {
			t.Fatalf("absent %s must stay absent: %#v", key, params)
		}
	}
}

func TestParseSwarmParams_RejectsOverlayIsolationVerificationWrapper(t *testing.T) {
	for name, input := range map[string]string{
		"overlay_string_yes":          `{"workers":[],"overlay":"yes"}`,
		"overlay_string_true":         `{"workers":[],"overlay":"true"}`,
		"overlay_string_empty":        `{"workers":[],"overlay":""}`,
		"overlay_number":              `{"workers":[],"overlay":1}`,
		"overlay_null":                `{"workers":[],"overlay":null}`,
		"overlay_dup":                 `{"workers":[],"overlay":true,"overlay":false}`,
		"isolation_empty":             `{"workers":[],"isolation":""}`,
		"isolation_blank":             `{"workers":[],"isolation":"   "}`,
		"isolation_bogus":             `{"workers":[],"isolation":"bogus"}`,
		"isolation_number":            `{"workers":[],"isolation":1}`,
		"isolation_null":              `{"workers":[],"isolation":null}`,
		"isolation_bool":              `{"workers":[],"isolation":true}`,
		"isolation_dup":               `{"workers":[],"isolation":"none","isolation":"shared"}`,
		"verification_wrapper_bogus":  `{"workers":[],"verification_wrapper":"bogus-wrapper"}`,
		"verification_wrapper_number": `{"workers":[],"verification_wrapper":1}`,
		"verification_wrapper_null":   `{"workers":[],"verification_wrapper":null}`,
		"verification_wrapper_bool":   `{"workers":[],"verification_wrapper":true}`,
		"verification_wrapper_dup":    `{"workers":[],"verification_wrapper":"local-heavy","verification_wrapper":"local-heavy"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseSwarmParams([]byte(input)); err == nil {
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
	missing := filepath.Join(t.TempDir(), "missing.json")
	for name, args := range map[string][]string{
		"verification_wrapper_equals":   {"--verification-wrapper=local-heavy", "--file", missing},
		"verification_wrapper_separate": {"--verification-wrapper", "local-heavy", "--file", missing},
		"isolation_equals":              {"--isolation=overlay", "--file", missing},
		"isolation_separate":            {"--isolation", "shared", "--file", missing},
		"overlay":                       {"--overlay", "--file", missing},
		"no_overlay":                    {"--no-overlay", "--file", missing},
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

func TestParseSwarmParams_Hydrate(t *testing.T) {
	for name, tc := range map[string]struct {
		input string
		want  any
	}{
		"true":         {`{"workers":[],"hydrate":true}`, true},
		"false":        {`{"workers":[],"hydrate":false}`, false},
		"auto_upper":   {`{"workers":[],"hydrate":"AUTO"}`, "auto"},
		"auto_trimmed": {`{"workers":[],"hydrate":" Auto "}`, "auto"},
	} {
		t.Run(name, func(t *testing.T) {
			params, err := parseSwarmParams([]byte(tc.input))
			if err != nil {
				t.Fatalf("parseSwarmParams(%s): %v", tc.input, err)
			}
			if params["hydrate"] != tc.want {
				t.Fatalf("hydrate = %v, want %v", params["hydrate"], tc.want)
			}
		})
	}
	if _, err := parseSwarmParams([]byte(`{"workers":[],"hydrate":"yes"}`)); err == nil {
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

func TestParseSwarmParams_V2Fields(t *testing.T) {
	params, err := parseSwarmParams([]byte(`{
		"workers": [],
		"swarm_id": "sw_v2",
		"verification_command": "auto",
		"handoff": true,
		"max_retries": 2,
		"fallback_model": "strong-model",
		"auto_repair": true,
		"repair_model": "repair-model",
		"max_repair_attempts": 1,
		"commit_policy": "COMPLETED",
		"pause_after": ["stage1"],
		"progress": true,
		"auto_commit": true,
		"commit_push": false
	}`))
	if err != nil {
		t.Fatalf("parseSwarmParams v2: %v", err)
	}
	if params["swarm_id"] != "sw_v2" || params["verification_command"] != "auto" || params["commit_policy"] != "completed" {
		t.Fatalf("unexpected v2 normalized params: %+v", params)
	}
	if params["max_retries"] != 2 || params["auto_commit"] != true || params["commit_push"] != false {
		t.Fatalf("unexpected v2 scalar params: %+v", params)
	}

	for _, bad := range []string{
		`{"workers":[],"commit_policy":"bogus"}`,
		`{"workers":[],"max_retries":9}`,
		`{"workers":[],"auto_commit":"yes"}`,
		`{"workers":[],"max_repair_attempts":5}`,
		`{"workers":[],"pause_after":[""]}`,
	} {
		if _, err := parseSwarmParams([]byte(bad)); err == nil {
			t.Errorf("expected parseSwarmParams(%s) error", bad)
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
		{"resume_file_conflict", []string{"--resume", "sw1", "--file", "req.json"}},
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
		params, err := parseSwarmParams([]byte(`{"execution_mode":"` + mode + `","workers":[]}`))
		if err != nil {
			t.Fatalf("parseSwarmParams(%q): %v", mode, err)
		}
		if got, _ := params["execution_mode"].(string); got != strings.ToLower(mode) {
			t.Fatalf("execution_mode = %q, want %q", got, strings.ToLower(mode))
		}
	}
	if _, err := parseSwarmParams([]byte(`{"execution_mode":"bogus","workers":[]}`)); err == nil {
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
