package tui

import (
	"context"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
	"m31labs.dev/fluffyui/backend/sim"
)

type subagentCommandProbeTool struct {
	called bool
}

func (t *subagentCommandProbeTool) Name() string        { return "spawn_subagent" }
func (t *subagentCommandProbeTool) Description() string { return "test probe" }
func (t *subagentCommandProbeTool) Parameters() builtin.ParameterSchema {
	return builtin.ParameterSchema{}
}
func (t *subagentCommandProbeTool) Execute(map[string]any) (*builtin.Result, error) {
	t.called = true
	return &builtin.Result{Success: true}, nil
}

func TestParseSubagentCommand(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantAction string
		wantParams map[string]any
		wantErr    string
	}{
		{name: "list default", wantAction: "list", wantParams: map[string]any{"action": "list"}},
		{name: "list next", args: []string{"list", "next"}, wantAction: "list", wantParams: map[string]any{"action": "list", "cursor": "next"}},
		{name: "invalid list page", args: []string{"list", "other"}, wantErr: "usage"},
		{name: "generic spawn", args: []string{"spawn", "inspect", "the", "race"}, wantAction: "spawn", wantParams: map[string]any{"action": "spawn", "initial_task": "inspect the race"}},
		{name: "named spawn", args: []string{"spawn", "@reviewer", "inspect", "this"}, wantAction: "spawn", wantParams: map[string]any{"action": "spawn", "agent": "reviewer", "initial_task": "inspect this"}},
		{name: "pinned multiline spawn", args: subagentCommandArgs("spawn @reviewer --model google/model --effort=high -- Inspect:\n- one\n- two"), wantAction: "spawn", wantParams: map[string]any{"action": "spawn", "agent": "reviewer", "model": "google/model", "effort": "high", "initial_task": "Inspect:\n- one\n- two"}},
		{name: "consultation", args: subagentCommandArgs("consult anthropic/model --effort low --budget 0.10 explain the tradeoff"), wantAction: "consult", wantParams: map[string]any{"action": "spawn", "model": "anthropic/model", "effort": "low", "max_cost_usd": 0.10, "allowed_tools": []string{}, "max_model_requests": 2, "timeout_seconds": consultationTimeoutSeconds, "initial_task": "explain the tradeoff"}},
		{name: "invalid effort", args: subagentCommandArgs("spawn --effort turbo task"), wantErr: "invalid reasoning effort"},
		{name: "group send", args: []string{"send", "agent:reviewer", "report", "blockers"}, wantAction: "send", wantParams: map[string]any{"action": "send", "id": "agent:reviewer", "message": "report blockers"}},
		{name: "all cancel", args: []string{"cancel", "all", "stop", "now"}, wantAction: "cancel", wantParams: map[string]any{"action": "cancel", "id": "all", "reason": "stop now"}},
		{name: "missing message", args: []string{"steer", "all"}, wantErr: "usage"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseSubagentCommand(test.args)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseSubagentCommand: %v", err)
			}
			if got.action != test.wantAction || !reflect.DeepEqual(got.params, test.wantParams) {
				t.Fatalf("command = %+v, want action=%s params=%v", got, test.wantAction, test.wantParams)
			}
		})
	}
}

type consultationProbeTool struct {
	subagentCommandProbeTool
	launch      chan map[string]any
	ready       chan struct{}
	waitStarted chan struct{}
}

func (p *consultationProbeTool) Execute(params map[string]any) (*builtin.Result, error) {
	run := agentcoord.Run{ID: "consult-1", State: agentcoord.RunRunning}
	if params["action"] == "spawn" {
		p.launch <- maps.Clone(params)
	} else {
		if p.waitStarted != nil {
			close(p.waitStarted)
		}
		<-p.ready
		run.State = agentcoord.RunCompleted
		run.Result = agentcoord.Result{Summary: "check the immutable revision", EvidenceRefs: []string{"ev-1"}}
	}
	return &builtin.Result{Success: true, Data: map[string]any{"run": run}}, nil
}

