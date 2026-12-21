package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestSwarmCtlSubcommandDetectionAndPlan(t *testing.T) {
	for _, sub := range []string{"list", "status", "watch", "wait", "steer", "enrich", "redirect", "recall", "pause", "resume", "add", "abort", "plan"} {
		if !isSwarmControlSubcommand(sub) {
			t.Fatalf("expected %q to be recognized as swarm control subcommand", sub)
		}
	}
	if isSwarmControlSubcommand("--file") {
		t.Fatal("--file should not match swarm control subcommand")
	}

	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/cliplan\n\ngo 1.22\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "a"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "a", "a.go"), []byte("package a\nfunc F() int { return 1 }\n"), 0o644)

	origOut := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	err = runSwarmCtlPlan(dir, []string{"--targets", "pkg", "--goal", "cli test"})
	_ = w.Close()
	os.Stdout = origOut
	if err != nil {
		t.Fatalf("runSwarmCtlPlan: %v", err)
	}
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	_ = r.Close()

	compiled, cerr := pkgeusocia.CompileSwarm("plan.eus", buf.Bytes(), pkgeusocia.CompileOptions{CheckClaims: true})
	if cerr != nil {
		t.Fatalf("compile plan .eus output: %v\n%s", cerr, buf.String())
	}
	workers, _ := compiled.Params["workers"].([]any)
	if len(workers) != 1 || compiled.Params["action"] != "swarm" {
		t.Fatalf("unexpected compiled plan: %+v", compiled.Params)
	}
}

type cliCtrlMock struct {
	agentcoord.Coordinator
	seq     atomic.Int64
	mu      sync.Mutex
	started chan string
	finish  map[string]chan struct{}
}

func (m *cliCtrlMock) Spawn(_ context.Context, _ agentcoord.TaskSpec) (agentcoord.Run, error) {
	n := m.seq.Add(1)
	id := fmt.Sprintf("run-cli-%d", n)
	ch := make(chan struct{})
	m.mu.Lock()
	m.finish[id] = ch
	m.mu.Unlock()
	m.started <- id
	return agentcoord.Run{ID: id, State: agentcoord.RunRunning}, nil
}

func (m *cliCtrlMock) Wait(ctx context.Context, id string) (agentcoord.Run, error) {
	m.mu.Lock()
	ch := m.finish[id]
	m.mu.Unlock()
	select {
	case <-ch:
		ans := "done"
		return agentcoord.Run{ID: id, State: agentcoord.RunCompleted, Result: agentcoord.Result{Answer: &ans}}, nil
	case <-ctx.Done():
		return agentcoord.Run{ID: id, State: agentcoord.RunRunning}, ctx.Err()
	}
}

func (m *cliCtrlMock) Steer(_ context.Context, id, content string) (agentcoord.Message, error) {
	return agentcoord.Message{ID: "m1", RunID: id, Content: content}, nil
}

func (m *cliCtrlMock) Cancel(_ context.Context, id, reason string) (agentcoord.Run, error) {
	m.mu.Lock()
	ch := m.finish[id]
	m.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
	return agentcoord.Run{ID: id, State: agentcoord.RunCancelled, Result: agentcoord.Result{Error: reason}}, nil
}

func TestSwarmCtlLiveControlRoundTrip(t *testing.T) {
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())
	t.Setenv(builtin.DelegationDepthEnvVar, "0")

	dir := t.TempDir()
	coord := &cliCtrlMock{started: make(chan string, 4), finish: make(map[string]chan struct{})}
	st := &builtin.SubagentTool{}
	st.SetWorkDir(dir)
	st.SetCoordinator(coord)

	done := make(chan error, 1)
	go func() {
		_, err := st.ExecuteUserCommand(context.Background(), map[string]any{
			"action":   "swarm",
			"swarm_id": "cli_live",
			"workers": []any{
				map[string]any{"id": "w1", "model": "m1", "initial_task": "run cli"},
			},
		})
		done <- err
	}()

	var firstID string
	select {
	case firstID = <-coord.started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for worker start")
	}

	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
