package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/overlay"
)

func TestMergeGoTestTrainCmds_UnionPackagesAndRunPatterns(t *testing.T) {
	cases := []struct {
		name     string
		inputs   []string
		wantOK   bool
		wantSub  []string
		wantDrop []string
	}{
		{
			name:   "same_pkg_distinct_run_patterns",
			inputs: []string{"go test ./pkg/a -run '^(TestAlpha)$'", "go test ./pkg/a -run '^(TestBeta)$'"},
			wantOK: true,
			wantSub: []string{
				"go test ./pkg/a -run '^(?:",
				"TestAlpha",
				"TestBeta",
			},
		},
		{
			name:   "distinct_packages_with_same_flags",
			inputs: []string{"go test -race ./pkg/b", "go test ./pkg/a -race"},
			wantOK: true,
			wantSub: []string{
				"go test ./pkg/a ./pkg/b -race",
			},
		},
		{
			name:   "mixed_run_and_full_pkg_drops_run",
			inputs: []string{"go test ./pkg/a -run '^(TestAlpha)$'", "go test ./pkg/b"},
			wantOK: true,
			wantSub: []string{
				"go test ./pkg/a ./pkg/b",
			},
			wantDrop: []string{"-run"},
		},
		{
			name:   "incompatible_flags_rejected",
			inputs: []string{"go test -race ./pkg/a", "go test ./pkg/b"},
			wantOK: false,
		},
		{
			name:   "shell_metacharacters_rejected",
			inputs: []string{"go test ./pkg/a; rm -rf /", "go test ./pkg/b"},
			wantOK: false,
		},
		{
			name:   "non_go_test_rejected",
			inputs: []string{"golangci-lint run ./pkg/a", "go test ./pkg/b"},
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed := make([]goTestTrainCmd, 0, len(tc.inputs))
			parseOK := true
			for _, raw := range tc.inputs {
				c, ok := parseGoTestTrainCmd(raw)
				if !ok {
					parseOK = false
					break
				}
				parsed = append(parsed, c)
			}
			var merged string
			var mergeOK bool
			if parseOK {
				merged, mergeOK = mergeGoTestTrainCmds(parsed)
			}
			if mergeOK != tc.wantOK {
				t.Fatalf("ok = %v, want %v (merged=%q)", mergeOK, tc.wantOK, merged)
			}
			for _, want := range tc.wantSub {
				if !strings.Contains(merged, want) {
					t.Errorf("merged %q missing %q", merged, want)
				}
			}
			for _, drop := range tc.wantDrop {
				if strings.Contains(merged, drop) {
					t.Errorf("merged %q unexpectedly contains %q", merged, drop)
				}
			}
		})
	}
}

func TestSwarmVerifyTrain_CoalescesConcurrentWorkersIntoOneRun(t *testing.T) {
	var calls atomic.Int32
	var seenCmd string
	var seenPaths []string

	train := newSwarmVerifyTrain(t.TempDir(), "", make(chan struct{}, 2), 4)
	train.window = 25 * time.Millisecond
	train.execCombined = func(_ context.Context, cmdStr string, changes []overlay.FileChange) (string, int, error) {
		calls.Add(1)
		seenCmd = cmdStr
		for _, ch := range changes {
			seenPaths = append(seenPaths, ch.RelPath)
		}
		return "ok", 0, nil
	}

	workers := []struct {
		cmd  string
		path string
	}{
		{"go test ./pkg/a -run '^(TestA)$'", "pkg/a/a.go"},
		{"go test ./pkg/b -run '^(TestB)$'", "pkg/b/b.go"},
		{"go test ./pkg/c -run '^(TestC)$'", "pkg/c/c.go"},
	}

	var wg sync.WaitGroup
	for _, w := range workers {
		wg.Add(1)
		go func(cmd, path string) {
			defer wg.Done()
			outcome, rode := train.Submit(context.Background(), cmd, []overlay.FileChange{{RelPath: path, After: []byte("package p\n")}})
			if !rode {
				t.Errorf("worker %s expected rode=true", path)
				return
			}
			if !outcome.Success || !outcome.VerificationObserved || !outcome.VerificationPassed {
				t.Errorf("worker %s unexpected outcome: %+v", path, outcome)
			}
		}(w.cmd, w.path)
	}
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("execCombined calls = %d, want 1", calls.Load())
	}
	for _, want := range []string{"./pkg/a", "./pkg/b", "./pkg/c", "TestA", "TestB", "TestC"} {
		if !strings.Contains(seenCmd, want) {
			t.Errorf("combined cmd %q missing %q", seenCmd, want)
		}
	}
	if len(seenPaths) != 3 {
		t.Errorf("combined paths len = %d, want 3 (%v)", len(seenPaths), seenPaths)
	}
	stats := train.Stats()
	if stats["coalesced_runs"] != 1 || stats["coalesced_workers"] != 3 || stats["fallback_runs"] != 0 {
		t.Errorf("train.Stats() = %+v, want coalesced_runs=1 coalesced_workers=3 fallback_runs=0", stats)
	}
}

