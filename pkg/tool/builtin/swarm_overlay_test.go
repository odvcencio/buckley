package builtin

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/odvcencio/graft/pkg/repo"
	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/overlay"
)

func TestSubagentTool_SwarmOverlayUnlocksSameGoPackageConcurrency(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	fake := newSwarmQueueFake(3)
	params := map[string]any{
		"max_concurrency": 3,
		"overlay":         true,
		"workers": []any{
			map[string]any{
				"initial_task":    "overlay_a",
				"model":           "test-model",
				"allowed_tools":   []any{"read_file", "edit_file", "run_verification"},
				"resources":       []any{"pkg/scene/a.go"},
				"timeout_seconds": 300,
			},
			map[string]any{
				"initial_task":    "overlay_b",
				"model":           "test-model",
				"allowed_tools":   []any{"read_file", "edit_file", "run_verification"},
				"resources":       []any{"pkg/scene/b.go"},
				"timeout_seconds": 120,
			},
			map[string]any{
				"initial_task":    "overlay_c",
				"model":           "test-model",
				"allowed_tools":   []any{"read_file"},
				"resources":       []any{"pkg/scene/c.go"},
				"timeout_seconds": 60,
			},
		},
	}

	type swarmOutcome struct {
		res *Result
		err error
	}
	done := make(chan swarmOutcome, 1)
	go func() {
		res, err := (&SubagentTool{}).swarm(context.Background(), fake, params, false)
		done <- swarmOutcome{res: res, err: err}
	}()

	// All three workers must start before any gate is released, which proves
	// the writable same-package workers overlap instead of serializing.
	started := make([]string, 0, 3)
	for len(started) < 3 {
		select {
		case task := <-fake.started:
			started = append(started, task)
		case <-time.After(10 * time.Second):
			fake.releaseAll()
			t.Fatalf("workers did not all start concurrently; started=%v peak=%d", started, fake.peak.Load())
		}
	}
	if peak := fake.peak.Load(); peak < 2 {
		fake.releaseAll()
		t.Fatalf("expected overlapping writable workers, peak=%d started=%v", peak, started)
	}

	fake.releaseAll()

	var outcome swarmOutcome
	select {
	case outcome = <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("swarm did not finish after releasing gates; started=%v peak=%d", started, fake.peak.Load())
	}
	if outcome.err != nil {
		t.Fatalf("swarm overlay: %v", outcome.err)
	}
	if records := parseSwarmRecords(t, outcome.res); len(records) != 3 {
		t.Fatalf("expected 3 worker records, got %+v", records)
	}

	rawWorkers := params["workers"].([]any)
	workers := make([]swarmWorker, 0, len(rawWorkers))
	for i, rawAny := range rawWorkers {
		w, err := parseSwarmWorker(rawAny.(map[string]any), i, 0, swarmDefaults{})
		if err != nil {
			t.Fatalf("parse worker %d: %v", i, err)
		}
		workers = append(workers, w)
	}
	if got := deriveSwarmTimeoutSecondsWithDAG(workers, 3, false, true, nil); got != 300 {
		t.Fatalf("deriveSwarmTimeoutSecondsWithDAG = %d, want 300", got)
	}

	snapshot := fake.snapshot()
	if len(snapshot) != 3 {
		t.Fatalf("expected 3 spawned specs, got %d: %+v", len(snapshot), snapshot)
	}
	isolationByWorker := map[string]string{}
	for _, spec := range snapshot {
		switch {
		case strings.Contains(spec.Task, "overlay_a"):
			isolationByWorker["overlay_a"] = spec.Isolation
		case strings.Contains(spec.Task, "overlay_b"):
			isolationByWorker["overlay_b"] = spec.Isolation
		case strings.Contains(spec.Task, "overlay_c"):
			isolationByWorker["overlay_c"] = spec.Isolation
		default:
			t.Fatalf("unexpected spawned task %q", spec.Task)
		}
	}
	if isolationByWorker["overlay_a"] != "overlay" {
		t.Fatalf("writable worker A isolation = %q, want overlay (all=%v)", isolationByWorker["overlay_a"], isolationByWorker)
	}
	if isolationByWorker["overlay_b"] != "overlay" {
		t.Fatalf("writable worker B isolation = %q, want overlay (all=%v)", isolationByWorker["overlay_b"], isolationByWorker)
	}
	if isolationByWorker["overlay_c"] != "" {
		t.Fatalf("read-only worker C isolation = %q, want empty (all=%v)", isolationByWorker["overlay_c"], isolationByWorker)
	}
}