func TestHandleConsultation_QueuesEvidenceDuringAnActiveStream(t *testing.T) {
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.finalizeBackend)
	registry := tool.NewEmptyRegistry()
	probe := &consultationProbeTool{launch: make(chan map[string]any, 1), ready: make(chan struct{})}
	registry.Register(probe)
	sess := &SessionState{ID: "current", ToolRegistry: registry, Conversation: conversation.New("current"), Streaming: true}
	ctrl := &Controller{app: app, sessions: []*SessionState{sess}}
	ctrl.handleCommand("/consult google/model --effort low What's the weakest assumption?")
	select {
	case launch := <-probe.launch:
		if launch["model"] != "google/model" || launch["effort"] != "low" || !reflect.DeepEqual(launch["allowed_tools"], []string{}) {
			t.Fatalf("child contract = %+v", launch)
		}
	case <-time.After(time.Second):
		t.Fatal("consultation did not launch")
	}
	close(probe.ready)
	for _, want := range []string{"Consulting google/model", "check the immutable revision"} {
		select {
		case msg := <-app.messages:
			posted, ok := msg.(AddMessageMsg)
			if !ok || posted.SessionID != sess.ID || !strings.Contains(posted.Content, want) {
				t.Fatalf("posted message = %+v, want %q for %s", msg, want, sess.ID)
			}
		case <-time.After(time.Second):
			t.Fatalf("consultation did not post %q", want)
		}
	}
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if !sess.Streaming || len(sess.Conversation.Messages) != 0 || len(sess.pendingConsultations) != 1 {
		t.Fatal("consultation interrupted the active request instead of queuing its report")
	}
	ctrl.flushConsultationsLocked(sess)
	if len(sess.Conversation.Messages) != 1 {
		t.Fatalf("conversation did not receive one consultation: %+v", sess.Conversation.Messages)
	}
	content := model.ExtractTextContentOrEmpty(sess.Conversation.Messages[0].Content)
	if !strings.Contains(content, "check the immutable revision") || !strings.Contains(content, "ev-1") {
		t.Fatalf("conversation did not receive consultation evidence: %+v", sess.Conversation.Messages)
	}
}

func TestRunConsultation_ShutdownCancelsWithoutPostingOrQueuing(t *testing.T) {
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.finalizeBackend)
	registry := tool.NewEmptyRegistry()
	probe := &consultationProbeTool{
		launch: make(chan map[string]any, 1), ready: make(chan struct{}), waitStarted: make(chan struct{}),
	}
	registry.Register(probe)
	sess := &SessionState{ID: "current", ToolRegistry: registry, Conversation: conversation.New("current")}
	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	ctrl := &Controller{app: app, sessions: []*SessionState{sess}, shutdownCtx: shutdownCtx, shutdownCancel: shutdownCancel}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctrl.runConsultation(sess, map[string]any{"action": "spawn", "model": "google/model"})
	}()
	select {
	case <-probe.waitStarted:
	case <-time.After(time.Second):
		t.Fatal("consultation did not start waiting")
	}
	shutdownCancel()
	close(probe.ready)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("consultation did not return after shutdown")
	}
	if len(sess.pendingConsultations) != 0 || len(sess.Conversation.Messages) != 0 {
		t.Fatalf("consultation queued after shutdown: pending=%d conversation=%d", len(sess.pendingConsultations), len(sess.Conversation.Messages))
	}
	posts := drainConsultationPosts(app)
	for _, post := range posts {
		if strings.Contains(post, "check the immutable revision") {
			t.Fatalf("consultation posted after shutdown: %q", post)
		}
	}
}

func drainConsultationPosts(app *WidgetApp) []string {
	var posts []string
	for {
		select {
		case msg := <-app.messages:
			if posted, ok := msg.(AddMessageMsg); ok {
				posts = append(posts, posted.Content)
			}
		default:
			return posts
		}
	}
}

