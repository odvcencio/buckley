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

func TestParseSwarmParams_Rejects(t *testing.T) {
	for name, input := range map[string]string{
		"trailing":             `{"workers":[]} {}`,
		"unknown":              `{"workers":[],"bogus":1}`,
		"action":               `{"action":"run","workers":[]}`,
		"array":                `[]`,
		"dup_top":              `{"workers":[],"workers":[]}`,
		"dup_model":            `{"workers":[{"model":"a","model":"b","initial_task":"t"}]}`,
		"dup_timeout":          `{"workers":[],"timeout_seconds":1,"timeout_seconds":2}`,
		"dup_escaped":          "{\"workers\":[{\"model\":\"a\",\"mod\\u0065l\":\"b\",\"initial_task\":\"t\"}]}",
		"dup_nested_resources": `{"workers":[{"initial_task":"t","model":"m","resources":[{"a":1,"a":2}]}]}`,
		"dup_cap":              `{"workers":[{"initial_task":"t","model":"m","max_model_requests":1,"max_model_requests":2}]}`,
		"dup_tools":            `{"workers":[{"initial_task":"t","model":"m","allowed_tools":[],"allowed_tools":["x"]}]}`,
		"action_null":          `{"action":null,"workers":[]}`,
		"action_number":        `{"action":1,"workers":[]}`,
		"workers_null":         `{"workers":null}`,
		"workers_not_objects":  `{"workers":[1]}`,
		"timeout_string":       `{"workers":[],"timeout_seconds":"120"}`,
		"timeout_null":         `{"workers":[],"timeout_seconds":null}`,
		"wrong_case":           `{"Workers":[{"model":"m","initial_task":"t"}]}`,
		"workers_wrong_case":   `{"Workers":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseSwarmParams([]byte(input)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}