func TestSubagentTool_SwarmCoordinatorVerificationCommand(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	t.Run("accepted", func(t *testing.T) {
		fake := newSwarmQueueFake(1)
		params := map[string]any{
			"max_concurrency":      1,
			"verification_command": "./scripts/test.sh",
			"workers": []any{
				map[string]any{
					"initial_task":    "verify_worker",
					"model":           "test-model",
					"allowed_tools":   []any{"read_file"},
					"resources":       []any{"pkg/scene/a.go"},
					"timeout_seconds": 60,
				},
			},
		}

		type swarmOutcome struct {
			res *Result
			err error
		}
		done := make(chan swarmOutcome, 1)
		go func() {
			res, err := (&SubagentTool{}).swarm(context.Background(), fake, params, false)
			done <- swarmOutcome{res: res, err: err}
		}()

		select {
		case <-fake.started:
		case <-time.After(10 * time.Second):
			fake.releaseAll()
			t.Fatalf("verification worker did not start")
		}
		fake.releaseAll()

		select {
		case outcome := <-done:
			if outcome.err != nil {
				t.Fatalf("swarm with verification_command: %v", outcome.err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("swarm with verification_command did not finish")
		}

		snapshot := fake.snapshot()
		if len(snapshot) != 1 {
			t.Fatalf("expected 1 spawned spec, got %d: %+v", len(snapshot), snapshot)
		}
		if got := snapshot[0].VerificationCommand; got != "./scripts/test.sh" {
			t.Fatalf("VerificationCommand = %q, want ./scripts/test.sh", got)
		}
	})

	t.Run("rejected shell command", func(t *testing.T) {
		fake := newSwarmQueueFake(1)
		params := map[string]any{
			"max_concurrency":      1,
			"verification_command": "sh -c 'echo x'",
			"workers": []any{
				map[string]any{
					"initial_task":    "verify_worker",
					"model":           "test-model",
					"allowed_tools":   []any{"read_file"},
					"resources":       []any{"pkg/scene/a.go"},
					"timeout_seconds": 60,
				},
			},
		}

		res, err := (&SubagentTool{}).swarm(context.Background(), fake, params, false)
		if err == nil && res != nil && res.Success {
			t.Fatalf("expected shell verification_command to be rejected, got %+v", res)
		}
		if snapshot := fake.snapshot(); len(snapshot) != 0 {
			t.Fatalf("rejected verification_command must not spawn workers, got %+v", snapshot)
		}
	})
}

func TestSubagentTool_SwarmOverlayReconcilesParallelDeclEdits(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	t.Setenv("BUCKLEY_OVERLAY_BACKEND", "snapshot_dir")

	dir := t.TempDir()
	if _, err := repo.Init(dir); err != nil {
		t.Fatal(err)
	}
	modulePath := filepath.Join(dir, "go.mod")
	if err := os.WriteFile(modulePath, []byte("module example.com/demo\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	calcPath := filepath.Join(dir, "calc.go")
	if err := os.WriteFile(calcPath, []byte("package demo\n\nfunc FuncA() int { return 1 }\n\nfunc FuncB() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entities, err := graft.EntityResources(dir, "calc.go")
	if err != nil {
		t.Fatalf("EntityResources: %v", err)
	}
	var resA, resB string
	for _, e := range entities {
		switch {
		case strings.Contains(e, "FuncA"):
			resA = e
		case strings.Contains(e, "FuncB"):
			resB = e
		}
	}
	if resA == "" || resB == "" {
		t.Fatalf("missing expected entities in %v", entities)
	}
	calcTestPath := filepath.Join(dir, "calc_test.go")
	calcTest := "package demo\n\nimport \"testing\"\n\nfunc TestSmoke(t *testing.T) {\n\tif FuncA()+FuncB() <= 0 {\n\t\tt.Fatalf(\"expected positive sum\")\n\t}\n}\n"
	if err := os.WriteFile(calcTestPath, []byte(calcTest), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeScript := filepath.Join(t.TempDir(), "fake-buckley.sh")
	script := `#!/bin/sh
set -eu
task=""
for arg in "$@"; do
  task="$arg"
done
if [ ! -t 0 ]; then
  cat >/dev/null 2>/dev/null || true
fi
sleep 0.2
case "$task" in
  *edit_a*)
    if grep -q "return 20" "$PWD/calc.go"; then
      echo "sibling edit leaked into edit_a overlay" >&2
      exit 1
    fi
    sed 's/return 1/return 10/' "$PWD/calc.go" > "$PWD/calc.tmp"
    mv "$PWD/calc.tmp" "$PWD/calc.go"
    ;;
  *edit_b*)
    if grep -q "return 10" "$PWD/calc.go"; then
      echo "sibling edit leaked into edit_b overlay" >&2
      exit 1
    fi
    sed 's/return 2/return 20/' "$PWD/calc.go" > "$PWD/calc.tmp"
    mv "$PWD/calc.tmp" "$PWD/calc.go"
    ;;
  *)
    echo "unexpected task: $task" >&2
    exit 1
    ;;
esac
echo done
`
	if err := os.WriteFile(fakeScript, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	st := &SubagentTool{command: fakeScript, workDir: dir}
	t.Cleanup(func() { _ = st.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	res, err := st.ExecuteUserCommand(ctx, map[string]any{
		"action":          "swarm",
		"max_concurrency": 2,
		"overlay":         true,
		"workers": []any{
			map[string]any{
				"initial_task":    "edit_a",
				"model":           "test-model",
				"allowed_tools":   []any{"read_file", "edit_file"},
				"resources":       []any{resA},
				"timeout_seconds": 120,
			},
			map[string]any{
				"initial_task":    "edit_b",
				"model":           "test-model",
				"allowed_tools":   []any{"read_file", "edit_file"},
				"resources":       []any{resB},
				"timeout_seconds": 120,
			},
		},
	})
	if err != nil {
		t.Fatalf("ExecuteUserCommand swarm overlay: %v", err)
	}
	if res == nil || !res.Success {
		t.Fatalf("ExecuteUserCommand failed: %+v", res)
	}
	receipt, ok := res.Data["overlay"].(overlay.OverlayReceipt)
	if !ok {
		t.Fatalf("result missing overlay.OverlayReceipt in Data[\"overlay\"]: %+v", res.Data)
	}
	if !slices.Contains(receipt.MergedFiles, "calc.go") && !slices.Contains(receipt.PromotedFiles, "calc.go") {
		t.Fatalf("overlay receipt did not merge/promote calc.go: %+v", receipt)
	}

	promoted, err := os.ReadFile(calcPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(promoted)
	if !strings.Contains(content, "return 10") {
		t.Fatalf("promoted calc.go missing FuncA edit: %s", content)
	}
	if !strings.Contains(content, "return 20") {
		t.Fatalf("promoted calc.go missing FuncB edit: %s", content)
	}
	if strings.Contains(content, "return 1\n") || strings.Contains(content, "return 2\n") {
		t.Fatalf("promoted calc.go still contains unmerged original returns: %s", content)
	}
}