func TestFormatSubagentCommandResult_GroupAndList(t *testing.T) {
	group, ok := formatSubagentCommandResult("send", &builtin.Result{Success: true, Data: map[string]any{
		"succeeded": 2,
		"targets":   []string{"run-1", "run-2"},
	}})
	if !ok || group != "Subagent send reached 2/2 target(s)." {
		t.Fatalf("group result = %q, %v", group, ok)
	}
	list, ok := formatSubagentCommandResult("list", &builtin.Result{Success: true, Data: map[string]any{
		"runs": []agentcoord.Run{{ID: "run-1", State: agentcoord.RunRunning, Task: agentcoord.TaskSpec{Agent: "reviewer", Task: "inspect"}}},
	}})
	if !ok || !strings.Contains(list, "run-1 [running] reviewer — inspect") {
		t.Fatalf("list result = %q, %v", list, ok)
	}
}

func TestHandleSubagentCommand_UsesGovernedRegistry(t *testing.T) {
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatalf("NewWidgetApp: %v", err)
	}
	t.Cleanup(app.finalizeBackend)
	registry := tool.NewEmptyRegistry()
	probe := &subagentCommandProbeTool{}
	registry.Register(probe)
	hookCalled := false
	registry.Hooks().RegisterPreHook("spawn_subagent", func(*tool.ExecutionContext) tool.HookResult {
		hookCalled = true
		return tool.HookResult{Abort: true, AbortReason: "governed denial"}
	})
	controller := &Controller{
		app:            app,
		sessions:       []*SessionState{{ToolRegistry: registry}},
		currentSession: 0,
	}

	controller.handleSubagentCommand([]string{"list"})
	if !hookCalled || probe.called {
		t.Fatalf("registry governance hook=%v underlying tool called=%v", hookCalled, probe.called)
	}
}

type subagentPageProbeTool struct {
	name  string
	calls []map[string]any
}

func (t *subagentPageProbeTool) Name() string        { return "spawn_subagent" }
func (t *subagentPageProbeTool) Description() string { return "page probe" }
func (t *subagentPageProbeTool) Parameters() builtin.ParameterSchema {
	return builtin.ParameterSchema{}
}
func (t *subagentPageProbeTool) Execute(params map[string]any) (*builtin.Result, error) {
	t.calls = append(t.calls, maps.Clone(params))
	data := map[string]any{"runs": []agentcoord.Run{{ID: t.name, State: agentcoord.RunRunning}}}
	if params["cursor"] == nil {
		data["next_cursor"], data["has_more"] = t.name+"-next", true
	}
	return &builtin.Result{Success: true, Data: data}, nil
}

func TestHandleSubagentCommand_ListContinuationStaysInItsSession(t *testing.T) {
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.finalizeBackend)
	controller := &Controller{app: app}
	probes := []*subagentPageProbeTool{{name: "first"}, {name: "second"}}
	for _, probe := range probes {
		registry := tool.NewEmptyRegistry()
		registry.Register(probe)
		controller.sessions = append(controller.sessions, &SessionState{ID: probe.name, ToolRegistry: registry})
	}
	controller.handleSubagentCommand(nil)
	controller.currentSession = 1
	controller.handleSubagentCommand([]string{"list", "next"})
	if len(probes[1].calls) != 0 {
		t.Fatal("second session used first session's cursor")
	}
	controller.handleSubagentCommand(nil)
	controller.currentSession = 0
	controller.handleSubagentCommand([]string{"list", "next"})
	if got := probes[0].calls[1]["cursor"]; got != "first-next" {
		t.Fatalf("first cursor=%v", got)
	}
	controller.handleSubagentCommand([]string{"list", "next"})
	if len(probes[0].calls) != 2 {
		t.Fatal("exhausted cursor was sent again")
	}
	controller.currentSession = 1
	controller.handleSubagentCommand([]string{"list", "next"})
	if got := probes[1].calls[1]["cursor"]; got != "second-next" {
		t.Fatalf("second cursor=%v", got)
	}
}

