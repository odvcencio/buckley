package builtin

import (
	"context"
	"strings"
	"testing"
)

func TestSubagentSwarmEusSourceExpansion(t *testing.T) {
	tool := &SubagentTool{workDir: t.TempDir()}

	// Dry-run swarm using top-level `eus`, typed `params`, and explicit caller override.
	res, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action": "swarm",
		"model":  "override-model",
		"params": map[string]any{"res_path": "pkg/a/x.go"},
		"eus": `
param res_path: string = "pkg/default.go"

swarm "inline" {
  model = "default-model"
  dry_run = true

  worker "a" {
    resources = [res_path]
    initial_task = "first"
  }
  worker "b" {
    after a
    resources = [res_path]
    initial_task = "second"
  }
}
`,
	}, false, nil, nil, false)
	if err != nil {
		t.Fatalf("runSwarm returned err: %v", err)
	}
	if res == nil || !res.Success {
		t.Fatalf("expected dry-run swarm success, got res=%+v", res)
	}

	// Object and string `source` forms also work for Eusocia.
	srcRes, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action": "swarm",
		"source": map[string]any{
			"format": "eus",
			"text": `
swarm "obj" {
  model = "m"
  dry_run = true
  worker "w" { initial_task = "ok" }
}
`,
		},
	}, false, nil, nil, false)
	if err != nil || srcRes == nil || !srcRes.Success {
		t.Fatalf("expected source object dry-run success, got res=%+v err=%v", srcRes, err)
	}

	strSrcRes, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action": "swarm",
		"source": `
swarm "str" {
  model = "m"
  dry_run = true
  worker "w" { initial_task = "ok" }
}
`,
	}, false, nil, nil, false)
	if err != nil || strSrcRes == nil || !strSrcRes.Success {
		t.Fatalf("expected source string dry-run success, got res=%+v err=%v", strSrcRes, err)
	}

	// JSON source.format is explicitly rejected.
	jsonReject, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action": "swarm",
		"source": map[string]any{
			"format": "json",
			"text":   `{"workers":[]}`,
		},
	}, false, nil, nil, false)
	if err != nil || jsonReject == nil || jsonReject.Success || !strings.Contains(jsonReject.Error, "eus") {
		t.Fatalf("expected explicit rejection of source.format=json, got res=%+v err=%v", jsonReject, err)
	}

	// Claim overlap must be rejected cleanly via tool error result.
	overlapRes, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action": "swarm",
		"eus": `
swarm "bad" {
  worker "a" { resources = ["pkg/a/x.go"] initial_task = "one" }
  worker "b" { resources = ["pkg/a/x.go"] initial_task = "two" }
}
`,
	}, false, nil, nil, false)
	if err != nil {
		t.Fatalf("unexpected go error: %v", err)
	}
	if overlapRes == nil || overlapRes.Success || !strings.Contains(overlapRes.Error, "BUC1101") {
		t.Fatalf("expected BUC1101 tool error, got %+v", overlapRes)
	}

	// Sunset check rejects unless allow_sunset is true.
	sunsetSrc := `
lifecycle {
  status = "sunset"
  reason = "retired"
}
swarm "old" {
  dry_run = true
  model = "m"
  worker "w" { initial_task = "noop" }
}
`
	sunsetRes, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action": "swarm",
		"eus":    sunsetSrc,
	}, false, nil, nil, false)
	if err != nil || sunsetRes == nil || sunsetRes.Success || !strings.Contains(sunsetRes.Error, "EUS1702") {
		t.Fatalf("expected EUS1702 rejection without allow_sunset, got res=%+v err=%v", sunsetRes, err)
	}

	allowedRes, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action":       "swarm",
		"eus":          sunsetSrc,
		"allow_sunset": true,
	}, false, nil, nil, false)
	if err != nil || allowedRes == nil || !allowedRes.Success {
		t.Fatalf("expected allow_sunset: true dry-run success, got res=%+v err=%v", allowedRes, err)
	}

	// Cell isolation + effort off compiles and passes runSwarm dry-run validation.
	cellRes, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action": "swarm",
		"eus": `
swarm "cell_dry" {
  model = "m"
  effort = "off"
  isolation = "cell"
  overlay = true
  dry_run = true
  worker "w1" {
    resources = ["pkg/a/x.go"]
    initial_task = "verify in cell"
  }
}
`,
	}, false, nil, nil, false)
	if err != nil || cellRes == nil || !cellRes.Success {
		t.Fatalf("expected cell isolation dry-run success, got res=%+v err=%v", cellRes, err)
	}
}