waitForSwarmDir:
	for {
		if _, err := builtin.ResolveSwarmDir(dir, "cli_live"); err == nil {
			break
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			break waitForSwarmDir
		}
	}

	if err := runSwarmCtlPause(dir, []string{"cli_live", "--reason", "inspect"}); err != nil {
		t.Fatalf("runSwarmCtlPause: %v", err)
	}
	if err := runSwarmCtlSteer(dir, []string{"cli_live", "--target", "w1", "--message", "keep going"}); err != nil {
		t.Fatalf("runSwarmCtlSteer: %v", err)
	}

	// Test `agent swarm add --file workers.eus`.
	soloAddEUS := filepath.Join(t.TempDir(), "solo_add.eus")
	if err := os.WriteFile(soloAddEUS, []byte(`
worker "w2" {
  model = "m1"
  initial_task = "added via eus"
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runSwarmCtlAdd(dir, []string{"cli_live", "--file", soloAddEUS}); err != nil {
		t.Fatalf("runSwarmCtlAdd(.eus): %v", err)
	}
	if err := runSwarmCtlResume(dir, []string{"cli_live"}); err != nil {
		t.Fatalf("runSwarmCtlResume: %v", err)
	}
	coord.mu.Lock()
	if ch := coord.finish[firstID]; ch != nil {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
	coord.mu.Unlock()

	var secondID string
	select {
	case secondID = <-coord.started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for added worker w2 start")
	}
	coord.mu.Lock()
	if ch := coord.finish[secondID]; ch != nil {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
	coord.mu.Unlock()
	if err := <-done; err != nil {
		t.Fatalf("swarm error: %v", err)
	}

	items, err := builtin.ListSwarms(dir, true)
	if err != nil || len(items) != 1 || items[0].SwarmID != "cli_live" {
		t.Fatalf("ListSwarms = %+v, %v", items, err)
	}
	if items[0].Workers != 2 {
		t.Fatalf("workers count = %d, want 2", items[0].Workers)
	}
	if !strings.EqualFold(items[0].State, "completed") {
		t.Fatalf("final state = %q, want completed", items[0].State)
	}
}

func TestSwarmCtlStatusAndDashboardDisplayCost(t *testing.T) {
	workDir := t.TempDir()
	swarmRoot := t.TempDir()
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", swarmRoot)

	swarmDir := filepath.Join(swarmRoot, "cost_snap_1")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	snapJSON := `{
  "swarm_id": "cost_snap_1",
  "work_dir": "` + filepath.ToSlash(workDir) + `",
  "state": "completed",
  "paused": false,
  "pid": 4321,
  "workers": [
    {
      "index": 0,
      "id": "w1",
      "state": "completed",
      "model": "m1",
      "attempts": 1,
      "usage": {"input_tokens": 100, "output_tokens": 20, "cost_usd": 0.0015, "cost_known": true}
    },
    {
      "index": 1,
      "id": "w2",
      "state": "completed",
      "model": "m2",
      "attempts": 2,
      "usage": {"input_tokens": 200, "output_tokens": 40, "cost_usd": 0.0027, "cost_known": true}
    }
  ],
  "usage": {"input_tokens": 300, "output_tokens": 60, "cost_usd": 0.0042, "cost_known": true},
  "cost": {
    "total_cost_usd": 0.0042,
    "cost_known": true,
    "cost_source": "provider",
    "workers": [
      {"index": 0, "id": "w1", "model": "m1", "cost_usd": 0.0015, "cost_known": true},
      {"index": 1, "id": "w2", "model": "m2", "cost_usd": 0.0027, "cost_known": true}
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(swarmDir, "state.json"), []byte(snapJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	captureStdout := func(fn func() error) string {
		t.Helper()
		orig := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		runErr := fn()
		_ = w.Close()
		os.Stdout = orig
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		_ = r.Close()
		if runErr != nil {
			t.Fatalf("command failed: %v", runErr)
		}
		return buf.String()
	}

	statusOut := captureStdout(func() error {
		return runSwarmCtlStatus(workDir, []string{"cost_snap_1"})
	})
	for _, want := range []string{"cost=$0.004200", "cost=$0.001500", "cost=$0.002700"} {
		if !strings.Contains(statusOut, want) {
			t.Fatalf("status output missing %q:\n%s", want, statusOut)
		}
	}

	dashOut := captureStdout(func() error {
		return runSwarmCtlDashboard(workDir, []string{"cost_snap_1"})
	})
	for _, want := range []string{"cost=$0.004200", "cost=$0.001500", "cost=$0.002700"} {
		if !strings.Contains(dashOut, want) {
			t.Fatalf("dashboard output missing %q:\n%s", want, dashOut)
		}
	}
}

func TestSwarmCtlListMarksDeadPIDAsStale(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix PID liveness check skipped on windows")
	}
	workDir := t.TempDir()
	swarmRoot := t.TempDir()
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", swarmRoot)

	swarmDir := filepath.Join(swarmRoot, "dead_pid_1")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	snapJSON := fmt.Sprintf(`{"swarm_id":"dead_pid_1","work_dir":%q,"state":"running","pid":2147483000,"workers":[]}`, filepath.ToSlash(workDir))
	if err := os.WriteFile(filepath.Join(swarmDir, "state.json"), []byte(snapJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := runSwarmCtlList(workDir, []string{"--json"})
	_ = w.Close()
	os.Stdout = orig
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	if runErr != nil {
		t.Fatalf("runSwarmCtlList: %v", runErr)
	}

	var items []builtin.SwarmSummary
	if err := json.Unmarshal(buf.Bytes(), &items); err != nil {
		t.Fatalf("unmarshal list JSON: %v\n%s", err, buf.String())
	}
	if len(items) != 1 || items[0].State != "stale" {
		t.Fatalf("expected state=stale for dead PID, got %+v", items)
	}
}

func TestSwarmPoller_DelaysAfterWorkAndCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var poll swarmPoller
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		for range 3 {
			time.Sleep(250 * time.Millisecond)
			start := time.Now()
			if err := poll.wait(ctx); err != nil {
				t.Fatal(err)
			}
			if got := time.Since(start); got != 100*time.Millisecond {
				t.Fatalf("poll delay = %s", got)
			}
		}
		cancel()
		start := time.Now()
		if err := poll.wait(ctx); err != context.Canceled || time.Since(start) != 0 {
			t.Fatalf("cancelled wait = %v after %s", err, time.Since(start))
		}
	})
}

func TestSwarmCtlStatus_MissingState(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", root)
	if err := os.Mkdir(filepath.Join(root, "missing"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := runSwarmCtlStatus(root, []string{"missing"}); !os.IsNotExist(err) {
		t.Fatalf("missing state returned %v", err)
	}
}

func TestLoadSwarmState_FailedLiveStatusUsesDisk(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket")
	}
	dir := t.TempDir()
	t.Chdir(dir) // Use a short socket path on systems with a small sun_path.
	state := []byte("{\"swarm_id\":\"disk\",\"state\":\"completed\",\"socket_path\":\"test.sock\"}")
	if err := os.WriteFile(filepath.Join(dir, "state.json"), state, 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", "test.sock")
	if err != nil {
		t.Fatal(err)
	}
	var requested atomic.Bool
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested.Store(r.URL.Path == "/v1/status")
		http.Error(w, "status unavailable", http.StatusServiceUnavailable)
	})}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	got, err := loadSwarmState(dir)
	if err != nil || got.SwarmID != "disk" || got.State != "completed" || !requested.Load() {
		t.Fatalf("live requested=%v disk=%+v err=%v", requested.Load(), got, err)
	}
}

func TestSwarmCtlWatchAndWait_TerminalState(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", root)
	for _, state := range []string{"completed", "failed", "aborted"} {
		t.Run(state, func(t *testing.T) {
			dir := filepath.Join(root, state)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			snapshot, err := json.Marshal(builtin.SwarmStateSnapshot{SwarmID: state, State: state})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "state.json"), snapshot, 0600); err != nil {
				t.Fatal(err)
			}
			if err := runSwarmCtlWatch(root, []string{state}); err != nil {
				t.Fatal(err)
			}
			err = runSwarmCtlWait(root, []string{"--timeout", "1", state})
			if state == "completed" && err != nil || state != "completed" && (err == nil || !strings.Contains(err.Error(), state)) {
				t.Fatalf("wait for %s returned %v", state, err)
			}
		})
	}
}