func TestSwarmVerifyTrain_FailedCombinedFallsBackToSolo(t *testing.T) {
	var calls atomic.Int32
	train := newSwarmVerifyTrain(t.TempDir(), "", nil, 0)
	train.window = 20 * time.Millisecond
	train.execCombined = func(_ context.Context, _ string, _ []overlay.FileChange) (string, int, error) {
		calls.Add(1)
		return "FAIL", 1, errors.New("exit status 1")
	}

	var wg sync.WaitGroup
	for _, path := range []string{"pkg/a/a.go", "pkg/b/b.go"} {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			_, rode := train.Submit(context.Background(), "go test ./pkg/a", []overlay.FileChange{{RelPath: p, After: []byte("package a\n")}})
			if rode {
				t.Errorf("expected rode=false on combined failure for %s", p)
			}
		}(path)
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("execCombined calls = %d, want 1", calls.Load())
	}
	stats := train.Stats()
	if stats["fallback_runs"] != 1 || stats["coalesced_runs"] != 0 {
		t.Fatalf("train.Stats() = %+v, want fallback_runs=1 coalesced_runs=0", stats)
	}
}

func TestSwarmVerifyTrain_OverlappingFilesAndSoloFallback(t *testing.T) {
	var calls atomic.Int32
	train := newSwarmVerifyTrain(t.TempDir(), "", nil, 0)
	train.window = 20 * time.Millisecond
	train.execCombined = func(_ context.Context, _ string, changes []overlay.FileChange) (string, int, error) {
		calls.Add(1)
		if len(changes) != 2 {
			t.Errorf("expected 2 non-overlapping changes, got %d", len(changes))
		}
		return "ok", 0, nil
	}

	// Solo worker must fall back directly without invoking execCombined.
	if _, rode := train.Submit(context.Background(), "go test ./pkg/a", []overlay.FileChange{{RelPath: "pkg/a/a.go"}}); rode {
		t.Fatal("solo worker expected rode=false")
	}
	if calls.Load() != 0 {
		t.Fatalf("solo worker unexpectedly invoked execCombined %d times", calls.Load())
	}

	// Overlapping worker on shared.go should fall back while disjoint pair rides together.
	var rodeCount atomic.Int32
	var soloCount atomic.Int32
	var wg sync.WaitGroup
	tickets := []struct {
		cmd  string
		path string
	}{
		{"go test ./pkg/a", "shared.go"},
		{"go test ./pkg/a", "shared.go"},
		{"go test ./pkg/b", "unique.go"},
	}
	for _, tk := range tickets {
		wg.Add(1)
		go func(cmd, p string) {
			defer wg.Done()
			_, rode := train.Submit(context.Background(), cmd, []overlay.FileChange{{RelPath: p}})
			if rode {
				rodeCount.Add(1)
			} else {
				soloCount.Add(1)
			}
		}(tk.cmd, tk.path)
	}
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("execCombined calls = %d, want 1", calls.Load())
	}
	if rodeCount.Load() != 2 || soloCount.Load() != 1 {
		t.Fatalf("rode=%d solo=%d, want 2 rode and 1 solo fallback", rodeCount.Load(), soloCount.Load())
	}
}