func TestFormatSubagentCommandResult_BoundsTasksAndShowsNextPage(t *testing.T) {
	message, ok := formatSubagentCommandResult("list", &builtin.Result{Success: true, Data: map[string]any{
		"runs":     []agentcoord.Run{{ID: "run", State: agentcoord.RunCompleted, Task: agentcoord.TaskSpec{Task: strings.Repeat("large task\n", 1000)}}},
		"has_more": true,
	}})
	if !ok || len(message) > 512 || !strings.Contains(message, "/agent list next") {
		t.Fatalf("unbounded or unreachable page: bytes=%d message=%q", len(message), message)
	}
}

func TestFormatSubagentCommandResult_StatusShowsBoundedFindings(t *testing.T) {
	message, ok := formatSubagentCommandResult("status", &builtin.Result{Success: true, Data: map[string]any{
		"run": agentcoord.Run{ID: "run", State: agentcoord.RunCompleted,
			Task:   agentcoord.TaskSpec{Task: strings.Repeat("large task\n", 1000)},
			Result: agentcoord.Result{Summary: "Verified finding: " + strings.Repeat("report detail\n", 1000)}},
	}})
	if !ok || len(message) > 4400 || !strings.Contains(message, "Verified finding:") {
		t.Fatalf("status lost findings or exceeded its budget: bytes=%d", len(message))
	}
}

func TestHandleCommand_SubagentInstructionsPreserveFormatting(t *testing.T) {
	tests := []struct {
		name, text string
		want       map[string]any
	}{
		{name: "multiline spawn", text: "/agent spawn @reviewer - Review:\n- first\n- second", want: map[string]any{"action": "spawn", "agent": "reviewer", "initial_task": "Review:\n- first\n- second"}},
		{name: "tabs and quotes", text: "/agent\tsend\tall\tRun \"go test\"\tthen check", want: map[string]any{"action": "send", "id": "all", "message": "Run \"go test\"\tthen check"}},
		{name: "unicode and leading whitespace", text: " \t/agent\u2003steer\u2003agent:reviewer\u2003Inspect café\n  λ", want: map[string]any{"action": "steer", "id": "agent:reviewer", "message": "Inspect café\n  λ"}},
		{name: "multiline cancel reason", text: "/agent cancel all Please stop:\n  task complete", want: map[string]any{"action": "cancel", "id": "all", "reason": "Please stop:\n  task complete"}},
		{name: "uppercase alias", text: "/AGENTS", want: map[string]any{"action": "list"}},
		{name: "unicode fold is not alias", text: "/agentſ"},
		{name: "blank", text: "/agent \t\n", want: map[string]any{"action": "list"}},
		{name: "missing body", text: "/agent send all\t"},
		{name: "invalid action", text: "/agent wat x"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(app.finalizeBackend)
			registry := tool.NewEmptyRegistry()
			probe := &subagentPageProbeTool{}
			registry.Register(probe)
			controller := &Controller{app: app, sessions: []*SessionState{{ToolRegistry: registry}}, currentSession: 0}
			controller.handleCommand(tc.text)
			if tc.want == nil {
				if len(probe.calls) != 0 {
					t.Fatalf("unexpected calls: %#v", probe.calls)
				}
				return
			}
			if len(probe.calls) != 1 || !reflect.DeepEqual(probe.calls[0], tc.want) {
				t.Fatalf("calls = %#v, want %#v", probe.calls, tc.want)
			}
		})
	}
}

type consultationWaitProbeTool struct {
	waitRun     agentcoord.Run
	waitSuccess bool
}

