package tui

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
	"m31labs.dev/fluffyui/backend/sim"
)

type swarmStubTool struct {
	name       string
	lastParams map[string]any
	result     *builtin.Result
	err        error
	called     chan map[string]any
}

func (s *swarmStubTool) Name() string                  { return s.name }
func (s *swarmStubTool) Description() string           { return "swarm stub" }
func (s *swarmStubTool) Parameters() builtin.ParameterSchema { return builtin.ParameterSchema{} }
func (s *swarmStubTool) Execute(params map[string]any) (*builtin.Result, error) {
	cp := make(map[string]any, len(params))
	for k, v := range params {
		cp[k] = v
	}
	s.lastParams = cp
	if s.called != nil {
		select {
		case s.called <- cp:
		default:
		}
	}
	return s.result, s.err
}

func TestParseSwarmCommand(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantAction string
		wantParams map[string]any
		wantErr    bool
	}{
		{name: "empty defaults to help", wantAction: "help"},
		{name: "explicit help", args: []string{"help"}, wantAction: "help"},
		{
			name:       "plan with flags and goal",
			args:       []string{"plan", "--model", "openai/gpt-6-luna", "--isolation", "overlay", "--file-slices", "pkg/a", "pkg/b", "--", "fix", "races"},
			wantAction: "plan",
			wantParams: map[string]any{
				"action":      "plan",
				"model":       "openai/gpt-6-luna",
				"isolation":   "overlay",
				"file_slices": true,
				"targets":     []string{"pkg/a", "pkg/b"},
				"goal":        "fix races",
			},
		},
		{name: "plan missing separator", args: []string{"plan", "pkg/a"}, wantErr: true},
		{name: "plan invalid isolation", args: []string{"plan", "--isolation", "docker", "pkg/a", "--", "go"}, wantErr: true},
		{name: "check", args: []string{"check", "swarm.eus"}, wantAction: "check", wantParams: map[string]any{"action": "check", "path": "swarm.eus"}},
		{
			name:       "run with params",
			args:       []string{"run", "@recon", "--param", "scope=pkg/a", "--param", "limit=5"},
			wantAction: "run",
			wantParams: map[string]any{"action": "run", "path": "@recon", "params": map[string]any{"scope": "pkg/a", "limit": "5"}},
		},
		{name: "run bad param", args: []string{"run", "a.eus", "--param", "novalue"}, wantErr: true},
		{name: "status", args: []string{"status", "run-1"}, wantAction: "status", wantParams: map[string]any{"action": "status", "run_id": "run-1"}},
		{name: "runs filtered", args: []string{"runs", "running"}, wantAction: "runs", wantParams: map[string]any{"action": "runs", "status": "running"}},
		{name: "pause with reason", args: []string{"pause", "run-1", "checking"}, wantAction: "pause", wantParams: map[string]any{"action": "pause", "run_id": "run-1", "reason": "checking"}},
		{name: "pause multi-word reason", args: []string{"pause", "run-1", "waiting", "for", "review"}, wantAction: "pause", wantParams: map[string]any{"action": "pause", "run_id": "run-1", "reason": "waiting for review"}},
		{name: "resume", args: []string{"resume", "run-1"}, wantAction: "resume", wantParams: map[string]any{"action": "resume", "run_id": "run-1"}},
		{name: "stop", args: []string{"stop", "run-1"}, wantAction: "stop", wantParams: map[string]any{"action": "stop", "run_id": "run-1"}},
		{name: "profiles", args: []string{"profiles"}, wantAction: "profiles", wantParams: map[string]any{"action": "list_profiles"}},
		{name: "unknown", args: []string{"bogus"}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseSwarmCommand(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %v, got %+v", tc.args, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseSwarmCommand(%v): %v", tc.args, err)
			}
			if got.action != tc.wantAction {
				t.Fatalf("action = %q, want %q", got.action, tc.wantAction)
			}
			if tc.wantParams != nil && !reflect.DeepEqual(got.params, tc.wantParams) {
				t.Fatalf("params = %#v, want %#v", got.params, tc.wantParams)
			}
		})
	}
}

func newSwarmTestController(t *testing.T, reg *tool.Registry) *Controller {
	t.Helper()
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(100, 30)})
	if err != nil {
		t.Fatalf("NewWidgetApp: %v", err)
	}
	t.Cleanup(app.finalizeBackend)
	sess := &SessionState{
		ID:           "sess-swarm-test",
		Conversation: conversation.New("sess-swarm-test"),
		ToolRegistry: reg,
	}
	return &Controller{
		app:            app,
		sessions:       []*SessionState{sess},
		currentSession: 0,
		workDir:        t.TempDir(),
	}
}

func TestSwarmCommand_DispatchAndPlanFallback(t *testing.T) {
	reg := tool.NewEmptyRegistry()
	eusStub := &swarmStubTool{
		name:   "eusocia",
		result: &builtin.Result{Success: false, Error: "invalid action \"plan\""},
	}
	subStub := &swarmStubTool{
		name: "spawn_subagent",
		result: &builtin.Result{
			Success: true,
			Data:    map[string]any{"eus": "swarm \"p\" {}"},
		},
	}
	reg.Register(eusStub)
	reg.Register(subStub)

	ctrl := newSwarmTestController(t, reg)
	ctrl.handleSwarmCommand([]string{"plan", "pkg/a", "--", "audit"})
	if eusStub.lastParams["action"] != "plan" {
		t.Fatalf("expected eusocia plan call, got %#v", eusStub.lastParams)
	}
	if subStub.lastParams["action"] != "swarm_plan" {
		t.Fatalf("expected spawn_subagent swarm_plan fallback, got %#v", subStub.lastParams)
	}

	ctrl.handleSwarmCommand([]string{"profiles"})
	// Profiles falls back cleanly when stub returns empty/success without panic.
	if subStub.lastParams["action"] != "list_profiles" {
		t.Fatalf("expected list_profiles call, got %#v", subStub.lastParams)
	}
}

func TestSwarmCommand_AsyncRun(t *testing.T) {
	reg := tool.NewEmptyRegistry()
	called := make(chan map[string]any, 1)
	eusStub := &swarmStubTool{
		name:   "eusocia",
		called: called,
		result: &builtin.Result{
			Success: true,
			Data: map[string]any{
				"run_id":         "run-42",
				"status":         "ok",
				"total_cost_usd": 0.0123,
			},
		},
	}
	reg.Register(eusStub)
	ctrl := newSwarmTestController(t, reg)
	ctrl.handleSwarmCommand([]string{"run", "wave.eus", "--param", "k=v"})

	select {
	case params := <-called:
		if params["action"] != "run" || params["path"] != "wave.eus" {
			t.Fatalf("unexpected run params: %#v", params)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async /swarm run")
	}

	formatted := formatSwarmResult("run", eusStub.result)
	if !strings.Contains(formatted, "run-42") || !strings.Contains(formatted, "0.0123") {
		t.Fatalf("unexpected formatted run output: %q", formatted)
	}
}