func TestSwarmVerifyTrain_InProcDispatcherIntegration(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/train\n\ngo 1.22\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "a"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "b"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "a", "a.go"), []byte("package a\nfunc A() int { return 1 }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "b", "b.go"), []byte("package b\nfunc B() int { return 1 }\n"), 0o644)

	var trainCalls atomic.Int32
	train := newSwarmVerifyTrain(dir, "", nil, 0)
	train.window = 25 * time.Millisecond
	train.execCombined = func(_ context.Context, _ string, _ []overlay.FileChange) (string, int, error) {
		trainCalls.Add(1)
		return "PASS", 0, nil
	}

	s1, err := overlay.PrepareSession(dir, []string{"pkg/a/a.go"})
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	s2, err := overlay.PrepareSession(dir, []string{"pkg/b/b.go"})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	// Write changed content inside each overlay session so Changes() returns non-empty.
	p1, _, _ := s1.ResolveHostPath("pkg/a/a.go")
	_ = os.WriteFile(p1, []byte("package a\nfunc A() int { return 2 }\n"), 0o644)
	p2, _, _ := s2.ResolveHostPath("pkg/b/b.go")
	_ = os.WriteFile(p2, []byte("package b\nfunc B() int { return 2 }\n"), 0o644)

	var fallbackCalls atomic.Int32
	fakeTool := &fakeGateVerifyTool{
		onExec: func(_ context.Context) (*Result, error) {
			fallbackCalls.Add(1)
			return &Result{Success: true}, nil
		},
	}

	args1, _ := json.Marshal(map[string]any{"command": "go test ./pkg/a"})
	args2, _ := json.Marshal(map[string]any{"command": "go test ./pkg/b"})

	var wg sync.WaitGroup
	for _, item := range []struct {
		sess *overlay.Session
		args string
	}{
		{s1, string(args1)},
		{s2, string(args2)},
	} {
		wg.Add(1)
		go func(sess *overlay.Session, rawArgs string) {
			defer wg.Done()
			adapter := inProcToolDispatcherAdapter{
				tools:       map[string]inProcTool{"run_verification": fakeTool},
				sess:        sess,
				verifyTrain: train,
			}
			outcomes, derr := adapter.Dispatch(context.Background(), []model.ToolCall{{
				ID:       "v1",
				Function: model.FunctionCall{Name: "run_verification", Arguments: rawArgs},
			}})
			if derr != nil || len(outcomes) != 1 || !outcomes[0].VerificationPassed {
				t.Errorf("Dispatch outcomes=%+v err=%v", outcomes, derr)
			}
		}(item.sess, item.args)
	}
	wg.Wait()

	if trainCalls.Load() != 1 || fallbackCalls.Load() != 0 {
		t.Fatalf("trainCalls=%d fallbackCalls=%d, want 1 train and 0 solo fallbacks", trainCalls.Load(), fallbackCalls.Load())
	}
}

func TestSwarmVerifyTrain_RealOverlayCoalescesEndToEnd(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/realtrain\n\ngo 1.22\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "a"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "b"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "a", "a.go"), []byte("package a\nfunc ValA() int { return 1 }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "a", "a_test.go"), []byte("package a\nimport \"testing\"\nfunc TestValA(t *testing.T) { if ValA() != 2 { t.Fatal(\"want 2\") } }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "b", "b.go"), []byte("package b\nfunc ValB() int { return 1 }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "b", "b_test.go"), []byte("package b\nimport \"testing\"\nfunc TestValB(t *testing.T) { if ValB() != 3 { t.Fatal(\"want 3\") } }\n"), 0o644)

	train := newSwarmVerifyTrain(dir, "", make(chan struct{}, 1), 2)
	train.window = 25 * time.Millisecond

	var wg sync.WaitGroup
	for _, item := range []struct {
		cmd  string
		path string
		body string
	}{
		{"go test ./pkg/a -run '^(TestValA)$'", "pkg/a/a.go", "package a\nfunc ValA() int { return 2 }\n"},
		{"go test ./pkg/b -run '^(TestValB)$'", "pkg/b/b.go", "package b\nfunc ValB() int { return 3 }\n"},
	} {
		wg.Add(1)
		go func(cmd, path, body string) {
			defer wg.Done()
			outcome, rode := train.Submit(context.Background(), cmd, []overlay.FileChange{{
				RelPath:    path,
				Base:       []byte("package p\n"),
				BaseExists: true,
				BaseMode:   0o644,
				After:      []byte(body),
				AfterMode:  0o644,
			}})
			if !rode || !outcome.Success || !outcome.VerificationPassed {
				t.Errorf("%s expected real overlay coalesced pass, got rode=%v outcome=%+v", path, rode, outcome)
			}
		}(item.cmd, item.path, item.body)
	}
	wg.Wait()
}

