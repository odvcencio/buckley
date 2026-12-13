package headless

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/ipc/command"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

// mockEmitter captures events for testing.
type mockEmitter struct {
	events []RunnerEvent
}

func (m *mockEmitter) Emit(event RunnerEvent) {
	m.events = append(m.events, event)
}

type fakeEchoTool struct{}

func (fakeEchoTool) Name() string { return "echo_tool" }

func (fakeEchoTool) Description() string { return "returns the provided text" }

func (fakeEchoTool) Parameters() builtin.ParameterSchema {
	return builtin.ParameterSchema{
		Type: "object",
		Properties: map[string]builtin.PropertySchema{
			"text": {Type: "string", Description: "text to echo"},
		},
		Required: []string{"text"},
	}
}

func (fakeEchoTool) Execute(params map[string]any) (*builtin.Result, error) {
	text, _ := params["text"].(string)
	return &builtin.Result{
		Success: true,
		Data:    map[string]any{"text": text},
		DisplayData: map[string]any{
			"message": text,
		},
	}, nil
}

func TestRunnerStateTransitions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		action   func(r *Runner) error
		expected RunnerState
	}{
		{
			name:     "initial state is idle",
			action:   func(r *Runner) error { return nil },
			expected: StateIdle,
		},
		{
			name: "pause transitions to paused",
			action: func(r *Runner) error {
				return r.pause()
			},
			expected: StatePaused,
		},
		{
			name: "resume from paused transitions to idle",
			action: func(r *Runner) error {
				_ = r.pause()
				return r.resumeForCommand("")
			},
			expected: StateIdle,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			emitter := &mockEmitter{}
			runner := &Runner{
				sessionID:    "test-session",
				session:      &storage.Session{ID: "test-session"},
				state:        StateIdle,
				lastActive:   time.Now(),
				idleTimeout:  30 * time.Minute,
				emitter:      emitter,
				approvalChan: make(chan ApprovalResponse, 1),
			}

			if err := tc.action(runner); err != nil {
				t.Fatalf("action failed: %v", err)
			}

			if got := runner.State(); got != tc.expected {
				t.Errorf("expected state %v, got %v", tc.expected, got)
			}
		})
	}
}

func TestRunnerCommandLifecycle(t *testing.T) {
	t.Parallel()
	emitter := &mockEmitter{}
	runner := &Runner{
		sessionID:           "test-session",
		state:               StateIdle,
		emitter:             emitter,
		interruptedCommands: make(map[string]struct{}),
	}
	cmd := command.SessionCommand{ID: "cmd-1", SessionID: "test-session", Type: "pause"}
	if err := runner.runSessionCommand(cmd); err != nil {
		t.Fatalf("runSessionCommand: %v", err)
	}
	if len(emitter.events) < 2 {
		t.Fatalf("events=%d want at least 2", len(emitter.events))
	}
	if emitter.events[0].Type != EventCommandStarted {
		t.Fatalf("first event=%q want %q", emitter.events[0].Type, EventCommandStarted)
	}
	last := emitter.events[len(emitter.events)-1]
	if last.Type != EventCommandCompleted {
		t.Fatalf("last event=%q want %q", last.Type, EventCommandCompleted)
	}
	if last.Data["commandId"] != "cmd-1" {
		t.Fatalf("commandId=%v want cmd-1", last.Data["commandId"])
	}
}

func TestRunnerSteerCancelsAndQueues(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	emitter := &mockEmitter{}
	runner := &Runner{
		sessionID:           "test-session",
		state:               StateProcessing,
		emitter:             emitter,
		cancelFunc:          cancel,
		activeCommandID:     "active-command",
		interruptedCommands: make(map[string]struct{}),
		commandQueue:        make(chan command.SessionCommand, 1),
	}

	if err := runner.HandleSessionCommand(command.SessionCommand{ID: "steer-command", Type: "steer", Content: "change course"}); err != nil {
		t.Fatalf("HandleSessionCommand: %v", err)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("steer did not cancel the active command")
	}
	queued := <-runner.commandQueue
	if queued.Type != "steer" || queued.ID != "steer-command" {
		t.Fatalf("queued=%+v want steer with stable ID", queued)
	}
	if _, ok := runner.interruptedCommands["active-command"]; !ok {
		t.Fatal("active command was not marked interrupted")
	}
}

func TestRunnerQueueDoesNotCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner := &Runner{
		sessionID:           "test-session",
		state:               StateProcessing,
		cancelFunc:          cancel,
		activeCommandID:     "active-command",
		interruptedCommands: make(map[string]struct{}),
		commandQueue:        make(chan command.SessionCommand, 1),
	}

	if err := runner.HandleSessionCommand(command.SessionCommand{ID: "queued-command", Type: "queue", Content: "after this"}); err != nil {
		t.Fatalf("HandleSessionCommand: %v", err)
	}
	select {
	case <-ctx.Done():
		t.Fatal("queue cancelled the active command")
	default:
	}
	queued := <-runner.commandQueue
	if queued.Type != "queue" || queued.ID != "queued-command" {
		t.Fatalf("queued=%+v want queue with stable ID", queued)
	}
}

func TestRunnerIdleDetection(t *testing.T) {
	t.Parallel()
	runner := &Runner{
		sessionID:    "test-session",
		session:      &storage.Session{ID: "test-session"},
		state:        StateIdle,
		lastActive:   time.Now().Add(-1 * time.Hour),
		idleTimeout:  30 * time.Minute,
		approvalChan: make(chan ApprovalResponse, 1),
	}

	if !runner.IsIdle() {
		t.Error("expected runner to be idle after timeout")
	}
	runner.state = StateProcessing
	if runner.IsIdle() {
		t.Error("processing runner must never be idle-eligible")
	}
	runner.state = StatePaused
	if runner.IsIdle() {
		t.Error("paused runner must not be idle-eligible")
	}
	runner.state = StateIdle

	// Update last active to now
	runner.lastActive = time.Now()
	if runner.IsIdle() {
		t.Error("expected runner to not be idle after activity")
	}
}

func TestRunnerConfig(t *testing.T) {
	t.Parallel()
	t.Run("requires session", func(t *testing.T) {
		_, err := NewRunner(RunnerConfig{})
		if err == nil {
			t.Error("expected error for missing session")
		}
	})

	t.Run("requires model manager", func(t *testing.T) {
		_, err := NewRunner(RunnerConfig{
			Session: &storage.Session{ID: "test"},
		})
		if err == nil {
			t.Error("expected error for missing model manager")
		}
	})
}

func TestInertRunnerRejectsCommandsAndDisposesSilently(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	emitter := &mockEmitter{}
	runner, err := newInertRunner(RunnerConfig{
		Session:      &storage.Session{ID: "inert-session", CreatedAt: time.Now(), LastActive: time.Now()},
		ModelManager: newTestModelManager(t),
		Store:        store,
		Emitter:      emitter,
	})
	if err != nil {
		t.Fatalf("newInertRunner: %v", err)
	}
	if err := runner.HandleSessionCommand(command.SessionCommand{Type: "input", Content: "must not queue"}); err == nil || !strings.Contains(err.Error(), "not active") {
		t.Fatalf("inert HandleSessionCommand error = %v", err)
	}
	if len(emitter.events) != 0 {
		t.Fatalf("inert runner emitted before disposal: %+v", emitter.events)
	}

	runner.disposeBeforeStart()
	select {
	case <-runner.commandStopped:
	default:
		t.Fatal("silent inert disposal did not close lifecycle channel")
	}
	if len(emitter.events) != 0 {
		t.Fatalf("inert disposal emitted state: %+v", emitter.events)
	}
	if err := runner.activate(); err == nil || !strings.Contains(err.Error(), "stopped before activation") {
		t.Fatalf("activation after disposal error = %v", err)
	}
}