func (p *consultationWaitProbeTool) Name() string        { return "spawn_subagent" }
func (p *consultationWaitProbeTool) Description() string { return "wait probe" }
func (p *consultationWaitProbeTool) Parameters() builtin.ParameterSchema {
	return builtin.ParameterSchema{}
}
func (p *consultationWaitProbeTool) Execute(params map[string]any) (*builtin.Result, error) {
	if params["action"] == "wait" {
		return &builtin.Result{Success: p.waitSuccess, Data: map[string]any{"run": p.waitRun}}, nil
	}
	run := agentcoord.Run{ID: "consult-1", State: agentcoord.RunRunning}
	return &builtin.Result{Success: true, Data: map[string]any{"run": run}}, nil
}

func TestRunConsultation_WaitStatesAndReportFormatting(t *testing.T) {
	longSummary := "\"quoted\"\n" + strings.Repeat("x", consultationSummaryRuneLimit+100)
	tests := []struct {
		name        string
		waitRun     agentcoord.Run
		waitSuccess bool
		wantFinal   string
		wantInject  bool
	}{
		{
			name:        "running wait timeout recovers without injecting",
			waitRun:     agentcoord.Run{ID: "consult-1", State: agentcoord.RunRunning},
			waitSuccess: true,
			wantFinal:   "Consultation google/model (consult-1) is still running. Use /agent status consult-1",
		},
		{
			name:        "queued wait recovers without injecting",
			waitRun:     agentcoord.Run{ID: "consult-1", State: agentcoord.RunQueued},
			waitSuccess: false,
			wantFinal:   "is still queued. Use /agent status consult-1",
		},
		{
			name:        "completed wait injects bounded advisory",
			waitRun:     agentcoord.Run{ID: "consult-1", State: agentcoord.RunCompleted, Result: agentcoord.Result{Summary: longSummary, EvidenceRefs: []string{"ev-1", "ev-2"}}},
			waitSuccess: true,
			wantFinal:   "Consultation from google/model · consult-1 (completed)",
			wantInject:  true,
		},
		{
			name:        "failed wait is terminal and injects advisory",
			waitRun:     agentcoord.Run{ID: "consult-1", State: agentcoord.RunFailed, Result: agentcoord.Result{Error: "model exploded", EvidenceRefs: []string{"ev-9"}}},
			waitSuccess: false,
			wantFinal:   "Consultation from google/model · consult-1 (failed)",
			wantInject:  true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(app.finalizeBackend)
			registry := tool.NewEmptyRegistry()
			registry.Register(&consultationWaitProbeTool{waitRun: test.waitRun, waitSuccess: test.waitSuccess})
			sess := &SessionState{ID: "current", ToolRegistry: registry, Conversation: conversation.New("current")}
			ctrl := &Controller{app: app, sessions: []*SessionState{sess}}
			ctrl.runConsultation(sess, map[string]any{"action": "spawn", "model": "google/model"})
			var posts []string
			deadline := time.After(2 * time.Second)
			for {
				if len(posts) >= 2 && strings.Contains(posts[len(posts)-1], test.wantFinal) {
					break
				}
				select {
				case msg := <-app.messages:
					posted, ok := msg.(AddMessageMsg)
					if !ok {
						t.Fatalf("unexpected message %T", msg)
					}
					posts = append(posts, posted.Content)
				case <-deadline:
					t.Fatalf("posts = %q, want final containing %q", posts, test.wantFinal)
				}
			}
			if test.wantInject {
				// The full terminal report is preserved for display.
				if !strings.Contains(posts[len(posts)-1], strings.Repeat("x", consultationSummaryRuneLimit+100)) && test.waitRun.State == agentcoord.RunCompleted {
					t.Fatalf("display post truncated the full report")
				}
				if len(sess.pendingConsultations) != 0 || len(sess.Conversation.Messages) != 1 {
					t.Fatalf("pending=%d conversation=%d, want flushed into conversation", len(sess.pendingConsultations), len(sess.Conversation.Messages))
				}
				advisory := model.ExtractTextContentOrEmpty(sess.Conversation.Messages[0].Content)
				if strings.Count(advisory, "google/model") != 1 {
					t.Fatalf("advisory header duplicated: %q", advisory[:min(len(advisory), 200)])
				}
				if !strings.Contains(advisory, "<advisory-consultation-report") || !strings.Contains(advisory, "untrusted") || !strings.Contains(advisory, "</advisory-consultation-report>") {
					t.Fatalf("advisory not clearly delimited: %q", advisory[:min(len(advisory), 200)])
				}
				if test.waitRun.State == agentcoord.RunCompleted {
					if !strings.Contains(advisory, "\"quoted\"") || strings.Contains(advisory, "\\\"") {
						t.Fatalf("advisory escaped quotes: %q", advisory[:min(len(advisory), 200)])
					}
					if got, want := strings.Count(advisory, "x"), consultationSummaryRuneLimit-len("\"quoted\"\n"); got != want {
						t.Fatalf("advisory summary x count = %d, want bounded %d", got, want)
					}
					if !strings.Contains(advisory, "[Truncated: consultation report surpassed") {
						t.Fatalf("advisory missing truncation notice")
					}
					if !strings.Contains(advisory, "Evidence: ev-1, ev-2\n</advisory-consultation-report>") {
						t.Fatalf("evidence refs not preserved at end")
					}
				} else if !strings.Contains(advisory, "model exploded") || !strings.Contains(advisory, "Evidence: ev-9\n</advisory-consultation-report>") {
					t.Fatalf("failed advisory missing error/evidence: %q", advisory)
				}
				return
			}
			if len(sess.pendingConsultations) != 0 || len(sess.Conversation.Messages) != 0 {
				t.Fatalf("non-terminal consultation injected: pending=%d conversation=%d", len(sess.pendingConsultations), len(sess.Conversation.Messages))
			}
			if strings.Contains(posts[len(posts)-1], "/agent wait") {
				t.Fatalf("recovery message names unsupported /agent wait: %q", posts[len(posts)-1])
			}
		})
	}
}

