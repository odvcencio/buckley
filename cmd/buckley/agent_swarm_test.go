package main

import (
	"testing"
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