func TestInjectCombinedGoTestParallelism(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		p    int
		want string
	}{
		{"adds_p", "go test ./pkg/a ./pkg/b", 2, "go test -p 2 ./pkg/a ./pkg/b"},
		{"keeps_existing_space_p", "go test -p 4 ./pkg/a", 2, "go test -p 4 ./pkg/a"},
		{"keeps_existing_eq_p", "go test -p=1 ./pkg/a", 2, "go test -p=1 ./pkg/a"},
		{"ignores_non_go_test", "cargo test", 2, "cargo test"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := injectCombinedGoTestParallelism(tc.cmd, tc.p); got != tc.want {
				t.Errorf("injectCombinedGoTestParallelism(%q, %d) = %q, want %q", tc.cmd, tc.p, got, tc.want)
			}
		})
	}
}

func TestSwarmVerifyTrain_BucketsScopedRunSeparatelyFromFullPkg(t *testing.T) {
	var mu sync.Mutex
	var cmds []string

	train := newSwarmVerifyTrain(t.TempDir(), "", make(chan struct{}, 2), 4)
	train.window = 40 * time.Millisecond
	train.execCombined = func(_ context.Context, cmdStr string, _ []overlay.FileChange) (string, int, error) {
		mu.Lock()
		cmds = append(cmds, cmdStr)
		mu.Unlock()
		return "ok\n", 0, nil
	}

	tickets := []struct {
		cmd  string
		path string
	}{
		{"go test ./pkg/a -run '^TestAlpha$'", "pkg/a/a_test.go"},
		{"go test ./pkg/b -run '^TestBeta$'", "pkg/b/b_test.go"},
		{"go test ./pkg/c", "pkg/c/c_test.go"},
		{"go test ./pkg/d", "pkg/d/d_test.go"},
	}

	var wg sync.WaitGroup
	for _, tk := range tickets {
		wg.Add(1)
		go func(cmd, path string) {
			defer wg.Done()
			outcome, rode := train.Submit(context.Background(), cmd, []overlay.FileChange{{RelPath: path}})
			if !rode || !outcome.Success || !outcome.VerificationPassed {
				t.Errorf("%s: got rode=%v outcome=%+v, want coalesced pass", cmd, rode, outcome)
			}
		}(tk.cmd, tk.path)
	}
	wg.Wait()

	if len(cmds) != 2 {
		t.Fatalf("combined command count = %d (%v), want 2", len(cmds), cmds)
	}
	sawRun, sawFull := false, false
	for _, cmd := range cmds {
		if strings.Contains(cmd, "-run") && strings.Contains(cmd, "TestAlpha") && strings.Contains(cmd, "TestBeta") {
			sawRun = true
		} else if !strings.Contains(cmd, "-run") && strings.Contains(cmd, "./pkg/c") && strings.Contains(cmd, "./pkg/d") {
			sawFull = true
		}
	}
	if !sawRun || !sawFull {
		t.Fatalf("expected one scoped -run batch and one full-pkg batch, got %v", cmds)
	}
	stats := train.Stats()
	if stats["coalesced_runs"] != 2 || stats["coalesced_workers"] != 4 {
		t.Fatalf("stats = %+v, want coalesced_runs=2 coalesced_workers=4", stats)
	}
}

