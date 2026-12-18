package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/fluffyui/backend/sim"
)

func TestAgentInspector_RenderLivePage(t *testing.T) {
	be := sim.New(154, 35)
	app, err := NewWidgetApp(WidgetAppConfig{Backend: be, ModelName: "openai/gpt-6-luna"})
	if err != nil {
		t.Fatal(err)
	}
	app.bindPresentationSession("s")
	records, live := inspectAgentRuns([]agentcoord.Run{
		{ID: "run_1", State: agentcoord.RunRunning, Task: agentcoord.TaskSpec{Agent: "cedar", Model: "openai/gpt-6-luna", Task: "Inspect changes to the Go language client"}, Claims: []string{"pkg/language/client.go"}, Result: agentcoord.Result{Usage: &agentcoord.WorkerUsage{InputTokens: 250, OutputTokens: 45, ToolCalls: 3}}},
		{ID: "run_2", State: agentcoord.RunCompleted, Task: agentcoord.TaskSpec{Agent: "maple", Task: "Check staged paths"}},
	})
	if !live || len(records) != 2 || !strings.Contains(records[0].Detail, "3 tools") {
		t.Fatal(records)
	}
	app.addMessageImmediately("Inspect the agents working on this change.", "user")
	app.addMessageImmediately("Subagents (2)\n- run_1 [running] cedar\n- run_2 [completed] maple", "system")
	if app.update(SetActivitiesMsg{Records: records, SessionID: "other", Reveal: true}) {
		t.Fatal("cross-session update")
	}
	app.update(SetActivitiesMsg{Records: records, SessionID: "s", Epoch: app.presentationEpoch.Load(), Reveal: true})
	app.render()
	screen := be.Capture()
	for _, want := range []string{"Activity", "cedar", "295 tok", "maple"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("missing %q:\n%s", want, screen)
		}
	}
	if dir := os.Getenv("BUCKLEY_TUI_PROOF_DIR"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "inspector.txt"), []byte(screen), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAsideRequest_NoToolsOrPrivateMessages(t *testing.T) {
	history := []conversation.Message{{Role: "system", Content: "system secret"}, {Role: "user", Content: "question"}, {Role: "tool", Content: "tool secret"}, {Role: "assistant", Content: "reply", Reasoning: "private"}}
	req := asideRequest("model", "side", history)
	if len(req.Tools) > 0 || req.SessionID != "" || len(req.Messages) != 4 || req.Messages[1].Content != "question" || req.Messages[2].Content != "reply" || req.Messages[2].Reasoning != "" || req.Messages[3].Content != "side" {
		t.Fatalf("bad aside request: %+v", req)
	}
}
