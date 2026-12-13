package context

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoaderParsesStructuredSections(t *testing.T) {
	root := t.TempDir()
	agents := `## Project Summary
Buckley overview line.

## Development Rules
- Rule one
- Rule two

## Agent Guidelines
- Guideline alpha

## Sub-Agents
### Builder
- **Description:** Builds features
- **Model:** gpt-4
- **Tools:** [write_file, run_shell]
- **Max Cost:** $12.50
- **Instructions:** Keep tests green`

	path := filepath.Join(root, "AGENTS.md")
	if err := os.WriteFile(path, []byte(agents), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	loader := NewLoader(root)
	ctx, err := loader.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !ctx.Loaded {
		t.Fatalf("expected context to be marked as loaded")
	}
	if got := strings.TrimSpace(ctx.Summary); got != "Buckley overview line." {
		t.Fatalf("summary mismatch: %q", got)
	}
	if len(ctx.Rules) != 2 || ctx.Rules[0] != "Rule one" || ctx.Rules[1] != "Rule two" {
		t.Fatalf("rules not parsed correctly: %#v", ctx.Rules)
	}
	if len(ctx.Guidelines) != 1 || ctx.Guidelines[0] != "Guideline alpha" {
		t.Fatalf("guidelines not parsed correctly: %#v", ctx.Guidelines)
	}

	builder := ctx.SubAgents["Builder"]
	if builder == nil {
		t.Fatalf("expected Builder sub-agent")
	}
	if builder.Model != "gpt-4" {
		t.Fatalf("builder model mismatch: %q", builder.Model)
	}
	if builder.Description != "Builds features" {
		t.Fatalf("builder description mismatch: %q", builder.Description)
	}
	if builder.MaxCost != 12.50 {
		t.Fatalf("builder max cost mismatch: %v", builder.MaxCost)
	}
	if len(builder.Tools) != 2 || builder.Tools[0] != "write_file" || builder.Tools[1] != "run_shell" {
		t.Fatalf("builder tools mismatch: %#v", builder.Tools)
	}
	if builder.Instructions != "Keep tests green" {
		t.Fatalf("builder instructions mismatch: %q", builder.Instructions)
	}
}

func TestSummaryTrimsWhitespace(t *testing.T) {
	root := t.TempDir()
	agents := `
## Project Summary
 Buckley overview line.
 Second line.
`
	path := filepath.Join(root, "AGENTS.md")
	if err := os.WriteFile(path, []byte(agents), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	loader := NewLoader(root)
	ctx, err := loader.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := "Buckley overview line. Second line."
	if strings.TrimSpace(ctx.Summary) != want {
		t.Fatalf("unexpected summary: %q (want %q)", ctx.Summary, want)
	}
}

func TestLoaderRecordsCanonicalSourcePath(t *testing.T) {
	root := t.TempDir()
	agentsPath := filepath.Join(root, "AGENTS.md")
	raw := "Follow repository conventions."
	if err := os.WriteFile(agentsPath, []byte(raw), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	loader := NewLoader(root)
	ctx, err := loader.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	wantPath, err := filepath.EvalSymlinks(agentsPath)
	if err != nil {
		wantPath = filepath.Clean(agentsPath)
	}
	if ctx.SourcePath != filepath.Clean(wantPath) {
		t.Fatalf("SourcePath = %q, want %q", ctx.SourcePath, filepath.Clean(wantPath))
	}
}
