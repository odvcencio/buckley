package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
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

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := builtin.ResolveSwarmDir(dir, "cli_live"); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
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
