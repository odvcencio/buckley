package builtin

import (
	"context"
	"strings"
	"testing"
)

func TestSubagentSwarmEusSourceExpansion(t *testing.T) {
	tool := &SubagentTool{workDir: t.TempDir()}

	// Dry-run swarm using inline Eusocia source + explicit caller override.
	res, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action": "swarm",
		"model":  "override-model",
		"source": map[string]any{
			"format": "eus",
			"text": `
swarm "inline" {
  model = "default-model"
  dry_run = true

  worker "a" {
    resources = ["pkg/a/x.go"]
    initial_task = "first"
  }
  worker "b" {
    after a
    resources = ["pkg/a/x.go"]
    initial_task = "second"
  }
}
`,
		},
	}, false, nil, nil, false)
	if err != nil {
		t.Fatalf("runSwarm returned err: %v", err)
	}
	if res == nil || !res.Success {
		t.Fatalf("expected dry-run swarm success, got res=%+v", res)
	}

	// Claim overlap must be rejected cleanly via tool error result.
	overlapRes, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action": "swarm",
		"source": map[string]any{
			"format": "eus",
			"text": `
swarm "bad" {
  worker "a" { resources = ["pkg/a/x.go"] initial_task = "one" }
  worker "b" { resources = ["pkg/a/x.go"] initial_task = "two" }
}
`,
		},
	}, false, nil, nil, false)
	if err != nil {
		t.Fatalf("unexpected go error: %v", err)
	}
	if overlapRes == nil || overlapRes.Success || !strings.Contains(overlapRes.Error, "BUC1101") {
		t.Fatalf("expected BUC1101 tool error, got %+v", overlapRes)
	}

	// Sunset check rejects unless source.allow_sunset is true.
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
		"source": map[string]any{
			"format": "eus",
			"text":   sunsetSrc,
		},
	}, false, nil, nil, false)
	if err != nil || sunsetRes == nil || sunsetRes.Success || !strings.Contains(sunsetRes.Error, "EUS1702") {
		t.Fatalf("expected EUS1702 rejection without allow_sunset, got res=%+v err=%v", sunsetRes, err)
	}

	allowedRes, err := tool.runSwarm(context.Background(), nil, map[string]any{
		"action": "swarm",
		"source": map[string]any{
			"format":       "eus",
			"text":         sunsetSrc,
			"allow_sunset": true,
		},
	}, false, nil, nil, false)
	if err != nil || allowedRes == nil || !allowedRes.Success {
		t.Fatalf("expected allow_sunset: true dry-run success, got res=%+v err=%v", allowedRes, err)
	}
}
