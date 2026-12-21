package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/fluffyui/terminal"
)

func TestParseSwarmCommand_ListAndInspect(t *testing.T) {
	listCmd, err := parseSwarmCommand([]string{"list"})
	if err != nil || listCmd.action != "list" {
		t.Fatalf("parse list = %+v, err=%v", listCmd, err)
	}
	inspCmd, err := parseSwarmCommand([]string{"inspect", "sw_123"})
	if err != nil || inspCmd.action != "inspect" || inspCmd.params["run_id"] != "sw_123" {
		t.Fatalf("parse inspect = %+v, err=%v", inspCmd, err)
	}
	if _, err := parseSwarmCommand([]string{"inspect"}); err == nil {
		t.Fatal("expected error for inspect without swarm id")
	}
}

func TestFormatArbiterSummaryAndEval(t *testing.T) {
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	t.Setenv("BUCKLEY_ARBITER_AUDIT_LOG", auditPath)
	if err := os.WriteFile(auditPath, []byte(`{"timestamp":"2026-12-21T18:00:00Z","domain":"approval","rule":"ask_high","action":"ask","duration_us":14}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	eng, err := rules.NewEngine()
	if err != nil {
		t.Fatal(err)
	}
	summary := formatArbiterSummary(eng, "")
	if !strings.Contains(summary, "approval") || !strings.Contains(summary, "ask_high") {
		t.Fatalf("unexpected arbiter summary:\n%s", summary)
	}
	evalOut := formatArbiterEval(eng, "unknown_domain", map[string]any{})
	if !strings.Contains(evalOut, "Unknown Arbiter domain") {
		t.Fatalf("unexpected unknown domain output: %q", evalOut)
	}
	_ = time.Second
}

func TestWidgetApp_CtrlNSubmitsNew(t *testing.T) {
	var submitted []string
	app, err := NewWidgetApp(WidgetAppConfig{
		ModelName: "test",
		OnSubmit: func(text string) {
			submitted = append(submitted, text)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	handled := app.handleControlShortcut(KeyMsg{Key: int(terminal.KeyCtrlN), Ctrl: true, Rune: 'n'}, terminal.KeyCtrlN)
	if !handled {
		t.Fatal("Ctrl+N was not handled")
	}
	if len(submitted) != 1 || submitted[0] != "/new" {
		t.Fatalf("submitted = %v, want [/new]", submitted)
	}
}
