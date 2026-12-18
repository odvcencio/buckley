package headless

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

type auditFailureTool struct{}

func (auditFailureTool) Name() string { return "audit_failure_tool" }

func (auditFailureTool) Description() string { return "returns an execution error" }

func (auditFailureTool) Parameters() builtin.ParameterSchema {
	return builtin.ParameterSchema{Type: "object"}
}

func (auditFailureTool) Execute(map[string]any) (*builtin.Result, error) {
	return nil, errors.New("synthetic tool failure")
}

func TestRunner_AutoToolAuditPersistsWithoutApprovalForeignKey(t *testing.T) {
	store, err := storage.New(t.TempDir() + "/buckley.db")
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	defer store.Close()

	now := time.Now()
	if err := store.CreateSession(&storage.Session{
		ID:         "audit-session",
		CreatedAt:  now,
		LastActive: now,
		Status:     storage.SessionStatusActive,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	registry := tool.NewEmptyRegistry()
	registry.Register(fakeEchoTool{})
	registry.Register(auditFailureTool{})
	emitter := &mockEmitter{}
	runner := &Runner{
		sessionID: "audit-session",
		session:   &storage.Session{ID: "audit-session"},
		store:     store,
		tools:     registry,
		emitter:   emitter,
	}

	outcomes, err := runner.dispatchToolCalls(context.Background(), []model.ToolCall{
		{
			ID:   "auto-success-call",
			Type: "function",
			Function: model.FunctionCall{
				Name:      "echo_tool",
				Arguments: `{"text":"hello"}`,
			},
		},
		{
			ID:   "auto-failure-call",
			Type: "function",
			Function: model.FunctionCall{
				Name:      "audit_failure_tool",
				Arguments: `{}`,
			},
		},
	})
	if err != nil {
		t.Fatalf("dispatchToolCalls: %v", err)
	}
	if len(outcomes) != 2 || !outcomes[0].Success || outcomes[1].Success {
		t.Fatalf("outcomes=%+v want one successful and one failed outcome", outcomes)
	}

	entries, err := store.GetAuditLog("audit-session", 10)
	if err != nil {
		t.Fatalf("GetAuditLog: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("audit entries=%d want 2", len(entries))
	}
	for _, entry := range entries {
		if entry.ApprovalID != "" {
			t.Errorf("tool=%q approvalID=%q want empty for automatic execution", entry.ToolName, entry.ApprovalID)
		}
		if entry.Decision != "auto" {
			t.Errorf("tool=%q decision=%q want auto", entry.ToolName, entry.Decision)
		}
		if entry.DecidedBy != "" || entry.RiskScore != 0 {
			t.Errorf("tool=%q metadata=(decidedBy=%q riskScore=%d) want zero automatic metadata", entry.ToolName, entry.DecidedBy, entry.RiskScore)
		}
	}
	for _, event := range emitter.events {
		if event.Type == EventError {
			t.Fatalf("unexpected runner error event: %+v", event)
		}
	}
}

func TestDispatchToolCalls_RejectionOutcomesAndAudit(t *testing.T) {
	store, err := storage.New(t.TempDir() + "/buckley.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.EnsureSession("rejected"); err != nil {
		t.Fatal(err)
	}
	emitter := &mockEmitter{}
	runner := &Runner{sessionID: "rejected", store: store, emitter: emitter}
	calls := []agentloop.ToolDispatchCall{
		{Call: model.ToolCall{ID: "one", Function: model.FunctionCall{Name: "echo_tool", Arguments: "{"}}, ProviderToolCallID: "provider-1", ApprovalID: "approval-1"},
		{Call: model.ToolCall{ID: "two", Function: model.FunctionCall{Name: "run_shell", Arguments: "{\"interactive\":true}"}}, ProviderToolCallID: "provider-2", ApprovalID: "approval-2"},
	}
	out, err := runner.dispatchToolCallsWithContext(t.Context(), calls)
	if err != nil || len(out) != 2 || len(emitter.events) != 4 {
		t.Fatalf("outcomes %+v, events %+v, error %v", out, emitter.events, err)
	}
	if out[0].EffectClass != "control" || out[0].Error != "" || !strings.Contains(out[0].Content, "invalid JSON arguments") ||
		out[1].EffectClass != "" || out[1].Error != out[1].Content || !strings.Contains(out[1].Content, "interactive shell sessions") {
		t.Fatalf("unexpected failure details %+v", out)
	}
	for i, call := range calls {
		start, end := emitter.events[i*2], emitter.events[i*2+1]
		if start.Type != EventToolCallStarted || end.Type != EventToolCallComplete || end.Data["error"] != out[i].Content || end.Data["success"] != false ||
			end.Data["toolCallId"] != call.ProviderToolCallID || end.Data["approvalId"] != call.ApprovalID {
			t.Fatalf("unexpected events %+v then %+v", start, end)
		}
	}
	entries, err := store.GetAuditLog("rejected", 10)
	if err != nil || len(entries) != 2 {
		t.Fatalf("audit entries %+v, %v", entries, err)
	}
	for _, entry := range entries {
		if entry.Decision != "rejected" || entry.DecidedBy != "system" || (entry.ToolOutput != out[0].Content && entry.ToolOutput != out[1].Content) {
			t.Fatalf("unexpected audit entry %+v", entry)
		}
	}
}