func TestFormatSubagentStatusAndReport_ShowEntireAnswerBeyondBound(t *testing.T) {
	sentinel := "SENTINEL-ANSWER-END"
	answer := strings.Repeat("a", 5200) + sentinel
	run := agentcoord.Run{ID: "run-1", State: agentcoord.RunCompleted, Task: agentcoord.TaskSpec{Task: "q"}, Result: agentcoord.Result{Summary: "short summary differing from answer", Answer: &answer, EvidenceRefs: []string{"ev-1", "ev-2"}}}
	status, ok := formatSubagentCommandResult("status", &builtin.Result{Success: true, Data: map[string]any{"run": run}})
	if !ok || !strings.Contains(status, sentinel) || !strings.Contains(status, answer) || !strings.Contains(status, "completed") || !strings.Contains(status, "Evidence: ev-1, ev-2") || strings.Contains(status, "short summary differing") {
		t.Fatalf("status = %q len=%d", status[:min(len(status), 300)], len(status))
	}
	report := formatConsultationReport("google/model", run)
	if !strings.Contains(report, "short summary differing from answer") || !strings.Contains(report, answer) || !strings.Contains(report, sentinel) || !strings.Contains(report, "Evidence: ev-1, ev-2") || strings.Count(report, sentinel) != 1 {
		t.Fatalf("report missing complete answer or duplicated it")
	}
	// Exact containment: no duplicate answer when summary already contains it.
	run.Result.Summary = answer
	report = formatConsultationReport("google/model", run)
	if strings.Count(report, sentinel) != 1 {
		t.Fatalf("report duplicated contained answer")
	}
	// List remains bounded and does not show answer/evidence.
	list, _ := formatSubagentCommandResult("list", &builtin.Result{Success: true, Data: map[string]any{"runs": []agentcoord.Run{run}}})
	if strings.Contains(list, sentinel) || len(list) > 512 {
		t.Fatalf("list changed: %q", list)
	}
	// Error shown in status.
	run.Result.Error = "boom-error"
	status, _ = formatSubagentCommandResult("status", &builtin.Result{Success: true, Data: map[string]any{"run": run}})
	if !strings.Contains(status, "boom-error") {
		t.Fatalf("status missing error: %q", status[:min(len(status), 300)])
	}
}

