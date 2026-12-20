package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/runledger"
	"m31labs.dev/buckley/pkg/subagent"
)

func resetDelegationGuardForTest() {
	g := GetDelegationGuard()
	g.mu.Lock()
	g.delegationTimes = nil
	g.lastDelegation = make(map[string]time.Time)
	g.mu.Unlock()
}

type scriptedInProcCaller struct {
	mu      sync.Mutex
	calls   int
	onCall  func(ctx context.Context, callIdx int, req model.ChatRequest) (*model.ChatResponse, error)
	reqs    []model.ChatRequest
	seenMsg []string
}

func (s *scriptedInProcCaller) Call(ctx context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
	s.mu.Lock()
	idx := s.calls
	s.calls++
	s.reqs = append(s.reqs, req)
	for _, m := range req.Messages {
		s.seenMsg = append(s.seenMsg, m.Role+":"+modelMessageText(m.Content))
	}
	fn := s.onCall
	s.mu.Unlock()
	return fn(ctx, idx, req)
}

func inProcToolCallResponse(id, name string, args map[string]any, finish string, pt, ct int) *model.ChatResponse {
	rawArgs, _ := json.Marshal(args)
	return &model.ChatResponse{
		ID:    "resp-" + id,
		Model: "test-model",
		Choices: []model.Choice{{
			Index:        0,
			FinishReason: finish,
			Message: model.Message{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:   id,
					Type: "function",
					Function: model.FunctionCall{
						Name:      name,
						Arguments: string(rawArgs),
					},
				}},
			},
		}},
		Usage:        model.Usage{PromptTokens: pt, CompletionTokens: ct, TotalTokens: pt + ct},
		UsagePresent: true,
	}
}

func inProcFinalResponse(content string, pt, ct int) *model.ChatResponse {
	return &model.ChatResponse{
		ID:    "resp-final",
		Model: "test-model",
		Choices: []model.Choice{{
			Index:        0,
			FinishReason: "stop",
			Message: model.Message{
				Role:    "assistant",
				Content: content,
			},
		}},
		Usage:        model.Usage{PromptTokens: pt, CompletionTokens: ct, TotalTokens: pt + ct},
		UsagePresent: true,
	}
}

func initTestGoModule(t testing.TB, dir string) {
	t.Helper()
	files := map[string]string{
		"go.mod":          "module example.com/thin\n\ngo 1.22\n",
		"pkg/a/a.go":      "package a\n\nfunc Alpha() string {\n\treturn \"old-a\"\n}\n",
		"pkg/b/b.go":      "package b\n\nfunc Beta() string {\n\treturn \"old-b\"\n}\n",
		"pkg/a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestAlpha(t *testing.T) {\n\tif got := Alpha(); got == \"\" {\n\t\tt.Fatal(\"empty\")\n\t}\n}\n",
		"pkg/b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestBeta(t *testing.T) {\n\tif got := Beta(); got == \"\" {\n\t\tt.Fatal(\"empty\")\n\t}\n}\n",
	}
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
}

func newTestSwarmSubagentTool(t testing.TB, workDir string, factory func(string) agentloop.ModelCaller) *SubagentTool {
	t.Helper()
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "1")
	ledgerPath := filepath.Join(t.TempDir(), "ledger.db")
	ev, err := evidence.New(ledgerPath)
	if err != nil {
		t.Fatalf("evidence.New: %v", err)
	}
	t.Cleanup(func() { _ = ev.Close() })
	ledger, err := runledger.NewWithDB(ev.DB())
	if err != nil {
		t.Fatalf("runledger.NewWithDB: %v", err)
	}
	st := &SubagentTool{modelCallerFactory: factory}
	st.SetWorkDir(workDir)
	st.SetTelemetry(nil, "test-swarm-session")
	st.SetDurability(ledger, ev)
	resetDelegationGuardForTest()
	return st
}

func TestShouldRunInProcess(t *testing.T) {
	entityTools := entityEditorAllowedTools([]string{"a.go::decl:Foo"})
	cases := []struct {
		name      string
		mode      string
		req       subagent.Request
		customCmd string
		want      bool
	}{
		{
			name: "auto entity editor runs inproc",
			mode: executionModeAuto,
			req:  subagent.Request{AllowedTools: entityTools},
			want: true,
		},
		{
			name: "empty mode defaults auto inproc",
			mode: "",
			req:  subagent.Request{AllowedTools: []string{"read_file", "edit_file", "run_verification"}},
			want: true,
		},
		{
			name: "explicit process disables inproc",
			mode: executionModeProcess,
			req:  subagent.Request{AllowedTools: entityTools},
			want: false,
		},
		{
			name: "run_shell falls back to process",
			mode: executionModeAuto,
			req:  subagent.Request{AllowedTools: []string{"read_file", "run_shell"}},
			want: false,
		},
		{
			name: "exec_program falls back to process",
			mode: executionModeAuto,
			req:  subagent.Request{AllowedTools: []string{"exec_program"}},
			want: false,
		},
		{
			name: "graft_coord falls back to process",
			mode: executionModeAuto,
			req:  subagent.Request{AllowedTools: []string{"graft_coord", "edit_file"}},
			want: false,
		},
		{
			name:      "custom command falls back to process",
			mode:      executionModeAuto,
			req:       subagent.Request{AllowedTools: entityTools},
			customCmd: "/usr/local/bin/custom-buckley",
			want:      false,
		},
		{
			name: "agent profile falls back to process",
			mode: executionModeAuto,
			req:  subagent.Request{Agent: "architect", AllowedTools: entityTools},
			want: false,
		},
		{
			name: "nil allowed tools under auto falls back to process",
			mode: executionModeAuto,
			req:  subagent.Request{AllowedTools: nil},
			want: false,
		},
		{
			name: "nil allowed tools under forced inproc runs inproc",
			mode: executionModeInProc,
			req:  subagent.Request{AllowedTools: nil},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldRunInProcess(tc.mode, tc.req, tc.customCmd); got != tc.want {
				t.Fatalf("shouldRunInProcess(%q) = %v, want %v", tc.mode, got, tc.want)
			}
		})
	}
}

