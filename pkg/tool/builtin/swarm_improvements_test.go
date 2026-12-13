package builtin

import (
	"context"
	"testing"
	"time"
)

type swarmImprovementsOutcome struct {
	res *Result
	err error
}

func swarmImprovementsWorker(task string, timeoutSeconds int, allowedTools []any, resources []any) map[string]any {
	worker := map[string]any{
		"model":         "m",
		"initial_task":  task,
		"allowed_tools": allowedTools,
		"resources":     resources,
	}
	if timeoutSeconds > 0 {
		worker["timeout_seconds"] = timeoutSeconds
	}
	return worker
}

func swarmImprovementsParams(workers []map[string]any, maxConcurrency int) map[string]any {
	list := make([]any, len(workers))
	for i, worker := range workers {
		list[i] = worker
	}
	return map[string]any{
		"workers":         list,
		"max_concurrency": maxConcurrency,
	}
}

func swarmImprovementsContains[T comparable](values []T, want T) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestSubagentTool_SwarmDerivedTimeout(t *testing.T) {
	writableVerifying := []any{"read_file", "edit_file", "run_verification"}

	tests := []struct {
		name              string
		workers           []map[string]any
		maxConcurrency    int
		deriveConcurrency int
		wantDerived       int
		wantSnapshot0     int
	}{
		{
			name: "omitted_envelope_preserves_300s",
			workers: []map[string]any{
				swarmImprovementsWorker("alpha", 300, writableVerifying, []any{"pkg/scene/a.go"}),
			},
			maxConcurrency:    1,
			deriveConcurrency: 1,
			wantDerived:       300,
			wantSnapshot0:     300,
		},
		{
			name: "sequential_concurrency_1_sums_timeouts",
			workers: []map[string]any{
				swarmImprovementsWorker("alpha", 300, writableVerifying, []any{"pkg/scene/a.go"}),
				swarmImprovementsWorker("beta", 120, writableVerifying, []any{"pkg/ir/b.go"}),
			},
			maxConcurrency:    1,
			deriveConcurrency: 1,
			wantDerived:       420,
			wantSnapshot0:     300,
		},
		{
			name: "parallel_uses_max_when_slots_cover_workers",
			workers: []map[string]any{
				swarmImprovementsWorker("alpha", 300, writableVerifying, []any{"pkg/scene/a.go"}),
				swarmImprovementsWorker("beta", 120, writableVerifying, []any{"pkg/ir/b.go"}),
			},
			maxConcurrency:    2,
			deriveConcurrency: 2,
			wantDerived:       300,
			wantSnapshot0:     300,
		},
		{
			name: "same_go_package_serializes_and_extends_timeout",
			workers: []map[string]any{
				swarmImprovementsWorker("alpha", 300, writableVerifying, []any{"pkg/scene/a.go"}),
				swarmImprovementsWorker("beta", 120, writableVerifying, []any{"pkg/scene/b.go"}),
			},
			maxConcurrency:    2,
			deriveConcurrency: 2,
			wantDerived:       420,
			wantSnapshot0:     300,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			installDelegationGuardForTest(t)
			t.Setenv(DelegationDepthEnvVar, "0")

			parsed := make([]swarmWorker, len(tc.workers))
			for i, w := range tc.workers {
				pw, err := parseSwarmWorker(w, i, 0, swarmDefaults{})
				if err != nil {
					t.Fatalf("parseSwarmWorker(%d) error = %v", i, err)
				}
				parsed[i] = pw
			}
			if derived := deriveSwarmTimeoutSecondsWithDAG(parsed, tc.deriveConcurrency, false, false, nil); derived != tc.wantDerived {
				t.Fatalf("deriveSwarmTimeoutSecondsWithDAG() = %d, want %d", derived, tc.wantDerived)
			}

			fake := newSwarmQueueFake(len(tc.workers))
			params := swarmImprovementsParams(tc.workers, tc.maxConcurrency)

			res, err := (&SubagentTool{}).swarm(context.Background(), fake, params, false)
			if err != nil {
				t.Fatalf("swarm() error = %v", err)
			}
			if res == nil || !res.Success {
				t.Fatalf("swarm() result = %+v, want success", res)
			}
			records := parseSwarmRecords(t, res)
			if len(records) != len(tc.workers) {
				t.Fatalf("parseSwarmRecords() returned %d records, want %d", len(records), len(tc.workers))
			}

			snapshot := fake.snapshot()
			if len(snapshot) != len(tc.workers) {
				t.Fatalf("fake.snapshot() has %d tasks, want %d", len(snapshot), len(tc.workers))
			}
			if snapshot[0].TimeoutSeconds != tc.wantSnapshot0 {
				t.Fatalf("fake.snapshot()[0].TimeoutSeconds = %d, want %d (not clamped to 120)", snapshot[0].TimeoutSeconds, tc.wantSnapshot0)
			}
		})
	}
}