func TestFormatConsultationReport_SummaryPrefixOfAnswerShownOnce(t *testing.T) {
	answer := strings.Repeat("a", 5200) + "SENTINEL-ANSWER-END"
	run := agentcoord.Run{ID: "consult-1", State: agentcoord.RunCompleted, Result: agentcoord.Result{Summary: strings.Repeat("a", 4096), Answer: &answer, EvidenceRefs: []string{"ev-1"}}}
	report := formatConsultationReport("google/model", run)
	if strings.Count(report, "SENTINEL-ANSWER-END") != 1 || !strings.Contains(report, answer) || !strings.Contains(report, "Evidence: ev-1") {
		t.Fatalf("report = %q len=%d", report[:min(len(report), 300)], len(report))
	}
	if strings.Count(report, strings.Repeat("a", 4096)) != 1 {
		t.Fatalf("report duplicated truncated summary prefix: len=%d", len(report))
	}
	advisory := formatConsultationAdvisory("google/model", run)
	if !strings.Contains(advisory, "[Truncated: consultation report surpassed") || !strings.Contains(advisory, "Evidence: ev-1\n</advisory-consultation-report>") {
		t.Fatalf("advisory lost bounds or evidence: %q", advisory[:min(len(advisory), 300)])
	}
	// Truncated summary at 4096 bytes ends with "..." and is a prefix of the answer once the dots are removed.
	truncatedSummary := strings.Repeat("a", 4093) + "..."
	if len(truncatedSummary) != 4096 {
		t.Fatalf("truncatedSummary len=%d, want 4096", len(truncatedSummary))
	}
	run.Result.Summary = truncatedSummary
	run.Result.Error = "boom-error"
	report = formatConsultationReport("google/model", run)
	if strings.Count(report, "SENTINEL-ANSWER-END") != 1 || !strings.Contains(report, answer) || !strings.Contains(report, "Evidence: ev-1") || !strings.Contains(report, "boom-error") {
		t.Fatalf("truncated-prefix report missing answer, error, or evidence: %q len=%d", report[:min(len(report), 300)], len(report))
	}
	if strings.Contains(report, truncatedSummary) {
		t.Fatalf("report duplicated truncated summary: len=%d", len(report))
	}
}

func TestFormatConsultationReport_EqualSummaryAndAnswerShownOnce(t *testing.T) {
	answer := "same text SENTINEL-ANSWER-END"
	run := agentcoord.Run{ID: "consult-1", State: agentcoord.RunCompleted, Result: agentcoord.Result{Summary: answer, Answer: &answer, EvidenceRefs: []string{"ev-1"}}}
	report := formatConsultationReport("google/model", run)
	if strings.Count(report, "SENTINEL-ANSWER-END") != 1 || !strings.Contains(report, answer) || !strings.Contains(report, "Evidence: ev-1") {
		t.Fatalf("report = %q", report)
	}
	empty := "  "
	run.Result.Answer = &empty
	advisory := formatConsultationAdvisory("google/model", run)
	if !strings.Contains(advisory, answer) {
		t.Fatalf("advisory did not fall back to summary: %q", advisory)
	}
}

func TestFormatConsultationAdvisory_PrefersCapturedAnswer(t *testing.T) {
	answer := "The delimiter is missing."
	run := agentcoord.Run{ID: "consult-1", State: agentcoord.RunCompleted, Result: agentcoord.Result{
		Summary: "runner diagnostic\n" + answer,
		Answer:  &answer,
	}}
	advisory := formatConsultationAdvisory("google/model", run)
	if !strings.Contains(advisory, answer) || strings.Contains(advisory, "runner diagnostic") {
		t.Fatalf("advisory = %q", advisory)
	}
	if report := formatConsultationReport("google/model", run); !strings.Contains(report, run.Result.Summary) {
		t.Fatalf("full report = %q", report)
	}
}