func TestSwarmInProc_OverlayEditAndVerify(t *testing.T) {
	workDir := t.TempDir()
	initTestGoModule(t, workDir)

	var seenLock sync.Mutex
	seenTools := map[string][]string{}

	factory := func(modelID string) agentloop.ModelCaller {
		return &scriptedInProcCaller{
			onCall: func(_ context.Context, callIdx int, req model.ChatRequest) (*model.ChatResponse, error) {
				var names []string
				for _, td := range req.Tools {
					if fn, ok := td["function"].(map[string]any); ok {
						if name, ok := fn["name"].(string); ok {
							names = append(names, name)
						}
					}
				}
				seenLock.Lock()
				seenTools[modelID] = names
				seenLock.Unlock()

				targetPath, pkgPath, sym, repl := "pkg/a/a.go", "./pkg/a", "Alpha", "func Alpha() string {\n\treturn \"new-a\"\n}"
				if strings.Contains(modelID, "beta") {
					targetPath, pkgPath, sym, repl = "pkg/b/b.go", "./pkg/b", "Beta", "func Beta() string {\n\treturn \"new-b\"\n}"
				}
				switch callIdx {
				case 0:
					return inProcToolCallResponse("tc1", "edit_decl", map[string]any{
						"path":        targetPath,
						"symbol":      sym,
						"replacement": repl,
					}, "tool_calls", 100, 20), nil
				case 1:
					return inProcToolCallResponse("tc2", "run_verification", map[string]any{
						"command": "go test " + pkgPath,
					}, "tool_calls", 120, 15), nil
				default:
					return inProcFinalResponse("updated "+sym, 140, 10), nil
				}
			},
		}
	}

	st := newTestSwarmSubagentTool(t, workDir, factory)
	defer func() { _ = st.Close() }()

	res, err := st.Execute(map[string]any{
		"action":          "swarm",
		"execution_mode":  "inproc",
		"overlay":         true,
		"max_concurrency": 2,
		"worker_defaults": map[string]any{
			"role":               "implementer",
			"max_model_requests": 8,
		},
		"workers": []any{
			map[string]any{
				"id":           "w_alpha",
				"model":        "mock/alpha",
				"resources":    []any{"pkg/a/a.go::decl:function_declaration::Alpha:0"},
				"initial_task": "Update Alpha",
			},
			map[string]any{
				"id":           "w_beta",
				"model":        "mock/beta",
				"resources":    []any{"pkg/b/b.go::decl:function_declaration::Beta:0"},
				"initial_task": "Update Beta",
			},
		},
	})
	if err != nil {
		t.Fatalf("Execute swarm err: %v", err)
	}
	if !res.Success {
		t.Fatalf("swarm failed: %s (data=%#v)", res.Error, res.Data)
	}

	rawWorkers, _ := res.Data["workers"].([]swarmRecord)
	if len(rawWorkers) != 2 {
		t.Fatalf("worker count = %d, want 2", len(rawWorkers))
	}
	for _, rec := range rawWorkers {
		if rec.ExecutionMode != executionModeInProc {
			t.Fatalf("worker %s execution_mode = %q, want %q", rec.ID, rec.ExecutionMode, executionModeInProc)
		}
		if rec.Usage == nil || rec.Usage.ModelRequests == 0 || rec.Usage.ToolCalls != 2 {
			t.Fatalf("worker %s unexpected usage: %+v", rec.ID, rec.Usage)
		}
	}

	// Both edits must be promoted to live disk.
	gotA, _ := os.ReadFile(filepath.Join(workDir, "pkg/a/a.go"))
	gotB, _ := os.ReadFile(filepath.Join(workDir, "pkg/b/b.go"))
	if !strings.Contains(string(gotA), `"new-a"`) || !strings.Contains(string(gotB), `"new-b"`) {
		t.Fatalf("promoted files missing updates:\na.go:\n%s\nb.go:\n%s", gotA, gotB)
	}
	// Narrowed 6-tool entity_editor schema only.
	if got := seenTools["mock/alpha"]; len(got) != 6 {
		t.Fatalf("entity_editor tools = %v (len %d), want 6", got, len(got))
	}
}

func TestSwarmInProc_LiveSteerCommand(t *testing.T) {
	workDir := t.TempDir()
	initTestGoModule(t, workDir)

	cmdCh := make(chan subagent.CommandDelivery, 1)
	r1Started := make(chan struct{})
	r1Release := make(chan struct{})
	var gotSteer bool
	runner := &buckleySubagentRunner{
		workDir:       workDir,
		executionMode: executionModeInProc,
		modelCallerFactory: func(_ string) agentloop.ModelCaller {
			return &scriptedInProcCaller{
				onCall: func(_ context.Context, callIdx int, req model.ChatRequest) (*model.ChatResponse, error) {
					if callIdx == 0 {
						close(r1Started)
						<-r1Release
						return inProcToolCallResponse("s1", "read_decl", map[string]any{"path": "pkg/a/a.go", "symbol": "Alpha"}, "tool_calls", 40, 10), nil
					}
					for _, m := range req.Messages {
						if strings.Contains(modelMessageText(m.Content), "STEER_DIRECTIVE_42") {
							gotSteer = true
						}
					}
					return inProcFinalResponse("ok", 50, 10), nil
				},
			}
		},
	}

	var out subagent.CapturedOutput
	var runErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		req := subagent.Request{
			ID:              "run-steer-1",
			ParentSessionID: "sess-1",
			Model:           "mock/steer",
			Task:            "Inspect Alpha",
			AllowedTools:    []string{"read_decl"},
			Budget:          agentcoord.Budget{MaxModelRequests: 5},
		}
		out, runErr = runner.runInProcess(context.Background(), req, subagent.ChildContractFromRequest(req), workDir, nil, nil, nil, nil, nil, nil, cmdCh)
	}()

	<-r1Started
	cmdCh <- subagent.CommandDelivery{
		Message: agentcoord.Message{Kind: "steer", Content: "STEER_DIRECTIVE_42"},
	}
	close(r1Release)
	wg.Wait()
	if out.SpoolPath != "" {
		_ = os.Remove(out.SpoolPath)
	}
	if runErr != nil {
		t.Fatalf("runInProcess steer err: %v", runErr)
	}
	if !gotSteer {
		t.Fatal("expected round 2 request to include STEER_DIRECTIVE_42")
	}
}

func TestSwarmInProc_CompletionContractBlocksUnverifiedEdit(t *testing.T) {
	workDir := t.TempDir()
	initTestGoModule(t, workDir)

	runner := &buckleySubagentRunner{
		workDir:       workDir,
		executionMode: executionModeInProc,
		modelCallerFactory: func(_ string) agentloop.ModelCaller {
			return &scriptedInProcCaller{
				onCall: func(_ context.Context, callIdx int, _ model.ChatRequest) (*model.ChatResponse, error) {
					switch callIdx {
					case 0:
						return inProcToolCallResponse("e1", "edit_decl", map[string]any{
							"path":        "pkg/a/a.go",
							"symbol":      "Alpha",
							"replacement": "func Alpha() string {\n\treturn \"unverified\"\n}",
						}, "tool_calls", 50, 15), nil
					default:
						// Claims done without calling run_verification; repair pass also refuses to verify.
						return inProcFinalResponse("done without verify", 60, 10), nil
					}
				},
			}
		},
	}

	req := subagent.Request{
		ID:              "run-unverified",
		ParentSessionID: "sess-unverified",
		Model:           "mock/unverified",
		Task:            "Edit Alpha without verifying",
		AllowedTools:    []string{"edit_decl", "run_verification"},
		WorkspaceClaims: []string{"pkg/a/a.go::decl:Alpha"},
		Budget:          agentcoord.Budget{MaxModelRequests: 5},
	}
	out, err := runner.runInProcess(context.Background(), req, subagent.ChildContractFromRequest(req), workDir, nil, nil, nil, nil, nil, nil, nil)
	if out.SpoolPath != "" {
		_ = os.Remove(out.SpoolPath)
	}
	if err == nil {
		t.Fatalf("expected completion contract failure when edit is unverified, got nil error (answer=%v)", out.Preview)
	}
}

func TestSwarmInProc_WriteAttempts(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     string
		oldTexts []string
		wantErr  bool
		wantFile string
	}{
		{"standard failure", "standard", []string{"missing"}, true, "before"},
		{"batch failure", "batch", []string{"missing"}, true, "before"},
		{"no write needed", "standard", nil, false, "before"},
		{"successful retry", "batch", []string{"missing", "before"}, false, "after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workDir := t.TempDir()
			path := filepath.Join(workDir, "target.txt")
			if err := os.WriteFile(path, []byte("before"), 0o644); err != nil {
				t.Fatal(err)
			}
			runner := &buckleySubagentRunner{
				workDir: workDir,
				modelCallerFactory: func(string) agentloop.ModelCaller {
					return &scriptedInProcCaller{onCall: func(_ context.Context, i int, _ model.ChatRequest) (*model.ChatResponse, error) {
						if i >= len(tc.oldTexts) {
							return inProcFinalResponse("done", 10, 5), nil
						}
						return inProcToolCallResponse(fmt.Sprintf("edit%d", i), "edit_file", map[string]any{
							"path": "target.txt", "old_string": tc.oldTexts[i], "new_string": "after",
						}, "tool_calls", 10, 5), nil
					}}
				},
			}
			req := subagent.Request{
				ID: "run-write", ParentSessionID: "sess-write", Model: "mock/write",
				Task:            "Update target.txt if needed",
				AllowedTools:    []string{"edit_file", "run_verification"},
				WorkspaceClaims: []string{"target.txt"},
				Budget:          agentcoord.Budget{MaxModelRequests: 5},
			}
			env := map[string]string{"BUCKLEY_VERIFY_MODE": tc.mode}
			out, err := runner.runInProcess(context.Background(), req, subagent.ChildContractFromRequest(req), workDir, nil, nil, nil, nil, env, nil, nil)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "edit_file") || !strings.Contains(err.Error(), "old_string not found") {
					t.Fatalf("expected edit failure with original error, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if out.Preview != "done" {
				t.Fatalf("expected captured answer, got %q", out.Preview)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != tc.wantFile {
				t.Fatalf("target.txt = %q, %v, want %q", got, err, tc.wantFile)
			}
		})
	}
}