func TestSubagentTool_SwarmGoPackageQueuing(t *testing.T) {
	t.Run("serializes_same_go_package_writers", func(t *testing.T) {
		installDelegationGuardForTest(t)
		t.Setenv(DelegationDepthEnvVar, "0")

		fake := newSwarmQueueFake(3)
		tools := []any{"read_file", "edit_file", "run_verification"}
		workers := []map[string]any{
			swarmImprovementsWorker("w0", 0, tools, []any{"pkg/scene/a.go"}),
			swarmImprovementsWorker("w1", 0, tools, []any{"pkg/scene/b.go"}),
			swarmImprovementsWorker("w2", 0, tools, []any{"pkg/ir/lower.go"}),
		}
		params := swarmImprovementsParams(workers, 3)

		done := make(chan swarmImprovementsOutcome, 1)
		go func() {
			res, err := (&SubagentTool{}).swarm(context.Background(), fake, params, false)
			done <- swarmImprovementsOutcome{res: res, err: err}
		}()

		started := make(map[string]bool)
		for len(started) < 2 {
			select {
			case name := <-fake.started:
				started[name] = true
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for first workers to start; started = %v", started)
			}
		}
		if !started["w0"] || !started["w2"] || started["w1"] {
			t.Fatalf("first started workers = %v, want set {w0, w2}", started)
		}

		select {
		case name := <-fake.started:
			t.Fatalf("worker %q started while w0 (same Go package) was still running", name)
		case <-time.After(30 * time.Millisecond):
		}

		fake.release(0)
		fake.release(2)

		select {
		case name := <-fake.started:
			if name != "w1" {
				t.Fatalf("worker started after releasing w0/w2 = %q, want w1", name)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for w1 to start after w0 was released")
		}

		fake.release(1)

		var outcome swarmImprovementsOutcome
		select {
		case outcome = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for swarm to finish")
		}
		if outcome.err != nil {
			t.Fatalf("swarm() error = %v", outcome.err)
		}
		if outcome.res == nil || !outcome.res.Success {
			t.Fatalf("swarm() result = %+v, want success", outcome.res)
		}
		if got := fake.peak.Load(); got != 2 {
			t.Fatalf("fake.peak.Load() = %d, want 2", got)
		}
	})

	t.Run("readonly_same_go_package_runs_concurrently", func(t *testing.T) {
		installDelegationGuardForTest(t)
		t.Setenv(DelegationDepthEnvVar, "0")

		fake := newSwarmQueueFake(2)
		workers := []map[string]any{
			swarmImprovementsWorker("w0", 0, []any{"read_file"}, []any{"pkg/scene/a.go"}),
			swarmImprovementsWorker("w1", 0, []any{"read_file"}, []any{"pkg/scene/b.go"}),
		}
		params := swarmImprovementsParams(workers, 2)

		done := make(chan swarmImprovementsOutcome, 1)
		go func() {
			res, err := (&SubagentTool{}).swarm(context.Background(), fake, params, false)
			done <- swarmImprovementsOutcome{res: res, err: err}
		}()

		started := make(map[string]bool)
		for len(started) < 2 {
			select {
			case name := <-fake.started:
				started[name] = true
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for readonly workers to start; started = %v", started)
			}
		}
		if !started["w0"] || !started["w1"] {
			t.Fatalf("started workers = %v, want set {w0, w1}", started)
		}

		fake.releaseAll()

		var outcome swarmImprovementsOutcome
		select {
		case outcome = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for swarm to finish")
		}
		if outcome.err != nil {
			t.Fatalf("swarm() error = %v", outcome.err)
		}
		if outcome.res == nil || !outcome.res.Success {
			t.Fatalf("swarm() result = %+v, want success", outcome.res)
		}
		if got := fake.peak.Load(); got != 2 {
			t.Fatalf("fake.peak.Load() = %d, want 2", got)
		}
	})
}

func TestSubagentTool_SwarmVerificationCommandValidation(t *testing.T) {
	t.Run("top_level_and_worker_override_propagate", func(t *testing.T) {
		installDelegationGuardForTest(t)
		t.Setenv(DelegationDepthEnvVar, "0")

		fake := newSwarmQueueFake(2)
		workers := []map[string]any{
			swarmImprovementsWorker("alpha", 0, []any{"read_file", "edit_file"}, []any{"pkg/scene/a.go"}),
			swarmImprovementsWorker("beta", 0, []any{"read_file"}, []any{"pkg/ir/b.go"}),
		}
		workers[1]["verification_command"] = "tsc --noEmit"

		params := swarmImprovementsParams(workers, 1)
		params["verification_command"] = "go test ./pkg/tool/builtin -run 'TestA|TestB'"

		res, err := (&SubagentTool{}).swarm(context.Background(), fake, params, false)
		if err != nil {
			t.Fatalf("swarm() error = %v", err)
		}
		if res == nil || !res.Success {
			t.Fatalf("swarm() result = %+v, want success", res)
		}

		snapshot := fake.snapshot()
		if len(snapshot) != 2 {
			t.Fatalf("fake.snapshot() has %d tasks, want 2", len(snapshot))
		}

		commands := make(map[string]string)
		toolsByTask := make(map[string][]string)
		for _, spec := range snapshot {
			commands[spec.Task] = spec.VerificationCommand
			toolsByTask[spec.Task] = spec.AllowedTools
		}

		if got, want := commands["alpha"], "go test ./pkg/tool/builtin -run 'TestA|TestB'"; got != want {
			t.Fatalf("alpha VerificationCommand = %q, want top-level %q", got, want)
		}
		if got, want := commands["beta"], "tsc --noEmit"; got != want {
			t.Fatalf("beta VerificationCommand = %q, want worker override %q", got, want)
		}
		for task, tools := range toolsByTask {
			if !swarmImprovementsContains(tools, "run_verification") {
				t.Fatalf("%s AllowedTools = %v, want run_verification appended", task, tools)
			}
		}
	})

	t.Run("invalid_verification_command_fails_before_spawning", func(t *testing.T) {
		installDelegationGuardForTest(t)
		t.Setenv(DelegationDepthEnvVar, "0")

		fake := newSwarmQueueFake(1)
		workers := []map[string]any{
			swarmImprovementsWorker("alpha", 0, []any{"read_file", "edit_file", "run_verification"}, []any{"pkg/scene/a.go"}),
		}
		params := swarmImprovementsParams(workers, 1)
		params["verification_command"] = "rm -rf /"

		res, err := (&SubagentTool{}).swarm(context.Background(), fake, params, false)
		if err == nil && res != nil && res.Success {
			t.Fatalf("swarm() result = %+v, want failure for invalid verification_command", res)
		}
		if got := len(fake.snapshot()); got != 0 {
			t.Fatalf("fake.snapshot() has %d tasks, want 0 (no worker should spawn)", got)
		}
	})
}