func TestSwarmVerifyTrain_PartialPassCreditsDisjointTestFailures(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/mod\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	train := newSwarmVerifyTrain(dir, "", make(chan struct{}, 2), 4)
	train.window = 40 * time.Millisecond
	train.execCombined = func(_ context.Context, _ string, _ []overlay.FileChange) (string, int, error) {
		return strings.Join([]string{
			"ok  \texample.com/mod/pkg/a\t0.01s",
			"--- FAIL: TestBroken (0.00s)",
			"FAIL\texample.com/mod/pkg/b\t0.02s",
			"ok  \texample.com/mod/pkg/c\t(cached)",
		}, "\n"), 1, errors.New("exit status 1")
	}

	type res struct {
		path string
		rode bool
		ok   bool
	}
	results := make(chan res, 3)
	for _, item := range []struct{ cmd, path string }{
		{"go test ./pkg/a", "pkg/a/a_test.go"},
		{"go test ./pkg/b", "pkg/b/b_test.go"},
		{"go test ./pkg/c", "pkg/c/c_test.go"},
	} {
		go func(cmd, path string) {
			outcome, rode := train.Submit(context.Background(), cmd, []overlay.FileChange{{RelPath: path}})
			results <- res{path: path, rode: rode, ok: outcome.Success && outcome.VerificationPassed}
		}(item.cmd, item.path)
	}

	got := make(map[string]res, 3)
	for range 3 {
		r := <-results
		got[r.path] = r
	}
	if !got["pkg/a/a_test.go"].rode || !got["pkg/a/a_test.go"].ok {
		t.Errorf("pkg/a should receive partial pass credit, got %+v", got["pkg/a/a_test.go"])
	}
	if !got["pkg/c/c_test.go"].rode || !got["pkg/c/c_test.go"].ok {
		t.Errorf("pkg/c should receive partial pass credit, got %+v", got["pkg/c/c_test.go"])
	}
	if got["pkg/b/b_test.go"].rode {
		t.Errorf("failing pkg/b must retry solo, got %+v", got["pkg/b/b_test.go"])
	}
	stats := train.Stats()
	if stats["coalesced_runs"] != 1 || stats["coalesced_workers"] != 2 || stats["fallback_runs"] != 1 {
		t.Fatalf("stats = %+v, want coalesced_runs=1 coalesced_workers=2 fallback_runs=1", stats)
	}
}

func TestSwarmVerifyTrain_PartialPassSoundnessGuardFallsBackOnProdCodeFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/mod\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	train := newSwarmVerifyTrain(dir, "", make(chan struct{}, 2), 4)
	train.window = 40 * time.Millisecond
	train.execCombined = func(_ context.Context, _ string, _ []overlay.FileChange) (string, int, error) {
		return strings.Join([]string{
			"ok  \texample.com/mod/pkg/a\t0.01s",
			"# example.com/mod/pkg/b",
			"pkg/b/b.go:3:1: syntax error",
			"FAIL\texample.com/mod/pkg/b [build failed]",
			"ok  \texample.com/mod/pkg/c\t0.01s",
		}, "\n"), 1, errors.New("exit status 1")
	}

	results := make(chan bool, 3)
	for _, item := range []struct{ cmd, path string }{
		{"go test ./pkg/a", "pkg/a/a_test.go"},
		{"go test ./pkg/b", "pkg/b/b.go"},
		{"go test ./pkg/c", "pkg/c/c_test.go"},
	} {
		go func(cmd, path string) {
			_, rode := train.Submit(context.Background(), cmd, []overlay.FileChange{{RelPath: path}})
			results <- rode
		}(item.cmd, item.path)
	}
	for range 3 {
		if rode := <-results; rode {
			t.Fatal("expected all workers to fall back solo when a failing worker modified non-test .go code")
		}
	}
	stats := train.Stats()
	if stats["coalesced_runs"] != 0 || stats["fallback_runs"] != 1 {
		t.Fatalf("stats = %+v, want coalesced_runs=0 fallback_runs=1", stats)
	}
}