func TestInProcScopeGuard_EnforcesClaimedPaths(t *testing.T) {
	workDir := t.TempDir()
	initTestGoModule(t, workDir)

	sess, err := overlay.PrepareSession(workDir, []string{"pkg/a/a.go::decl:function_declaration::Alpha:0"})
	if err != nil {
		t.Fatalf("PrepareSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	guard := newInProcScopeGuard(workDir, []string{"pkg/a/a.go::decl:function_declaration::Alpha:0"}, sess)

	claimedHost, _, err := sess.ResolveHostPath("pkg/a/a.go")
	if err != nil {
		t.Fatalf("ResolveHostPath: %v", err)
	}
	unlock, err := guard.LockEdit(claimedHost)
	if err != nil {
		t.Fatalf("expected claimed host path %q to lock, got %v", claimedHost, err)
	}
	if err := guard.ValidateEdit(claimedHost, "before", "after"); err != nil {
		t.Fatalf("expected ValidateEdit on claimed path to pass, got %v", err)
	}
	_ = unlock()

	unclaimed := filepath.Join(workDir, "pkg/b/b.go")
	if _, err := guard.LockEdit(unclaimed); err == nil || !strings.Contains(err.Error(), "outside claimed resources") {
		t.Fatalf("expected unclaimed LockEdit rejection, got %v", err)
	}
	if err := guard.ValidateEdit(unclaimed, "before", "after"); err == nil || !strings.Contains(err.Error(), "outside claimed resources") {
		t.Fatalf("expected unclaimed ValidateEdit rejection, got %v", err)
	}

	escape := filepath.Join(filepath.Dir(workDir), "escape.go")
	if err := guard.ValidateEdit(escape, "", ""); err == nil || !strings.Contains(err.Error(), "escapes workdir") {
		t.Fatalf("expected escape rejection, got %v", err)
	}
}

func TestSwarmInProc_PromptCacheAndZeroSpool(t *testing.T) {
	workDir := t.TempDir()
	initTestGoModule(t, workDir)

	var mu sync.Mutex
	var cacheKeys []string
	var spooled bool

	runner := &buckleySubagentRunner{
		workDir:       workDir,
		executionMode: executionModeInProc,
		modelCallerFactory: func(_ string) agentloop.ModelCaller {
			return &scriptedInProcCaller{
				onCall: func(_ context.Context, _ int, req model.ChatRequest) (*model.ChatResponse, error) {
					if req.PromptCache == nil || !req.PromptCache.Enabled {
						t.Fatalf("expected PromptCache.Enabled=true, got %#v", req.PromptCache)
					}
					mu.Lock()
					cacheKeys = append(cacheKeys, req.PromptCacheKey)
					mu.Unlock()
					return inProcFinalResponse("ok-cached", 30, 5), nil
				},
			}
		},
	}

	for _, id := range []string{"w1", "w2"} {
		req := subagent.Request{
			ID:              "run-" + id,
			ParentSessionID: "sess-shared",
			Model:           "mock/cache",
			Task:            "Inspect " + id,
			AllowedTools:    []string{"read_decl"},
			WorkspaceClaims: []string{"pkg/a/a.go::decl:Alpha"},
			Budget:          agentcoord.Budget{MaxModelRequests: 3},
		}
		out, err := runner.runInProcess(
			context.Background(),
			req,
			subagent.ChildContractFromRequest(req),
			workDir,
			nil,
			nil,
			nil,
			nil,
			map[string]string{"BUCKLEY_SWARM_ID": "swarm-shared", "BUCKLEY_WORKER_ROLE": "entity_editor"},
			nil,
			nil,
		)
		if err != nil {
			t.Fatalf("runInProcess(%s) err: %v", id, err)
		}
		if out.SpoolPath != "" {
			spooled = true
			_ = os.Remove(out.SpoolPath)
		}
		if out.Preview != "ok-cached" || out.Answer == nil || *out.Answer != "ok-cached" {
			t.Fatalf("unexpected bounded zero-spool capture: %+v", out)
		}
	}
	if spooled {
		t.Fatal("expected bounded in-process output to skip temp spool file")
	}
	if len(cacheKeys) != 2 || cacheKeys[0] == "" || cacheKeys[0] != cacheKeys[1] {
		t.Fatalf("expected shared non-empty PromptCacheKey across workers, got %v", cacheKeys)
	}
}

func TestSwarmInProc_RejectOverlappingClaims(t *testing.T) {
	workDir := t.TempDir()
	initTestGoModule(t, workDir)
	st := newTestSwarmSubagentTool(t, workDir, nil)
	t.Cleanup(func() { _ = st.Close() })
	workers := make([]any, 2)
	for i := range workers {
		workers[i] = map[string]any{
			"id": fmt.Sprintf("worker%d", i), "model": "mock/bench", "role": "entity_editor",
			"resources":    []any{"pkg/a/a.go::decl:function_declaration::Alpha:0"},
			"initial_task": "Inspect Alpha",
		}
	}
	res, err := st.Execute(map[string]any{"action": "swarm", "execution_mode": "inproc", "isolation": "overlay", "workers": workers})
	if err != nil || res.Success || !strings.Contains(res.Error, "BUC1102") {
		t.Fatalf("overlap should fail before launch, got %v, %v", res, err)
	}
}

func BenchmarkSwarmInProc(b *testing.B) {
	for _, nWorkers := range []int{1, 8, 16, 32, 64} {
		b.Run(fmt.Sprintf("Workers_%d", nWorkers), func(b *testing.B) {
			workDir := b.TempDir()
			initTestGoModule(b, workDir)

			var inFlight, peak atomic.Int32
			factory := func(modelID string) agentloop.ModelCaller {
				return &scriptedInProcCaller{
					onCall: func(_ context.Context, _ int, _ model.ChatRequest) (*model.ChatResponse, error) {
						n := inFlight.Add(1)
						defer inFlight.Add(-1)
						for prev := peak.Load(); n > prev && !peak.CompareAndSwap(prev, n); prev = peak.Load() {
						}
						return inProcFinalResponse("ok-"+modelID, 50, 10), nil
					},
				}
			}

			b.ReportAllocs()
			runtime.GC()
			var msBefore, msAfter runtime.MemStats
			runtime.ReadMemStats(&msBefore)

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				resetDelegationGuardForTest()
				st := newTestSwarmSubagentTool(b, workDir, factory)
				workers := make([]any, nWorkers)
				for w := 0; w < nWorkers; w++ {
					workers[w] = map[string]any{
						"id":                 fmt.Sprintf("worker%d", w),
						"model":              "mock/bench",
						"role":               "worker",
						"allowed_tools":      []any{"read_file"},
						"max_model_requests": 4,
						"initial_task":       "Inspect Alpha",
					}
				}
				res, err := st.Execute(map[string]any{
					"action":          "swarm",
					"execution_mode":  "inproc",
					"isolation":       "none",
					"max_concurrency": nWorkers,
					"workers":         workers,
				})
				_ = st.Close()
				_ = st.evidence.(*evidence.SQLiteStore).Close()
				if err != nil || !res.Success {
					b.Fatalf("bench swarm failed: err=%v res=%.1200v", err, res)
				}
			}
			b.StopTimer()

			runtime.GC()
			runtime.ReadMemStats(&msAfter)
			delta := int64(msAfter.HeapAlloc) - int64(msBefore.HeapAlloc)
			if delta < 0 {
				delta = 0
			}
			b.ReportMetric(float64(peak.Load()), "peak_calls")
			b.ReportMetric(float64(delta)/float64(nWorkers*b.N)/1024.0, "heap_KB/worker")
		})
	}
}

func TestInProcReasoningConfig_EffortModes(t *testing.T) {
	if got := inProcReasoningConfig(""); got != nil {
		t.Fatalf("empty = %#v, want nil", got)
	}
	if got := inProcReasoningConfig("auto"); got != nil {
		t.Fatalf("auto = %#v, want nil", got)
	}
	for _, off := range []string{"off", "none", " OFF "} {
		got := inProcReasoningConfig(off)
		if got == nil || got.Enabled == nil || *got.Enabled || got.Effort != "" {
			t.Fatalf("inProcReasoningConfig(%q) = %#v, want Enabled=false", off, got)
		}
	}
	got := inProcReasoningConfig("low")
	if got == nil || got.Effort != "low" || got.Enabled != nil {
		t.Fatalf("low = %#v, want Effort=low", got)
	}
}

func TestDiffCheckpointFolder_PreservesPrefixAndState(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "foo.go"), []byte("package demo\nfunc Foo() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess, err := overlay.PrepareSession(dir, []string{"foo.go"})
	if err != nil {
		t.Fatalf("PrepareSession: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	hostPath, _, err := sess.ResolveHostPath("foo.go")
	if err != nil {
		t.Fatalf("ResolveHostPath: %v", err)
	}
	if err := os.WriteFile(hostPath, []byte("package demo\nfunc Foo() int { return 42 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	conv := conversation.New("fold-test")
	sysText := "Static worker system prompt"
	userText := "Base task prompt with hydrated AST"
	conv.AddSystemMessage(sysText)
	conv.AddUserMessage(userText)
	basePrefixLen := len(conv.Messages)

	folder := newDiffCheckpointFolderFromEnv(map[string]string{
		"BUCKLEY_CONTEXT_FOLD_TOOL_CALLS": "2",
		"BUCKLEY_CONTEXT_FOLD_MIN_BYTES":  "0",
	}, true)
	conv.AddToolCallMessage([]model.ToolCall{{ID: "tc1", Type: "function", Function: model.FunctionCall{Name: "read_file"}}})
	conv.AddToolResponseMessage("tc1", "read_file", "contents")
	folder.RecordToolOutcome("read_file", agentloop.ToolOutcome{Success: true, Content: "ok"})

	if folded := folder.MaybeFold(conv, sess, basePrefixLen); folded {
		t.Fatal("should not fold before tool threshold")
	}

	conv.AddUserMessage("intermediate noise")
	folder.RecordToolOutcome("run_verification", agentloop.ToolOutcome{
		VerificationObserved: true,
		VerificationPassed:   false,
		Content:              "FAIL TestFoo: expected 42",
	})
	folder.RecordCoordinatorNote("Priority steer", "keep API surface unchanged")

	if folded := folder.MaybeFold(conv, sess, basePrefixLen); !folded {
		t.Fatal("expected fold once tool threshold reached")
	}
	if len(conv.Messages) != basePrefixLen+1 {
		t.Fatalf("len(Messages) = %d, want %d", len(conv.Messages), basePrefixLen+1)
	}
	if conv.Messages[0].Role != "system" || conv.Messages[0].Content != sysText {
		t.Fatalf("system prefix mutated: %+v", conv.Messages[0])
	}
	if conv.Messages[1].Role != "user" || conv.Messages[1].Content != userText {
		t.Fatalf("user prefix mutated: %+v", conv.Messages[1])
	}
	chk, _ := conv.Messages[basePrefixLen].Content.(string)
	for _, want := range []string{"[DIFF CHECKPOINT #1]", "foo.go", "+func Foo() int { return 42 }", "FAIL TestFoo: expected 42", "keep API surface unchanged"} {
		if !strings.Contains(chk, want) {
			t.Fatalf("checkpoint missing %q:\n%s", want, chk)
		}
	}

	// Passing verification clears stale diagnostic on next fold.
	conv.AddUserMessage("more turns")
	folder.RecordToolOutcome("run_verification", agentloop.ToolOutcome{
		VerificationObserved: true,
		VerificationPassed:   true,
		Content:              "PASS",
	})
	folder.RecordToolOutcome("read_file", agentloop.ToolOutcome{Success: true})
	if folded := folder.MaybeFold(conv, sess, basePrefixLen); !folded {
		t.Fatal("expected second fold")
	}
	chk2, _ := conv.Messages[basePrefixLen].Content.(string)
	if strings.Contains(chk2, "FAIL TestFoo") {
		t.Fatalf("expected passing run_verification to clear prior failure diagnostic:\n%s", chk2)
	}
}

func TestDiffCheckpointFolder_SkipsFoldWithoutDiffOrDiagnostic(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "foo.go"), []byte("package demo\nfunc Foo() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess, err := overlay.PrepareSession(dir, []string{"foo.go"})
	if err != nil {
		t.Fatalf("PrepareSession: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	conv := conversation.New("no-fold-empty")
	conv.AddSystemMessage("sys")
	conv.AddUserMessage("task")
	basePrefixLen := len(conv.Messages)
	conv.AddToolCallMessage([]model.ToolCall{{ID: "tc1", Type: "function", Function: model.FunctionCall{Name: "read_file"}}})
	conv.AddToolResponseMessage("tc1", "read_file", "package demo\n")
	conv.AddToolCallMessage([]model.ToolCall{{ID: "tc2", Type: "function", Function: model.FunctionCall{Name: "code_outline"}}})
	conv.AddToolResponseMessage("tc2", "code_outline", "Foo")
	origLen := len(conv.Messages)

	folder := newDiffCheckpointFolderFromEnv(map[string]string{
		"BUCKLEY_CONTEXT_FOLD_TOOL_CALLS": "2",
		"BUCKLEY_CONTEXT_FOLD_MIN_BYTES":  "0",
	}, true)
	folder.RecordToolOutcome("read_file", agentloop.ToolOutcome{Success: true, Content: "ok"})
	folder.RecordToolOutcome("code_outline", agentloop.ToolOutcome{Success: true, Content: "ok"})

	if folded := folder.MaybeFold(conv, sess, basePrefixLen); folded {
		t.Fatal("expected MaybeFold to return false when overlay has no diff and no failure diagnostic")
	}
	if len(conv.Messages) != origLen {
		t.Fatalf("messages mutated when fold skipped: len=%d, want %d", len(conv.Messages), origLen)
	}
	if folded := folder.MaybeFold(conv, nil, basePrefixLen); folded {
		t.Fatal("expected MaybeFold to return false when sess is nil and no failure diagnostic")
	}
	if len(conv.Messages) != origLen {
		t.Fatalf("messages mutated on nil sess when fold skipped: len=%d, want %d", len(conv.Messages), origLen)
	}
}

func TestAdversarialRoleScopeFilter(t *testing.T) {
	red := adversarialRoleFilter("red")
	if err := red("pkg/foo/bar_test.go"); err != nil {
		t.Fatalf("red should allow *_test.go: %v", err)
	}
	if err := red("pkg/foo/bar.go"); err == nil {
		t.Fatal("red must reject non-test file")
	}
	blue := adversarialRoleFilter("blue")
	if err := blue("pkg/foo/bar.go"); err != nil {
		t.Fatalf("blue should allow non-test file: %v", err)
	}
	if err := blue("pkg/foo/bar_test.go"); err == nil {
		t.Fatal("blue must reject *_test.go")
	}
}

func TestProfileWriteFilterEnforcement(t *testing.T) {
	testerFilter := combinePathFilters(profileWriteFilter(map[string]string{"BUCKLEY_WORKER_PROFILE": "tester"}))
	if err := testerFilter("pkg/foo/bar_test.go"); err != nil {
		t.Fatalf("tester should allow *_test.go: %v", err)
	}
	if err := testerFilter("pkg/foo/bar.go"); err == nil {
		t.Fatal("tester must reject production .go file")
	}

	docsFilter := combinePathFilters(profileWriteFilter(map[string]string{"BUCKLEY_WORKER_PROFILE": "docs"}))
	if err := docsFilter("docs/arch.md"); err != nil {
		t.Fatalf("docs should allow docs/*.md: %v", err)
	}
	if err := docsFilter("pkg/foo/bar.go"); err == nil {
		t.Fatal("docs must reject .go file")
	}

	plannerFilter := combinePathFilters(profileWriteFilter(map[string]string{"BUCKLEY_WORKER_PROFILE": "planner"}))
	if err := plannerFilter("waves/next.eus"); err != nil {
		t.Fatalf("planner should allow *.eus: %v", err)
	}
	if err := plannerFilter("pkg/foo/bar.go"); err == nil {
		t.Fatal("planner must reject .go file")
	}

	reconFilter := combinePathFilters(profileWriteFilter(map[string]string{"BUCKLEY_WORKER_PROFILE": "recon"}))
	if err := reconFilter("pkg/foo/bar.go"); err == nil {
		t.Fatal("recon must reject all file writes")
	}
}

type blockingTrackerTool struct {
	name     string
	mu       sync.Mutex
	cur      int
	max      int
	start    chan string
	release  chan struct{}
	useBlock bool
}

func (tool *blockingTrackerTool) Name() string { return tool.name }
func (tool *blockingTrackerTool) Description() string {
	return tool.name
}
func (tool *blockingTrackerTool) Parameters() ParameterSchema {
	return ParameterSchema{Type: "object", Properties: map[string]PropertySchema{"idx": {Type: "number"}}}
}
func (tool *blockingTrackerTool) Execute(params map[string]any) (*Result, error) {
	tool.mu.Lock()
	tool.cur++
	if tool.cur > tool.max {
		tool.max = tool.cur
	}
	tool.mu.Unlock()
	if tool.useBlock && tool.start != nil {
		select {
		case tool.start <- tool.name:
		default:
		}
		<-tool.release
	} else {
		time.Sleep(20 * time.Millisecond)
	}
	tool.mu.Lock()
	tool.cur--
	tool.mu.Unlock()
	idx, _ := params["idx"].(float64)
	return &Result{Success: true, Data: map[string]any{"idx": int(idx)}}, nil
}
func (tool *blockingTrackerTool) maxConcurrent() int {
	tool.mu.Lock()
	defer tool.mu.Unlock()
	return tool.max
}

func TestInProcDispatch_ConcurrentReadonlyPreservesOrderAndSerialMutations(t *testing.T) {
	readTool := &blockingTrackerTool{name: "read_file"}
	writeTool := &blockingTrackerTool{name: "write_file"}
	adapter := inProcToolDispatcherAdapter{tools: map[string]inProcTool{"read_file": readTool, "write_file": writeTool}}
	mk := func(id, name string, idx int) model.ToolCall {
		return model.ToolCall{ID: id, Type: "function", Function: model.FunctionCall{Name: name, Arguments: fmt.Sprintf(`{"idx":%d}`, idx)}}
	}
	calls := []model.ToolCall{
		mk("c0", "read_file", 0), mk("c1", "read_file", 1), mk("c2", "read_file", 2),
		mk("c3", "write_file", 3), mk("c4", "write_file", 4),
		mk("c5", "read_file", 5), mk("c6", "read_file", 6),
	}
	outcomes, err := adapter.Dispatch(context.Background(), calls)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != len(calls) {
		t.Fatalf("outcomes = %d, want %d", len(outcomes), len(calls))
	}
	for i, out := range outcomes {
		if !out.Success || !strings.Contains(out.Content, fmt.Sprintf("%d", i)) {
			t.Fatalf("outcome %d out of order/not success: %+v", i, out)
		}
	}
	if got := readTool.maxConcurrent(); got < 2 {
		t.Fatalf("readonly max concurrent = %d, want >=2", got)
	}
	if got := writeTool.maxConcurrent(); got != 1 {
		t.Fatalf("mutating max concurrent = %d, want 1 (serial)", got)
	}
}

func TestStripStaleInProcReasoning(t *testing.T) {
	mkMsgs := func() []model.Message {
		return []model.Message{
			{Role: "user", Content: "task"},
			{Role: "assistant", Content: "first", Reasoning: "r1", ReasoningDetails: []model.ReasoningDetail{{Text: "r1"}}, ToolCalls: []model.ToolCall{{ID: "t1"}}},
			{Role: "tool", Content: "out"},
			{Role: "assistant", Reasoning: "r2", ReasoningDetails: []model.ReasoningDetail{{Text: "r2"}}},
			{Role: "assistant", Content: "last", Reasoning: "r3", ReasoningDetails: []model.ReasoningDetail{{Text: "r3"}}, ToolCalls: []model.ToolCall{{ID: "t3"}}},
		}
	}
	for _, pid := range []string{"openrouter", "openai_compatible"} {
		msgs := mkMsgs()
		stripStaleInProcReasoning(msgs, pid)
		if msgs[1].Reasoning != "" || len(msgs[1].ReasoningDetails) != 0 {
			t.Fatalf("provider %q: stale assistant reasoning not stripped: %+v", pid, msgs[1])
		}
		if msgs[3].Reasoning != "r2" {
			t.Fatalf("provider %q: contentless/toolless assistant reasoning must be preserved: %+v", pid, msgs[3])
		}
		if msgs[4].Reasoning != "r3" || len(msgs[4].ReasoningDetails) != 1 {
			t.Fatalf("provider %q: last assistant reasoning must be preserved: %+v", pid, msgs[4])
		}
	}
	for _, pid := range []string{"openai", "openai/responses", "anthropic", "google", "Anthropic", "google-vertex"} {
		m := mkMsgs()
		stripStaleInProcReasoning(m, pid)
		if m[1].Reasoning != "r1" || len(m[1].ReasoningDetails) != 1 {
			t.Fatalf("provider %q must be untouched, got %+v", pid, m[1])
		}
	}
	t.Run("openrouter_preserves_opaque_reasoning_details", func(t *testing.T) {
		sig := "sig-abc"
		msgs := []model.Message{
			{Role: "user", Content: "task"},
			{Role: "assistant", Content: "plain", Reasoning: "plain-r", ReasoningDetails: []model.ReasoningDetail{{Text: "plain-r"}}, ToolCalls: []model.ToolCall{{ID: "t1"}}},
			{Role: "tool", Content: "out1"},
			{Role: "assistant", Content: "enc", ReasoningDetails: []model.ReasoningDetail{{Type: "reasoning.encrypted", Format: "openai-responses-v1", Data: `{"type":"reasoning"}`}}, ToolCalls: []model.ToolCall{{ID: "t2"}}},
			{Role: "tool", Content: "out2"},
			{Role: "assistant", Content: "sig", ReasoningDetails: []model.ReasoningDetail{{Type: "thinking", Signature: &sig}}, ToolCalls: []model.ToolCall{{ID: "t3"}}},
			{Role: "tool", Content: "out3"},
			{Role: "assistant", Content: "last", Reasoning: "last-r", ToolCalls: []model.ToolCall{{ID: "t4"}}},
		}
		stripStaleInProcReasoning(msgs, "openrouter")
		if msgs[1].Reasoning != "" || len(msgs[1].ReasoningDetails) != 0 {
			t.Fatalf("plain reasoning should be stripped: %+v", msgs[1])
		}
		if len(msgs[3].ReasoningDetails) != 1 || msgs[3].ReasoningDetails[0].Format != "openai-responses-v1" {
			t.Fatalf("encrypted openai-responses-v1 details must be preserved: %+v", msgs[3])
		}
		if len(msgs[5].ReasoningDetails) != 1 || msgs[5].ReasoningDetails[0].Signature == nil || *msgs[5].ReasoningDetails[0].Signature != "sig-abc" {
			t.Fatalf("signed reasoning details must be preserved: %+v", msgs[5])
		}
		if msgs[7].Reasoning != "last-r" {
			t.Fatalf("last assistant reasoning must be preserved: %+v", msgs[7])
		}
	})
}

func TestDiffCheckpointFolder_ForceFoldAndResetRepeatWindow(t *testing.T) {
	conv := conversation.New("force-fold")
	conv.AddSystemMessage("sys")
	conv.AddUserMessage("task")
	base := len(conv.Messages)
	conv.AddUserMessage("noise 1")
	conv.AddUserMessage("noise 2")
	folder := &diffCheckpointFolder{foldEveryToolCalls: 1000}
	folder.RecordToolOutcome("run_verification", agentloop.ToolOutcome{Content: "FAIL x", Error: "FAIL x"})
	if !folder.ForceFold(conv, nil, base, "Stalled on primary model; escalated mid-run to fallback model fb") {
		t.Fatal("ForceFold should fold regardless of thresholds")
	}
	if len(conv.Messages) != base+1 {
		t.Fatalf("len = %d want %d", len(conv.Messages), base+1)
	}
	if conv.Messages[0].Content != "sys" || conv.Messages[1].Content != "task" {
		t.Fatalf("prefix mutated: %+v", conv.Messages[:base])
	}
	chk, _ := conv.Messages[base].Content.(string)
	for _, want := range []string{"[DIFF CHECKPOINT #1]", "Stalled on primary model; escalated", "FAIL x"} {
		if !strings.Contains(chk, want) {
			t.Fatalf("checkpoint missing %q:\n%s", want, chk)
		}
	}
	emptyConv := conversation.New("empty")
	emptyConv.AddSystemMessage("sys")
	emptyConv.AddUserMessage("task")
	if folder.ForceFold(emptyConv, nil, base, "again") {
		t.Fatal("ForceFold with nothing past prefix should return false")
	}
	gov := agentloop.New(agentloop.DefaultConfig())
	for i := 0; i < 5; i++ {
		_ = gov.Observe("read_file", `{"path":"a.go"}`, "same", true)
	}
	before := gov.RepetitionPressure()
	gov.ResetRepeatWindow()
	if before == 0 {
		t.Fatal("expected repetition pressure before reset")
	}
	if got := gov.RepetitionPressure(); got != 0 {
		t.Fatalf("RepetitionPressure after ResetRepeatWindow = %v, want 0", got)
	}
}

func TestInProcStallTracker_EscalationConditions(t *testing.T) {
	tr := &inProcStallTracker{}
	fail := agentloop.ToolOutcome{Success: false, VerificationObserved: true, VerificationPassed: false, Content: "FAIL", Error: "FAIL"}
	tr.RecordToolOutcome("run_verification", fail)
	if tr.ShouldEscalate(false) {
		t.Fatal("one failing verification should not escalate")
	}
	tr.RecordToolOutcome("run_verification", fail)
	if !tr.ShouldEscalate(true) {
		t.Fatal("two identical failing verifications should escalate even readonly")
	}
	tr2 := &inProcStallTracker{}
	for i := 0; i < 10; i++ {
		tr2.RecordTurn()
	}
	if tr2.ShouldEscalate(false) {
		t.Fatal("10 turns without mutation should not escalate (read-heavy inspection allowance)")
	}
	for i := 10; i < 19; i++ {
		tr2.RecordTurn()
	}
	if tr2.ShouldEscalate(false) {
		t.Fatal("19 turns without mutation should not escalate")
	}
	tr2.RecordTurn()
	if !tr2.ShouldEscalate(false) {
		t.Fatal("20 turns without mutation should escalate for non-readonly")
	}
	if tr2.ShouldEscalate(true) {
		t.Fatal("readonly profile must not escalate on turn-count alone")
	}
}

func TestSwarmInProc_MidRunStallEscalatesToFallback(t *testing.T) {
	workDir := t.TempDir()
	for i := 0; i < 16; i++ {
		if err := os.WriteFile(filepath.Join(workDir, fmt.Sprintf("f%d.txt", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sawFallback := false
	runner := &buckleySubagentRunner{
		workDir:       workDir,
		executionMode: executionModeInProc,
		modelCallerFactory: func(_ string) agentloop.ModelCaller {
			return &scriptedInProcCaller{onCall: func(_ context.Context, callIdx int, req model.ChatRequest) (*model.ChatResponse, error) {
				if req.Model == "mock/fallback" {
					sawFallback = true
					return inProcFinalResponse("escalated ok", 10, 5), nil
				}
				return inProcToolCallResponse(fmt.Sprintf("tc%d", callIdx), "read_file", map[string]any{"path": fmt.Sprintf("f%d.txt", callIdx%16)}, "tool_calls", 10, 5), nil
			}}
		},
	}
	req := subagent.Request{
		ID:              "run-stall-1",
		ParentSessionID: "sess-1",
		Model:           "mock/primary",
		Task:            "Read files",
		AllowedTools:    []string{"read_file"},
		Budget:          agentcoord.Budget{MaxModelRequests: 30, MaxToolCalls: 30},
	}
	out, err := runner.runInProcess(context.Background(), req, subagent.ChildContractFromRequest(req), workDir, nil, nil, nil, nil, map[string]string{"BUCKLEY_FALLBACK_MODEL": "mock/fallback"}, nil, nil)
	if out.SpoolPath != "" {
		_ = os.Remove(out.SpoolPath)
	}
	if err != nil {
		t.Fatalf("runInProcess stall err: %v", err)
	}
	if !sawFallback {
		t.Fatal("expected a request on fallback model after stall")
	}
}

func TestInProcSpawnWorkerWiring(t *testing.T) {
	if !inProcSupportedTools["spawn_worker"] {
		t.Fatal("spawn_worker must be in inProcSupportedTools")
	}
	if !shouldRunInProcess(executionModeAuto, subagent.Request{AllowedTools: []string{"spawn_worker"}}, "") {
		t.Fatal("spawn_worker-only request should run in process")
	}
	tool := instantiateInProcTool("spawn_worker")
	if tool == nil || tool.Name() != "spawn_worker" {
		t.Fatalf("instantiateInProcTool(spawn_worker) = %v", tool)
	}
	called := false
	batch := &swarmOverlayBatch{addWorkersFn: func(req SwarmAddRequest) (SwarmControlActionResult, error) {
		called = true
		return SwarmControlActionResult{Success: true}, nil
	}}
	tools, _, cleanup, err := buildInProcTools(t.TempDir(), nil, nil, subagent.Request{AllowedTools: []string{"spawn_worker"}}, batch, map[string]string{"BUCKLEY_WORKER_ID": "parent-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	st, ok := tools["spawn_worker"].(*spawnWorkerTool)
	if !ok {
		t.Fatalf("tools[spawn_worker] type %T", tools["spawn_worker"])
	}
	if st.DirectWorkerID != "parent-1" {
		t.Fatalf("DirectWorkerID = %q, want parent-1", st.DirectWorkerID)
	}
	if st.DirectAddWorkersFn == nil {
		t.Fatal("DirectAddWorkersFn must be wired from batch.addWorkersFn")
	}
	if _, err := st.DirectAddWorkersFn(SwarmAddRequest{}); err != nil || !called {
		t.Fatalf("DirectAddWorkersFn err=%v called=%v", err, called)
	}
}

type fakeGateVerifyTool struct {
	onExec func(ctx context.Context) (*Result, error)
}

func (f *fakeGateVerifyTool) Name() string                { return "run_verification" }
func (f *fakeGateVerifyTool) Description() string         { return "fake verify" }
func (f *fakeGateVerifyTool) Parameters() ParameterSchema { return ParameterSchema{Type: "object"} }
func (f *fakeGateVerifyTool) Execute(map[string]any) (*Result, error) {
	return f.onExec(context.Background())
}
func (f *fakeGateVerifyTool) ExecuteWithContext(ctx context.Context, _ map[string]any) (*Result, error) {
	return f.onExec(ctx)
}

func TestInProcVerifySemaphoreLimitsConcurrentVerifications(t *testing.T) {
	var active atomic.Int32
	var maxSeen atomic.Int32
	gate := make(chan struct{})
	twoEntered := make(chan struct{})
	var once sync.Once

	adapter := inProcToolDispatcherAdapter{
		tools: map[string]inProcTool{
			"run_verification": &fakeGateVerifyTool{
				onExec: func(ctx context.Context) (*Result, error) {
					cur := active.Add(1)
					for {
						prev := maxSeen.Load()
						if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
							break
						}
					}
					if cur == 2 {
						once.Do(func() { close(twoEntered) })
					}
					defer active.Add(-1)
					select {
					case <-gate:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					return &Result{Success: true, Data: map[string]any{"ok": true}}, nil
				},
			},
		},
		verifySem: make(chan struct{}, 2),
	}

	var wg sync.WaitGroup
	results := make([][]agentloop.ToolOutcome, 4)
	call := []model.ToolCall{{ID: "v1", Function: model.FunctionCall{Name: "run_verification", Arguments: `{}`}}}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := adapter.Dispatch(context.Background(), call)
			if err != nil {
				t.Errorf("dispatch %d err: %v", idx, err)
				return
			}
			results[idx] = res
		}(i)
	}

	select {
	case <-twoEntered:
	case <-time.After(2 * time.Second):
		close(gate)
		t.Fatal("expected 2 concurrent verifications to enter semaphore")
	}
	time.Sleep(30 * time.Millisecond)
	if got := maxSeen.Load(); got != 2 {
		close(gate)
		t.Fatalf("max concurrent active verifications = %d, want 2", got)
	}
	close(gate)
	wg.Wait()

	for i, res := range results {
		if len(res) != 1 || !res[0].Success {
			t.Fatalf("worker %d verify result = %+v, want success", i, res)
		}
	}

	// Verify canceled context does not deadlock when semaphore is full.
	fullSem := make(chan struct{}, 1)
	fullSem <- struct{}{}
	canceledAdapter := inProcToolDispatcherAdapter{
		tools:     adapter.tools,
		verifySem: fullSem,
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	cRes, err := canceledAdapter.Dispatch(cctx, call)
	if err != nil || len(cRes) != 1 || cRes[0].Success || !strings.Contains(cRes[0].Error, "canceled") {
		t.Fatalf("canceled wait outcome = %+v err=%v", cRes, err)
	}
}

func TestComputeVerifyChildGOMAXPROCS(t *testing.T) {
	cases := []struct {
		verifyConcurrency int
		hostCPUs          int
		want              int
	}{
		{0, 20, 0},
		{1, 20, 0},
		{2, 20, 10},
		{4, 20, 5},
		{64, 20, 1},
		{3, 6, 2},
		{4, 0, 0},
	}
	for _, tc := range cases {
		if got := computeVerifyChildGOMAXPROCS(tc.verifyConcurrency, tc.hostCPUs); got != tc.want {
			t.Errorf("computeVerifyChildGOMAXPROCS(%d, %d) = %d, want %d", tc.verifyConcurrency, tc.hostCPUs, got, tc.want)
		}
	}
}

func TestInProcBatchVerifyMode_OmitsVerificationToolAndResolvesCombined(t *testing.T) {
	tools, defs, cleanup, err := buildInProcTools(
		t.TempDir(),
		nil,
		nil,
		subagent.Request{
			AllowedTools:        []string{"read_file", "edit_file", "run_verification"},
			VerificationCommand: "go test ./pkg/alpha",
		},
		nil,
		map[string]string{"BUCKLEY_VERIFY_MODE": "batch"},
	)
	if err != nil {
		t.Fatalf("buildInProcTools: %v", err)
	}
	defer cleanup()
	if _, hasVerify := tools["run_verification"]; hasVerify {
		t.Fatal("batch verify_mode must omit run_verification tool")
	}
	for _, def := range defs {
		if fn, _ := def["function"].(map[string]any); fn["name"] == "run_verification" {
			t.Fatal("batch verify_mode must omit run_verification tool definition")
		}
	}

	var nilBatch *swarmOverlayBatch
	if got := nilBatch.resolvedCombinedVerifyCommand(""); got != "" {
		t.Fatalf("nil batch resolvedCombinedVerifyCommand = %q, want empty", got)
	}

	batch := &swarmOverlayBatch{}
	if got := batch.resolvedCombinedVerifyCommand(""); got != "" {
		t.Fatalf("unused batch resolvedCombinedVerifyCommand = %q, want empty", got)
	}
	batch.recordBatchVerifyCommand("go test ./pkg/alpha")
	if got := batch.resolvedCombinedVerifyCommand(""); got != "go test ./pkg/alpha" {
		t.Fatalf("single command batch = %q, want go test ./pkg/alpha", got)
	}
	batch.recordBatchVerifyCommand("go test ./pkg/beta")
	if got := batch.resolvedCombinedVerifyCommand(""); got != "auto" {
		t.Fatalf("multi command batch = %q, want auto", got)
	}
	if got := batch.resolvedCombinedVerifyCommand("go test ./..."); got != "go test ./..." {
		t.Fatalf("explicit default = %q, want go test ./...", got)
	}
}

func TestWorkerBuildPackageConflicts_GoAndRustCrates(t *testing.T) {
	goWorker := swarmWorker{resources: []string{"pkg/a/a.go::decl:Foo", "pkg/a/b.go"}}
	pkgs, ver := workerBuildPackageConflicts(goWorker, false)
	if !ver || len(pkgs) != 1 || pkgs[0] != "pkg/a" {
		t.Fatalf("go conflicts = (%v, %v), want ([pkg/a], true)", pkgs, ver)
	}

	rustA := swarmWorker{resources: []string{"crates/core/src/lib.rs"}}
	rustB := swarmWorker{resources: []string{"crates/core/tests/smoke.rs"}}
	rustOther := swarmWorker{resources: []string{"crates/cli/src/main.rs"}}
	pA, _ := workerBuildPackageConflicts(rustA, false)
	pB, _ := workerBuildPackageConflicts(rustB, false)
	pO, _ := workerBuildPackageConflicts(rustOther, false)
	if len(pA) != 1 || len(pB) != 1 || pA[0] != "cargo:crates/core" || pB[0] != "cargo:crates/core" {
		t.Fatalf("rust same crate conflicts = %v vs %v, want [cargo:crates/core]", pA, pB)
	}
	if len(pO) != 1 || pO[0] != "cargo:crates/cli" {
		t.Fatalf("rust other crate = %v, want [cargo:crates/cli]", pO)
	}

	recon := swarmWorker{allowedTools: []string{"read_file"}, resources: []string{"crates/core/src/lib.rs"}}
	if pR, verR := workerBuildPackageConflicts(recon, false); len(pR) != 0 || verR {
		t.Fatalf("read-only recon conflicts = (%v, %v), want empty/false", pR, verR)
	}
}

func TestSwarmOverlayBatch_CargoTargetPoolReusesSlotsAndCleansUp(t *testing.T) {
	t.Setenv("CARGO_TARGET_DIR", "")
	batch := &swarmOverlayBatch{cargoTargetPool: make(chan string, 1)}

	tools1, _, cleanup1, err := buildInProcTools(
		t.TempDir(),
		nil,
		nil,
		subagent.Request{AllowedTools: []string{"run_verification"}, VerificationCommand: "cargo test"},
		batch,
		nil,
	)
	if err != nil {
		t.Fatalf("buildInProcTools 1: %v", err)
	}
	vt1 := tools1["run_verification"].(*WorkspaceVerificationTool)
	cargoDir1 := vt1.env["CARGO_TARGET_DIR"]
	if !strings.Contains(cargoDir1, "buckley-cargo-target-") {
		t.Fatalf("CARGO_TARGET_DIR = %q, want buckley-cargo-target-*", cargoDir1)
	}
	cleanup1()

	tools2, _, cleanup2, err := buildInProcTools(
		t.TempDir(),
		nil,
		nil,
		subagent.Request{AllowedTools: []string{"run_verification"}, VerificationCommand: "cargo test"},
		batch,
		nil,
	)
	if err != nil {
		t.Fatalf("buildInProcTools 2: %v", err)
	}
	vt2 := tools2["run_verification"].(*WorkspaceVerificationTool)
	if vt2.env["CARGO_TARGET_DIR"] != cargoDir1 {
		t.Fatalf("second slot CARGO_TARGET_DIR = %q, want reused %q", vt2.env["CARGO_TARGET_DIR"], cargoDir1)
	}
	cleanup2()

	batch.cleanupVerifyTmpDirs()
	if _, serr := os.Stat(cargoDir1); !os.IsNotExist(serr) {
		t.Fatalf("expected cleanupVerifyTmpDirs to remove %q, stat err=%v", cargoDir1, serr)
	}
}

func TestInProcToolNames_ShareOnlyImmutableNames(t *testing.T) {
	t.Setenv("GOMAXPROCS", "6")
	t.Setenv("BUCKLEY_OVERLAY_BACKEND", "snapshot_dir")
	batch := &swarmOverlayBatch{verifyChildGOMAXPROCS: 2}
	t.Cleanup(batch.cleanupVerifyTmpDirs)
	request := subagent.Request{AllowedTools: []string{" read_file ", "edit_file", "read_file", ""}, VerificationCommand: "go test ."}
	var edits [2]*EditFileTool
	var verifies [2]*WorkspaceVerificationTool
	for i := range edits {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "file.go"), []byte("package main"), 0600); err != nil {
			t.Fatal(err)
		}
		sess, err := overlay.PrepareSession(dir, []string{"file.go"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sess.Close() })
		guard := newInProcScopeGuard(dir, []string{"file.go"}, sess)
		env := map[string]string{"WORKER": fmt.Sprint(i)}
		if i == 1 {
			env["GOMAXPROCS"] = "1"
		}
		tools, _, cleanup, err := buildInProcTools(dir, sess, guard, request, batch, env)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		edits[i] = tools["edit_file"].(*EditFileTool)
		verifies[i] = tools["run_verification"].(*WorkspaceVerificationTool)
		if edits[i].workDir != dir || edits[i].Guard != guard || edits[i].overlaySession != sess || len(tools) != 3 {
			t.Fatalf("worker %d got another worker's scope or tools", i)
		}
	}
	if len(batch.toolNameSets) != 1 || edits[0] == edits[1] || verifies[0] == verifies[1] {
		t.Fatal("cache shared instances or missed identical names")
	}
	for i, tool := range verifies {
		if tool.env["WORKER"] != fmt.Sprint(i) || tool.env["GOMAXPROCS"] != fmt.Sprint(2-i) {
			t.Fatalf("worker %d env=%v", i, tool.env)
		}
	}
	request.AllowedTools[0] = "run_verification"
	if got := strings.Join(batch.inProcToolNames(request, map[string]string{"BUCKLEY_VERIFY_MODE": "batch", "BUCKLEY_ON_SCOPE_FAULT": "escalate"}), ","); got != "edit_file,escalate,read_file" {
		t.Fatalf("batch escalation names = %s", got)
	}
	if batch.toolNameSets[0].allowed[0] != " read_file " {
		t.Fatal("cache key aliased caller input")
	}
	if got := batch.inProcToolNames(subagent.Request{AllowedTools: []string{}}, nil); len(got) != 0 {
		t.Fatalf("empty allowlist inherited tools %v", got)
	}
}

func TestDiffCheckpointFolder_ExactPromptAndEmptyChanges(t *testing.T) {
	for _, forced := range []bool{false, true} {
		f := &diffCheckpointFolder{turnWindow: 1}
		conv := conversation.New("test")
		conv.AddSystemMessage("prefix")
		conv.AddUserMessage("noise")
		f.RecordCoordinatorNote("note", "keep")
		if f.MaybeFold(conv, nil, 1) {
			t.Fatal("folded without changes or diagnostic")
		}
		reason, diag := "", ""
		if forced {
			reason = "forced by coordinator\n"
			if !f.ForceFold(conv, nil, 1, "  forced by coordinator  ") {
				t.Fatal("did not force fold")
			}
		} else {
			diag = "\nLatest failing check/diagnostic:\nfailed\n"
			f.lastFailureDiag = "failed"
			if !f.MaybeFold(conv, nil, 1) {
				t.Fatal("did not fold diagnostic")
			}
		}
		want := "[DIFF CHECKPOINT #1]\nPrevious intermediate tool chatter was folded. The system prompt and original task above remain authoritative.\n" + reason + "\nCurrent overlay changes: (none yet)\n" + diag + "\nCoordinator updates / granted scope:\n- note: keep\n\nContinue cleanly from this checkpoint toward completing and verifying the task."
		if len(conv.Messages) != 2 || conv.Messages[0].Content != "prefix" || conv.Messages[1].Content != want {
			t.Fatalf("forced=%v prompt=%+v", forced, conv.Messages)
		}
	}
}

func TestSwarmHandoff_SnapshotAndByteLimits(t *testing.T) {
	rec := swarmRecord{State: "completed", Answer: " first\nsecond  ", CommitSHA: "1234567890", Overlay: &overlay.OverlayReceipt{PromotedFiles: []string{"a.go", "b.go"}}}
	h := snapshotHandoff(&swarmWorker{id: "scout", role: "reader"}, &rec)
	rec.Overlay.PromotedFiles[0] = "other.go"
	got := buildUpstreamHandoffBlock([]swarmHandoff{h, {index: 7, state: "done", summary: "fallback"}})
	want := "## Upstream Worker Handoffs\n- **scout** (reader, completed) — changed: a.go, b.go [commit 12345678]\n  first\n  second\n- **#7** (worker, done)\n  fallback"
	if got != want || buildUpstreamHandoffBlock(nil) != "" {
		t.Fatalf("handoff=%q", got)
	}
	body := strings.Repeat("x", maxUpstreamHandoffPerWorker)
	h.answer = body + "extra"
	got = buildUpstreamHandoffBlock([]swarmHandoff{h, h, h})
	if strings.Count(got, body+"... [truncated]") != 2 || strings.Count(got, "**scout**") != 2 || !strings.HasSuffix(got, "- ... [remaining handoffs truncated]") || len(got) > maxUpstreamHandoffBytes {
		t.Fatalf("invalid handoff truncation (%d bytes)", len(got))
	}
}
