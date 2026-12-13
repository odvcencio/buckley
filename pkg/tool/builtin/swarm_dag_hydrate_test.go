package builtin

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/odvcencio/graft/pkg/repo"
	"m31labs.dev/buckley/pkg/subagent"
)

func TestSubagentTool_SwarmDAGValidation(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	worker := func(id, task string, deps ...string) map[string]any {
		m := map[string]any{
			"id":              id,
			"initial_task":    task,
			"model":           "test-model",
			"allowed_tools":   []any{"read_file"},
			"timeout_seconds": 60,
		}
		if len(deps) > 0 {
			depAny := make([]any, len(deps))
			for i, dep := range deps {
				depAny[i] = dep
			}
			m["depends_on"] = depAny
		}
		return m
	}

	cases := []struct {
		name    string
		workers []any
	}{
		{
			name: "unknown depends_on id",
			workers: []any{
				worker("a", "task_a", "missing"),
			},
		},
		{
			name: "self dependency",
			workers: []any{
				worker("a", "task_a", "a"),
			},
		},
		{
			name: "duplicate id",
			workers: []any{
				worker("a", "task_a"),
				worker("a", "task_a_duplicate"),
			},
		},
		{
			name: "two node cycle",
			workers: []any{
				worker("a", "task_a", "b"),
				worker("b", "task_b", "a"),
			},
		},
		{
			name: "three node cycle",
			workers: []any{
				worker("a", "task_a", "b"),
				worker("b", "task_b", "c"),
				worker("c", "task_c", "a"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newSwarmQueueFake(2)
			params := map[string]any{
				"max_concurrency": 2,
				"workers":         tc.workers,
			}

			res, err := (&SubagentTool{}).swarm(context.Background(), fake, params, false)
			if err == nil && (res == nil || res.Success) {
				t.Fatalf("expected validation failure, got res=%+v err=%v", res, err)
			}
			if snapshot := fake.snapshot(); len(snapshot) != 0 {
				t.Fatalf("expected 0 spawns on validation failure, got %+v", snapshot)
			}
		})
	}
}

func TestSubagentTool_SwarmDAGSchedulingAndFailureCascade(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	t.Run("respects_dag_order_and_critical_path", func(t *testing.T) {
		fake := newSwarmQueueFake(3)
		params := map[string]any{
			"max_concurrency": 3,
			"workers": []any{
				map[string]any{
					"id":              "a",
					"initial_task":    "dag_a",
					"model":           "test-model",
					"allowed_tools":   []any{"read_file"},
					"timeout_seconds": 120,
				},
				map[string]any{
					"id":              "b",
					"initial_task":    "dag_b",
					"model":           "test-model",
					"allowed_tools":   []any{"read_file"},
					"depends_on":      []any{"a"},
					"timeout_seconds": 180,
				},
				map[string]any{
					"id":              "c",
					"initial_task":    "dag_c",
					"model":           "test-model",
					"allowed_tools":   []any{"read_file"},
					"timeout_seconds": 90,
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

		started := make([]string, 0, 2)
		for len(started) < 2 {
			select {
			case task := <-fake.started:
				started = append(started, task)
			case <-time.After(10 * time.Second):
				fake.releaseAll()
				t.Fatalf("expected a and c to start before releasing gates; started=%v peak=%d", started, fake.peak.Load())
			}
		}
		if !slices.Contains(started, "dag_a") || !slices.Contains(started, "dag_c") {
			fake.releaseAll()
			t.Fatalf("expected a and c to start first, got started=%v", started)
		}
		if snapshot := fake.snapshot(); len(snapshot) != 2 {
			fake.releaseAll()
			t.Fatalf("expected only a and c spawned before releasing gates, got %+v started=%v", snapshot, started)
		} else {
			for _, spec := range snapshot {
				if strings.Contains(spec.Task, "dag_b") {
					fake.releaseAll()
					t.Fatalf("b started before a was released: %+v started=%v", snapshot, started)
				}
			}
		}

		fake.releaseAll()

		select {
		case task := <-fake.started:
			if task != "dag_b" {
				t.Fatalf("expected b to start after a was released, got %q started=%v", task, started)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("b did not start after a was released; started=%v peak=%d", started, fake.peak.Load())
		}

		var outcome swarmOutcome
		select {
		case outcome = <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("swarm did not finish after releasing gates; started=%v peak=%d snapshot=%+v", started, fake.peak.Load(), fake.snapshot())
		}
		if outcome.err != nil {
			t.Fatalf("swarm DAG: %v", outcome.err)
		}
		if outcome.res == nil || !outcome.res.Success {
			t.Fatalf("swarm DAG failed: %+v", outcome.res)
		}
		records := parseSwarmRecords(t, outcome.res)
		if len(records) != 3 {
			t.Fatalf("expected 3 worker records, got %+v", records)
		}
		var aRunID string
		for _, r := range records {
			if r.ID == "a" {
				aRunID = r.RunID
			}
		}

		snapshot := fake.snapshot()
		if len(snapshot) != 3 {
			t.Fatalf("expected 3 spawned specs, got %d: %+v", len(snapshot), snapshot)
		}
		var bDependencies []string
		for _, spec := range snapshot {
			switch {
			case strings.Contains(spec.Task, "dag_a"):
			case strings.Contains(spec.Task, "dag_b"):
				bDependencies = spec.Dependencies
			case strings.Contains(spec.Task, "dag_c"):
			default:
				t.Fatalf("unexpected spawned task %q", spec.Task)
			}
		}
		if aRunID == "" {
			t.Fatalf("expected a to have a RunID, records=%+v", records)
		}
		if !slices.Contains(bDependencies, aRunID) {
			t.Fatalf("expected b.Dependencies to contain a's RunID %q, got %v snapshot=%+v", aRunID, bDependencies, snapshot)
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
		depIndices := [][]int{{}, {0}, {}}
		if got := deriveSwarmTimeoutSecondsWithDAG(workers, 3, false, false, depIndices); got != 300 {
			t.Fatalf("deriveSwarmTimeoutSecondsWithDAG = %d, want 300", got)
		}
	})

	t.Run("cascades_skip_on_upstream_failure", func(t *testing.T) {
		installDelegationGuardForTest(t)
		t.Setenv(DelegationDepthEnvVar, "0")
		manager := subagent.NewManager(builtinSubagentRunnerFunc(func(_ context.Context, request subagent.Request, _ func(int)) (string, error) {
			if strings.Contains(request.Task, "step_a") {
				return "", fmt.Errorf("step_a failed")
			}
			return "done:" + request.Task, nil
		}), 2)
		t.Cleanup(func() { _ = manager.Close() })
		coord := subagent.NewCoordinator(manager)
		params := map[string]any{
			"max_concurrency": 2,
			"workers": []any{
				map[string]any{
					"id":              "a",
					"initial_task":    "step_a",
					"model":           "test-model",
					"allowed_tools":   []any{"read_file"},
					"timeout_seconds": 60,
				},
				map[string]any{
					"id":              "b",
					"initial_task":    "step_b",
					"model":           "test-model",
					"allowed_tools":   []any{"read_file"},
					"depends_on":      []any{"a"},
					"timeout_seconds": 60,
				},
				map[string]any{
					"id":              "c",
					"initial_task":    "step_c",
					"model":           "test-model",
					"allowed_tools":   []any{"read_file"},
					"depends_on":      []any{"b"},
					"timeout_seconds": 60,
				},
				map[string]any{
					"id":              "d",
					"initial_task":    "step_d",
					"model":           "test-model",
					"allowed_tools":   []any{"read_file"},
					"timeout_seconds": 60,
				},
			},
		}

		res, err := (&SubagentTool{}).swarm(context.Background(), coord, params, false)
		if res == nil {
			t.Fatalf("swarm cascade: expected a result, got err=%v", err)
		}
		if res.Success {
			t.Fatalf("expected swarm failure after upstream failure, got %+v", res)
		}
		records := parseSwarmRecords(t, res)
		if len(records) != 4 {
			t.Fatalf("expected 4 worker records (err=%q), got %+v", res.Error, records)
		}
		seen := map[string]bool{}
		for _, record := range records {
			seen[record.ID] = true
			switch record.ID {
			case "a":
			case "b", "c":
				if record.State != "skipped" || !record.Skipped || record.RunID != "" {
					t.Fatalf("worker %s expected skipped with no RunID, got %+v", record.ID, record)
				}
			case "d":
				if record.State != "completed" {
					t.Fatalf("worker d expected completed, got %+v", record)
				}
			default:
				t.Fatalf("unexpected worker record %+v", record)
			}
		}
		for _, id := range []string{"a", "b", "c", "d"} {
			if !seen[id] {
				t.Fatalf("missing record for worker %s in %+v", id, records)
			}
		}
	})
}

func TestSubagentTool_SwarmDAGStackedOverlaysAndHydration(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	t.Setenv("BUCKLEY_OVERLAY_BACKEND", "snapshot_dir")

	dir := t.TempDir()
	if _, err := repo.Init(dir); err != nil {
		t.Fatal(err)
	}
	writeFile := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("go.mod", "module example.com/dagdemo\n\ngo 1.26\n")
	writeFile("types.go", "package dagdemo\n\nfunc Existing() int { return 1 }\n")
	writeFile("use.go", "package dagdemo\n\nfunc Use() int { return Existing() }\n")
	writeFile("use_test.go", "package dagdemo\n\nimport \"testing\"\n\nfunc TestUse(t *testing.T) { if Use() <= 0 { t.Fatal(\"bad\") } }\n")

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
case "$task" in
  *stage1_types*)
    printf '\nfunc UpstreamVal() int { return 42 }\n' >> "$PWD/types.go"
    ;;
  *stage2_consumer*)
    case "$task" in
      *UpstreamVal*) ;;
      *)
        echo "stage2_consumer task missing UpstreamVal hydration: $task" >&2
        exit 1
        ;;
    esac
    if ! grep -q "return 42" "$PWD/types.go"; then
      echo "stage2_consumer overlay missing upstream types.go change" >&2
      exit 1
    fi
    printf 'package dagdemo\n\nfunc Use() int { return UpstreamVal() }\n' > "$PWD/use.go"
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
		"hydrate":         true,
		"workers": []any{
			map[string]any{
				"id":              "types",
				"initial_task":    "stage1_types",
				"model":           "test-model",
				"allowed_tools":   []any{"read_file", "edit_file"},
				"resources":       []any{"types.go"},
				"timeout_seconds": 120,
			},
			map[string]any{
				"id":              "consumer",
				"initial_task":    "stage2_consumer",
				"model":           "test-model",
				"allowed_tools":   []any{"read_file", "edit_file"},
				"resources":       []any{"use.go"},
				"depends_on":      []any{"types"},
				"timeout_seconds": 120,
			},
		},
	})
	if err != nil {
		t.Fatalf("ExecuteUserCommand swarm DAG stacked overlays: %v", err)
	}
	if res == nil || !res.Success {
		t.Fatalf("ExecuteUserCommand failed: %+v", res)
	}

	typesGo, err := os.ReadFile(filepath.Join(dir, "types.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(typesGo), "UpstreamVal") {
		t.Fatalf("host types.go missing UpstreamVal after hydration:\n%s", typesGo)
	}
	useGo, err := os.ReadFile(filepath.Join(dir, "use.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(useGo), "UpstreamVal()") {
		t.Fatalf("host use.go does not call UpstreamVal():\n%s", useGo)
	}

	cmd := exec.CommandContext(ctx, "go", "test", "./...")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go test ./... in %s: %v\n%s", dir, err, out)
	}
}