func TestInertRunnerActivationIsIdempotent(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	emitter := &mockEmitter{}
	runner, err := newInertRunner(RunnerConfig{
		Session:      &storage.Session{ID: "activate-once", CreatedAt: time.Now(), LastActive: time.Now()},
		ModelManager: newTestModelManager(t),
		Store:        store,
		Emitter:      emitter,
	})
	if err != nil {
		t.Fatalf("newInertRunner: %v", err)
	}
	if err := runner.activate(); err != nil {
		t.Fatalf("activate(first): %v", err)
	}
	if err := runner.activate(); err != nil {
		t.Fatalf("activate(second): %v", err)
	}
	runner.Stop()
	select {
	case <-runner.commandStopped:
	case <-time.After(time.Second):
		t.Fatal("activated command loop did not stop")
	}
	if len(emitter.events) != 1 || emitter.events[0].Type != EventStateChanged {
		t.Fatalf("idempotent activation/stop events = %+v", emitter.events)
	}
}

func TestNewRunnerActivatesForDirectCallers(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	runner, err := NewRunner(RunnerConfig{
		Session:      &storage.Session{ID: "direct-runner", CreatedAt: time.Now(), LastActive: time.Now()},
		ModelManager: newTestModelManager(t),
		Store:        store,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if !runner.activated {
		t.Fatal("NewRunner returned an inert runner")
	}
	runner.Stop()
	select {
	case <-runner.commandStopped:
	case <-time.After(time.Second):
		t.Fatal("direct runner command loop did not stop")
	}
}

func TestPendingApproval(t *testing.T) {
	t.Parallel()
	emitter := &mockEmitter{}
	runner := &Runner{
		sessionID:    "test-session",
		session:      &storage.Session{ID: "test-session"},
		state:        StateIdle,
		lastActive:   time.Now(),
		idleTimeout:  30 * time.Minute,
		emitter:      emitter,
		approvalChan: make(chan ApprovalResponse, 1),
	}

	// Initially no pending approval
	if runner.GetPendingApproval() != nil {
		t.Error("expected no pending approval initially")
	}

	// Set a pending approval
	runner.pendingApproval = &PendingApproval{
		ID:        "test-approval",
		ToolName:  "write_file",
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(5 * time.Minute),
	}

	if runner.GetPendingApproval() == nil {
		t.Error("expected pending approval after setting")
	}
}

func TestToolApprovalRequired(t *testing.T) {
	t.Parallel()
	runner := &Runner{}

	dangerousTools := []string{"write_file", "apply_patch", "run_shell", "search_replace"}
	safeTools := []string{"read_file", "list_directory", "git_status"}

	for _, tool := range dangerousTools {
		if !runner.requiresApproval(tool, nil) {
			t.Errorf("expected %s to require approval", tool)
		}
	}

	for _, tool := range safeTools {
		if runner.requiresApproval(tool, nil) {
			t.Errorf("expected %s to not require approval", tool)
		}
	}
}

func TestToolApprovalRequiredRespectsToolPolicyList(t *testing.T) {
	t.Parallel()
	runner := &Runner{
		requiredApprovalTools: map[string]struct{}{
			"read_file": {},
		},
	}

	if !runner.requiresApproval("read_file", nil) {
		t.Fatalf("expected read_file to require approval")
	}
}

func TestBuildHeadlessSystemPromptIncludesAgentProfile(t *testing.T) {
	t.Parallel()
	prompt := buildHeadlessSystemPrompt("", "Agent: browser\nAgent Instructions:\nUse approval gates.", nil, &storage.Session{ProjectPath: "/tmp/project"}, nil, "")
	for _, want := range []string{
		"Agent Profile:\nAgent: browser",
		"Agent Instructions:\nUse approval gates.",
		"Working Directory: /tmp/project",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestClampToolTimeoutArgs(t *testing.T) {
	t.Parallel()
	runner := &Runner{maxToolExecTime: 11 * time.Second}
	args := map[string]any{}
	runner.clampToolTimeoutArgs("run_shell", args)
	if got, ok := args["timeout_seconds"].(int); !ok || got != 11 {
		t.Fatalf("timeout_seconds=%v want 11", args["timeout_seconds"])
	}

	args = map[string]any{"timeout_seconds": float64(50)}
	runner.clampToolTimeoutArgs("run_tests", args)
	if got, ok := args["timeout_seconds"].(int); !ok || got != 11 {
		t.Fatalf("timeout_seconds=%v want 11", args["timeout_seconds"])
	}
}

func TestMaxRuntimeTimerStopsRunner(t *testing.T) {
	t.Parallel()
	runner := &Runner{
		sessionID:    "test-session",
		session:      &storage.Session{ID: "test-session"},
		state:        StateIdle,
		lastActive:   time.Now(),
		idleTimeout:  30 * time.Minute,
		approvalChan: make(chan ApprovalResponse, 1),
		commandStop:  make(chan struct{}),
	}

	runner.startMaxRuntimeTimer(25 * time.Millisecond)

	deadline := time.After(250 * time.Millisecond)
	for {
		if runner.State() == StateStopped {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("runner did not stop before deadline (state=%s)", runner.State())
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestUpdateApprovalStatusDoesNotOverrideDecidedApproval(t *testing.T) {
	t.Parallel()
	store, err := storage.New(t.TempDir() + "/buckley.db")
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	defer store.Close()

	if err := store.CreateSession(&storage.Session{
		ID:         "s1",
		CreatedAt:  time.Now(),
		LastActive: time.Now(),
		Status:     storage.SessionStatusActive,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	approval := &storage.PendingApproval{
		ID:        "approval-1",
		SessionID: "s1",
		ToolName:  "run_shell",
		ToolInput: "{}",
		Status:    "pending",
		ExpiresAt: time.Now().Add(1 * time.Hour),
		CreatedAt: time.Now(),
	}
	if err := store.CreatePendingApproval(approval); err != nil {
		t.Fatalf("CreatePendingApproval: %v", err)
	}
	approval.Status = "approved"
	approval.DecidedBy = "alice"
	approval.DecidedAt = time.Now().UTC().Add(-1 * time.Minute)
	if err := store.UpdatePendingApproval(approval); err != nil {
		t.Fatalf("UpdatePendingApproval: %v", err)
	}

	runner := &Runner{store: store}
	runner.updateApprovalStatus("approval-1", "expired", "", "")

	updated, err := store.GetPendingApproval("approval-1")
	if err != nil {
		t.Fatalf("GetPendingApproval: %v", err)
	}
	if updated == nil {
		t.Fatalf("expected approval record to exist")
	}
	if updated.Status != "approved" {
		t.Fatalf("status=%q want approved", updated.Status)
	}
	if updated.DecidedBy != "alice" {
		t.Fatalf("decidedBy=%q want alice", updated.DecidedBy)
	}
}

func TestUpdateApprovalStatusPersistsDecisionReason(t *testing.T) {
	t.Parallel()
	store, err := storage.New(t.TempDir() + "/buckley.db")
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	defer store.Close()

	if err := store.CreateSession(&storage.Session{
		ID:         "s1",
		CreatedAt:  time.Now(),
		LastActive: time.Now(),
		Status:     storage.SessionStatusActive,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if err := store.CreatePendingApproval(&storage.PendingApproval{
		ID:        "approval-1",
		SessionID: "s1",
		ToolName:  "run_shell",
		ToolInput: "{}",
		Status:    "pending",
		ExpiresAt: time.Now().Add(1 * time.Hour),
		CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("CreatePendingApproval: %v", err)
	}

	runner := &Runner{store: store}
	runner.updateApprovalStatus("approval-1", "rejected", "alice", "nope")

	updated, err := store.GetPendingApproval("approval-1")
	if err != nil {
		t.Fatalf("GetPendingApproval: %v", err)
	}
	if updated == nil {
		t.Fatalf("expected approval record to exist")
	}
	if updated.Status != "rejected" {
		t.Fatalf("status=%q want rejected", updated.Status)
	}
	if updated.DecidedBy != "alice" {
		t.Fatalf("decidedBy=%q want alice", updated.DecidedBy)
	}
	if updated.DecisionReason != "nope" {
		t.Fatalf("decisionReason=%q want nope", updated.DecisionReason)
	}
	if updated.DecidedAt.IsZero() {
		t.Fatalf("expected DecidedAt to be set")
	}
}

func TestDispatchToolCallsLogsAuditDecisionMetadata(t *testing.T) {
	t.Parallel()
	store, err := storage.New(t.TempDir() + "/buckley.db")
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	defer store.Close()

	now := time.Now()
	if err := store.CreateSession(&storage.Session{
		ID:         "s1",
		CreatedAt:  now,
		LastActive: now,
		Status:     storage.SessionStatusActive,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := store.CreatePendingApproval(&storage.PendingApproval{
		ID:          "tc1",
		SessionID:   "s1",
		ToolName:    "write_file",
		ToolInput:   "{}",
		RiskScore:   42,
		RiskReasons: []string{"test"},
		Status:      "pending",
		ExpiresAt:   now.Add(5 * time.Minute),
		CreatedAt:   now,
	}); err != nil {
		t.Fatalf("CreatePendingApproval: %v", err)
	}

	runner := &Runner{
		sessionID:             "s1",
		session:               &storage.Session{ID: "s1"},
		conv:                  conversation.New("s1"),
		store:                 store,
		approvalChan:          make(chan ApprovalResponse, 1),
		requiredApprovalTools: map[string]struct{}{"write_file": {}},
	}

	errCh := make(chan error, 1)
	go func() {
		_, err := runner.dispatchToolCalls(context.Background(), []model.ToolCall{
			{
				ID:   "tc1",
				Type: "function",
				Function: model.FunctionCall{
					Name:      "write_file",
					Arguments: "{}",
				},
			},
		})
		errCh <- err
	}()

	approval, err := store.GetPendingApproval("tc1")
	if err != nil {
		t.Fatalf("GetPendingApproval: %v", err)
	}
	approval.Status = "rejected"
	approval.DecidedBy = "alice"
	approval.DecidedAt = time.Now()
	if err := store.UpdatePendingApproval(approval); err != nil {
		t.Fatalf("UpdatePendingApproval: %v", err)
	}

	runner.approvalChan <- ApprovalResponse{
		ID:       "tc1",
		Approved: false,
		Reason:   "nope",
	}

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("dispatchToolCalls: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("dispatchToolCalls timed out")
	}

	entries, err := store.GetAuditLog("s1", 10)
	if err != nil {
		t.Fatalf("GetAuditLog: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 audit entry, got %d", len(entries))
	}
	entry := entries[0]
	if entry.Decision != "rejected" {
		t.Fatalf("decision=%q want rejected", entry.Decision)
	}
	if entry.DecidedBy != "alice" {
		t.Fatalf("decidedBy=%q want alice", entry.DecidedBy)
	}
	if entry.RiskScore != 42 {
		t.Fatalf("riskScore=%d want 42", entry.RiskScore)
	}
}

func TestRunner_ToolTurnsPersistModelVisibleToolTurns(t *testing.T) {
	t.Parallel()
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		w.Header().Set("Content-Type", "application/json")
		if len(bodies) == 1 {
			_, _ = io.WriteString(w, `{
				"id":"chatcmpl-1","model":"gpt-4o",
				"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"tc1","type":"function","function":{"name":"echo_tool","arguments":"{\"text\":\"hello from tool\"}"}}]},"finish_reason":"tool_calls"}],
				"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
			}`)
			return
		}
		_, _ = io.WriteString(w, `{
			"id":"chatcmpl-2","model":"gpt-4o",
			"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
		}`)
	}))
	defer server.Close()

	cfg := config.DefaultConfig()
	cfg.Providers.OpenAI.Enabled = true
	cfg.Providers.OpenAI.APIKey = "test-key"
	cfg.Providers.OpenAI.BaseURL = server.URL
	cfg.Models.DefaultProvider = "openai"
	mgr, err := model.NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	store, err := storage.New(t.TempDir() + "/buckley.db")
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	defer store.Close()

	now := time.Now()
	if err := store.CreateSession(&storage.Session{
		ID:         "s1",
		CreatedAt:  now,
		LastActive: now,
		Status:     storage.SessionStatusActive,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	registry := tool.NewEmptyRegistry()
	registry.Register(fakeEchoTool{})
	runner := &Runner{
		sessionID:     "s1",
		session:       &storage.Session{ID: "s1"},
		conv:          conversation.New("s1"),
		store:         store,
		config:        cfg,
		modelManager:  mgr,
		tools:         registry,
		modelOverride: "gpt-4o",
		approvalChan:  make(chan ApprovalResponse, 1),
	}

	if err := runner.processUserInput("please echo hello from tool"); err != nil {
		t.Fatalf("processUserInput: %v", err)
	}

	loaded := conversation.New("s1")
	if err := loaded.LoadFromStorage(store); err != nil {
		t.Fatalf("LoadFromStorage: %v", err)
	}
	if len(loaded.Messages) != 4 {
		t.Fatalf("expected user, assistant tool call, tool response and final assistant, got %d messages: %+v", len(loaded.Messages), loaded.Messages)
	}
	if loaded.Messages[1].Role != "assistant" || len(loaded.Messages[1].ToolCalls) != 1 {
		t.Fatalf("expected persisted assistant tool-call message, got %+v", loaded.Messages[1])
	}
	if loaded.Messages[2].Role != "tool" || loaded.Messages[2].ToolCallID != "tc1" || loaded.Messages[2].Name != "echo_tool" {
		t.Fatalf("expected persisted tool response metadata, got %+v", loaded.Messages[2])
	}

	modelMsgs := loaded.ToModelMessages()
	if len(modelMsgs) != 4 {
		t.Fatalf("expected 4 model messages, got %d", len(modelMsgs))
	}
	if len(modelMsgs[1].ToolCalls) != 1 || modelMsgs[1].ToolCalls[0].ID != "tc1" {
		t.Fatalf("assistant tool call missing after reload: %+v", modelMsgs[1])
	}
	if modelMsgs[2].ToolCallID != "tc1" || modelMsgs[2].Name != "echo_tool" {
		t.Fatalf("tool response missing correlation metadata after reload: %+v", modelMsgs[2])
	}
}

func TestEventEmission(t *testing.T) {
	t.Parallel()
	emitter := &mockEmitter{}
	runner := &Runner{
		sessionID:    "test-session",
		session:      &storage.Session{ID: "test-session"},
		state:        StateIdle,
		lastActive:   time.Now(),
		idleTimeout:  30 * time.Minute,
		emitter:      emitter,
		approvalChan: make(chan ApprovalResponse, 1),
	}

	// Pause should emit state change event
	_ = runner.pause()

	if len(emitter.events) == 0 {
		t.Error("expected at least one event to be emitted")
	}

	foundStateChange := false
	for _, event := range emitter.events {
		if event.Type == EventStateChanged {
			foundStateChange = true
			if event.SessionID != "test-session" {
				t.Error("event has wrong session ID")
			}
			break
		}
	}

	if !foundStateChange {
		t.Error("expected state change event")
	}
}

func TestDefaultIdleTimeout(t *testing.T) {
	t.Parallel()
	cfg := RunnerConfig{
		Session:      &storage.Session{ID: "test"},
		ModelManager: nil, // Will fail validation, but tests default
		Store:        nil,
	}

	// Check that zero timeout gets default
	if cfg.IdleTimeout != 0 {
		t.Error("expected zero idle timeout in config")
	}
}

func TestConfigValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		cfg       RunnerConfig
		expectErr bool
	}{
		{
			name:      "empty config",
			cfg:       RunnerConfig{},
			expectErr: true,
		},
		{
			name: "missing model manager",
			cfg: RunnerConfig{
				Session: &storage.Session{ID: "test"},
				Store:   nil,
			},
			expectErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewRunner(tc.cfg)
			if tc.expectErr && err == nil {
				t.Error("expected error")
			}
			if !tc.expectErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}
