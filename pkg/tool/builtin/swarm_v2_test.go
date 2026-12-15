package builtin

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/odvcencio/graft/pkg/repo"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/subagent"
)

func initTestGitRepo(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if _, err := repo.Init(dir); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".graft/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init"},
		{"config", "user.name", "Buckley Test"},
		{"config", "user.email", "test@buckley.invalid"},
		{"add", "."},
		{"commit", "-m", "initial"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestSubagentTool_SwarmV2_UpstreamHandoffs(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())

	fake := newSwarmQueueFake(2)
	res, err := (&SubagentTool{}).swarm(context.Background(), fake, map[string]any{
		"max_concurrency": 2,
		"handoff":         true,
		"workers": []any{
			map[string]any{
				"id":            "scout",
				"role":          "scout",
				"initial_task":  "scout_api",
				"model":         "m-scout",
				"allowed_tools": []any{"read_file"},
			},
			map[string]any{
				"id":            "impl",
				"depends_on":    []any{"scout"},
				"initial_task":  "implement_fix",
				"model":         "m-impl",
				"allowed_tools": []any{"read_file"},
			},
		},
	}, false)
	if err != nil || res == nil || !res.Success {
		t.Fatalf("swarm failed: res=%+v err=%v", res, err)
	}
	snapshot := fake.snapshot()
	if len(snapshot) != 2 {
		t.Fatalf("spawns = %d, want 2", len(snapshot))
	}
	implSpec := snapshot[1]
	if !strings.Contains(implSpec.Task, "## Upstream Worker Handoffs") || !strings.Contains(implSpec.Task, "ans-scout_api") {
		t.Fatalf("implementer prompt missing scout handoff:\n%s", implSpec.Task)
	}
}

func TestSubagentTool_SwarmV2_ReviewGateApproveAndReject(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	t.Setenv("BUCKLEY_OVERLAY_BACKEND", "snapshot_dir")
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())

	runCase := func(t *testing.T, verdictLine string, wantSuccess bool, wantPromoted bool) {
		t.Helper()
		dir := t.TempDir()
		if _, err := repo.Init(dir); err != nil {
			t.Fatal(err)
		}
		orig := "package demo\n\nfunc Val() int { return 1 }\n"
		if err := os.WriteFile(filepath.Join(dir, "val.go"), []byte(orig), 0o644); err != nil {
			t.Fatal(err)
		}

		fakeScript := filepath.Join(t.TempDir(), "fake-review.sh")
		script := fmt.Sprintf(`#!/bin/sh
set -eu
task=""
for arg in "$@"; do task="$arg"; done
if [ "${BUCKLEY_TASK_STDIN:-}" = "1" ]; then task="$(cat)"; fi
case "$task" in
  *do_edit*)
    printf 'package demo\n\nfunc Val() int { return 99 }\n' > "$PWD/val.go"
    echo "edited val.go"
    ;;
  *"Code Review & Gate Contract"*)
    if ! grep -q "return 99" "$PWD/val.go"; then
      echo "reviewer overlay did not see upstream edit" >&2
      exit 1
    fi
    echo "inspected val.go"
    echo %q
    ;;
  *)
    echo "unexpected: $task" >&2
    exit 1
    ;;
esac
`, verdictLine)
		if err := os.WriteFile(fakeScript, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		st := &SubagentTool{command: fakeScript, workDir: dir}
		t.Cleanup(func() { _ = st.Close() })

		res, err := st.ExecuteUserCommand(context.Background(), map[string]any{
			"action":          "swarm",
			"overlay":         true,
			"max_concurrency": 2,
			"workers": []any{
				map[string]any{
					"id":            "edit",
					"model":         "m-work",
					"resources":     []any{"val.go"},
					"allowed_tools": []any{"read_file", "edit_file"},
					"initial_task":  "do_edit",
				},
				map[string]any{
					"id":           "gate",
					"role":         "review",
					"depends_on":   []any{"edit"},
					"model":        "m-rev",
					"initial_task": "review edit",
				},
			},
		})
		if err != nil {
			t.Fatalf("ExecuteUserCommand err: %v", err)
		}
		if res.Success != wantSuccess {
			t.Fatalf("Success = %v, want %v (err=%q)", res.Success, wantSuccess, res.Error)
		}
		recs := parseSwarmRecords(t, res)
		if len(recs) != 2 || recs[1].GatePassed == nil || *recs[1].GatePassed != wantSuccess {
			t.Fatalf("GatePassed = %+v, want %v", recs[1].GatePassed, wantSuccess)
		}
		got, err := os.ReadFile(filepath.Join(dir, "val.go"))
		if err != nil {
			t.Fatal(err)
		}
		hasNew := strings.Contains(string(got), "return 99")
		if hasNew != wantPromoted {
			t.Fatalf("host val.go has return 99 = %v, want %v:\n%s", hasNew, wantPromoted, got)
		}
	}

	t.Run("approve", func(t *testing.T) {
		runCase(t, "VERDICT: APPROVE", true, true)
	})
	t.Run("reject", func(t *testing.T) {
		runCase(t, "VERDICT: REJECT: missing check", false, false)
	})
}

func TestSubagentTool_SwarmV2_RetryAndFallbackEscalation(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	t.Setenv("BUCKLEY_OVERLAY_BACKEND", "snapshot_dir")
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())

	dir := t.TempDir()
	if _, err := repo.Init(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f.go"), []byte("package demo\nfunc F() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	markerFile := filepath.Join(t.TempDir(), "attempt-count")
	contractFile := filepath.Join(t.TempDir(), "attempt2-contract")
	fakeScript := filepath.Join(t.TempDir(), "fake-retry.sh")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
task=""
for arg in "$@"; do
  task="$arg"
done
if [ "${BUCKLEY_TASK_STDIN:-}" = "1" ]; then task="$(cat)"; fi
if [ ! -f %q ]; then
  echo 1 > %q
  printf 'package demo\nfunc F() int { return -1 }\n' > "$PWD/f.go"
  echo "simulated compile failure" >&2
  exit 1
fi
case "$task" in
  *"Retry Attempt 1 of 1"*) ;;
  *)
    echo "retry prompt missing Retry Attempt feedback" >&2
    exit 1
    ;;
esac
printf '%%s' "${BUCKLEY_SUBAGENT_CONTRACT_V1:-}" > %q
printf 'package demo\nfunc F() int { return 7 }\n' > "$PWD/f.go"
echo "repaired on retry"
`, markerFile, markerFile, contractFile)
	if err := os.WriteFile(fakeScript, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	st := &SubagentTool{command: fakeScript, workDir: dir}
	t.Cleanup(func() { _ = st.Close() })

	res, err := st.ExecuteUserCommand(context.Background(), map[string]any{
		"action":         "swarm",
		"overlay":        true,
		"max_retries":    1,
		"fallback_model": "strong-model",
		"workers": []any{
			map[string]any{
				"id":            "w0",
				"model":         "cheap-model",
				"resources":     []any{"f.go"},
				"allowed_tools": []any{"read_file", "edit_file"},
				"initial_task":  "fix F",
			},
		},
	})
	if err != nil || !res.Success {
		t.Fatalf("retry swarm failed: res=%+v err=%v", res, err)
	}
	recs := parseSwarmRecords(t, res)
	if recs[0].Attempts != 2 || recs[0].Model != "strong-model" || len(recs[0].RetryHistory) != 1 {
		t.Fatalf("unexpected retry record: %+v", recs[0])
	}
	rawContract, rerr := os.ReadFile(contractFile)
	if rerr != nil {
		t.Fatal(rerr)
	}
	decoded, present, derr := subagent.DecodeChildContract(string(rawContract))
	if derr != nil || !present || decoded.Model != "strong-model" {
		t.Fatalf("attempt 2 contract = %+v (present=%v err=%v), want model strong-model", decoded, present, derr)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "f.go"))
	if !strings.Contains(string(got), "return 7") {
		t.Fatalf("host f.go = %q, want return 7", got)
	}
}

func TestSubagentTool_SwarmV2_CombinedOverlayAutoRepair(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	t.Setenv("BUCKLEY_OVERLAY_BACKEND", "snapshot_dir")
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())

	dir := t.TempDir()
	if _, err := repo.Init(dir); err != nil {
		t.Fatal(err)
	}
	base := "package demo\n\nfunc Shared() int {\n\treturn 1\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "shared.go"), []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeScript := filepath.Join(t.TempDir(), "fake-repair.sh")
	script := `#!/bin/sh
set -eu
task=""
for arg in "$@"; do task="$arg"; done
if [ "${BUCKLEY_TASK_STDIN:-}" = "1" ]; then task="$(cat)"; fi
case "$task" in
  *worker_left*)
    printf 'package demo\n\nfunc Shared() int {\n\treturn 10\n}\n' > "$PWD/shared.go"
    ;;
  *worker_right*)
    printf 'package demo\n\nfunc Shared() int {\n\treturn 20\n}\n' > "$PWD/shared.go"
    ;;
  *Combined-overlay\ auto-repair*)
    if ! grep -q "<<<<<<<" "$PWD/shared.go"; then
      echo "repair session missing conflict markers in shared.go" >&2
      exit 1
    fi
    printf 'package demo\n\nfunc Shared() int {\n\treturn 30\n}\n' > "$PWD/shared.go"
    ;;
  *)
    echo "unexpected task: $task" >&2
    exit 1
    ;;
esac
echo ok
`
	if err := os.WriteFile(fakeScript, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	st := &SubagentTool{command: fakeScript, workDir: dir}
	t.Cleanup(func() { _ = st.Close() })

	res, err := st.ExecuteUserCommand(context.Background(), map[string]any{
		"action":          "swarm",
		"overlay":         true,
		"auto_repair":     true,
		"repair_model":    "repair-model",
		"max_concurrency": 1,
		"workers": []any{
			map[string]any{
				"id":            "left",
				"model":         "m1",
				"resources":     []any{"shared.go"},
				"allowed_tools": []any{"read_file", "edit_file"},
				"initial_task":  "worker_left",
			},
			map[string]any{
				"id":            "right",
				"model":         "m1",
				"resources":     []any{"shared.go"},
				"allowed_tools": []any{"read_file", "edit_file"},
				"initial_task":  "worker_right",
			},
		},
	})
	if err != nil || !res.Success {
		t.Fatalf("auto_repair swarm failed: res=%+v err=%v", res, err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "shared.go"))
	if !strings.Contains(string(got), "return 30") {
		t.Fatalf("host shared.go = %q, want return 30", got)
	}
}

func TestSubagentTool_SwarmV2_CommitPolicyCompleted(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	t.Setenv("BUCKLEY_OVERLAY_BACKEND", "snapshot_dir")
	ctrlRoot := t.TempDir()
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", ctrlRoot)

	dir := t.TempDir()
	if _, err := repo.Init(dir); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package demo\nfunc A() int { return 1 }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "b.go"), []byte("package demo\nfunc B() int { return 2 }\n"), 0o644)

	fakeScript := filepath.Join(t.TempDir(), "fake-partial.sh")
	script := `#!/bin/sh
set -eu
task=""
for arg in "$@"; do task="$arg"; done
if [ "${BUCKLEY_TASK_STDIN:-}" = "1" ]; then task="$(cat)"; fi
case "$task" in
  *task_ok*)
    printf 'package demo\nfunc A() int { return 100 }\n' > "$PWD/a.go"
    echo ok
    ;;
  *task_fail*)
    printf 'package demo\nfunc B() int { return -99 }\n' > "$PWD/b.go"
    echo fail >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(fakeScript, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	st := &SubagentTool{command: fakeScript, workDir: dir}
	t.Cleanup(func() { _ = st.Close() })

	res, err := st.ExecuteUserCommand(context.Background(), map[string]any{
		"action":          "swarm",
		"swarm_id":        "partial_case",
		"overlay":         true,
		"commit_policy":   "completed",
		"max_concurrency": 2,
		"workers": []any{
			map[string]any{"id": "ok", "model": "m1", "resources": []any{"a.go"}, "allowed_tools": []any{"read_file", "edit_file"}, "initial_task": "task_ok"},
			map[string]any{"id": "bad", "model": "m1", "resources": []any{"b.go"}, "allowed_tools": []any{"read_file", "edit_file"}, "initial_task": "task_fail"},
		},
	})
	if err != nil {
		t.Fatalf("ExecuteUserCommand err: %v", err)
	}
	if res.Success {
		t.Fatalf("expected overall failure when one worker failed, got %+v", res)
	}
	aBytes, _ := os.ReadFile(filepath.Join(dir, "a.go"))
	bBytes, _ := os.ReadFile(filepath.Join(dir, "b.go"))
	if !strings.Contains(string(aBytes), "return 100") {
		t.Fatalf("completed worker a.go not promoted: %s", aBytes)
	}
	if !strings.Contains(string(bBytes), "return 2") {
		t.Fatalf("failed worker b.go should not promote: %s", bBytes)
	}
	ctlDir, _ := SwarmControlDir(dir, "partial_case")
	if _, serr := os.Stat(filepath.Join(ctlDir, "resume.json.zst")); serr != nil {
		t.Fatalf("expected resume.json.zst in %s: %v", ctlDir, serr)
	}
	if resumeSnap, rerr := ReadSwarmResumeFile(ctlDir); rerr != nil || resumeSnap.SwarmID != "partial_case" {
		t.Fatalf("ReadSwarmResumeFile(%s): snap=%+v err=%v", ctlDir, resumeSnap, rerr)
	}
}

func TestSubagentTool_SwarmV2_AutoVerificationResolution(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())

	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/av\n\ngo 1.22\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "math"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "math", "add.go"), []byte("package math\nfunc Add(a, b int) int { return a + b }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "math", "add_test.go"), []byte("package math\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(1,2) != 3 { t.Fatal() } }\n"), 0o644)

	fake := newSwarmQueueFake(1)
	tool := &SubagentTool{workDir: dir}
	res, err := tool.swarm(context.Background(), fake, map[string]any{
		"workers": []any{
			map[string]any{
				"id":                   "w1",
				"initial_task":         "update add",
				"model":                "m1",
				"resources":            []any{"pkg/math/add.go"},
				"verification_command": "auto",
			},
		},
	}, false)
	if err != nil || !res.Success {
		t.Fatalf("swarm auto verify failed: res=%+v err=%v", res, err)
	}
	snaps := fake.snapshot()
	if !strings.Contains(snaps[0].VerificationCommand, "go test ./pkg/math") || !strings.Contains(snaps[0].VerificationCommand, "TestAdd") {
		t.Fatalf("VerificationCommand = %q, want go test ./pkg/math ... TestAdd", snaps[0].VerificationCommand)
	}
}

func TestSubagentTool_SwarmV2_AutoCommitNonOverlayAndOverlay(t *testing.T) {
	origExec := swarmCommitExec
	t.Cleanup(func() { swarmCommitExec = origExec })

	type commitInvocation struct {
		args []string
		dir  string
	}
	var mu sync.Mutex
	var calls []commitInvocation

	mockRealGitCommit := func(ctx context.Context, _ string, workDir string, args []string) (string, error) {
		mu.Lock()
		calls = append(calls, commitInvocation{args: slices.Clone(args), dir: workDir})
		mu.Unlock()
		var paths []string
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--paths" {
				paths = append(paths, args[i+1])
			}
		}
		if len(paths) == 0 {
			return "", fmt.Errorf("missing --paths in %v", args)
		}
		addArgs := append([]string{"-C", workDir, "add", "--"}, paths...)
		if out, err := exec.CommandContext(ctx, "git", addArgs...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("git add: %v: %s", err, out)
		}
		commitArgs := append([]string{"-C", workDir, "commit", "-m", "worker commit: " + strings.Join(paths, ",")}, "--")
		commitArgs = append(commitArgs, paths...)
		if out, err := exec.CommandContext(ctx, "git", commitArgs...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("git commit: %v: %s", err, out)
		}
		return "committed", nil
	}

	t.Run("non_overlay_commits_before_dependent", func(t *testing.T) {
		installDelegationGuardForTest(t)
		t.Setenv(DelegationDepthEnvVar, "0")
		t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())
		mu.Lock()
		calls = nil
		mu.Unlock()
		swarmCommitExec = mockRealGitCommit

		dir := t.TempDir()
		initTestGitRepo(t, dir, map[string]string{
			"a.go": "package demo\nfunc A() int { return 1 }\n",
			"b.go": "package demo\nfunc B() int { return 2 }\n",
		})

		fakeScript := filepath.Join(t.TempDir(), "fake-nonoverlay.sh")
		script := `#!/bin/sh
set -eu
task=""
for arg in "$@"; do task="$arg"; done
if [ "${BUCKLEY_TASK_STDIN:-}" = "1" ]; then task="$(cat)"; fi
case "$task" in
  *edit_a*)
    printf 'package demo\nfunc A() int { return 11 }\n' > "$PWD/a.go"
    ;;
  *edit_b*)
    # Confirm stage1's commit is already in git history before stage2 runs!
    if ! git log -1 --pretty=%s | grep -q "a.go"; then
      echo "expected stage1 to have committed a.go before stage2 started" >&2
      exit 1
    fi
    printf 'package demo\nfunc B() int { return 22 }\n' > "$PWD/b.go"
    ;;
esac
echo ok
`
		_ = os.WriteFile(fakeScript, []byte(script), 0o755)
		st := &SubagentTool{command: fakeScript, workDir: dir}
		t.Cleanup(func() { _ = st.Close() })

		res, err := st.ExecuteUserCommand(context.Background(), map[string]any{
			"action":      "swarm",
			"overlay":     false,
			"auto_commit": true,
			"workers": []any{
				map[string]any{"id": "s1", "model": "openrouter/model-a", "effort": "low", "resources": []any{"a.go"}, "allowed_tools": []any{"read_file", "edit_file"}, "initial_task": "edit_a"},
				map[string]any{"id": "s2", "depends_on": []any{"s1"}, "model": "agy/model-b", "resources": []any{"b.go"}, "allowed_tools": []any{"read_file", "edit_file"}, "initial_task": "edit_b"},
			},
		})
		if err != nil || !res.Success {
			t.Fatalf("non-overlay auto_commit failed: res=%+v err=%v", res, err)
		}
		recs := parseSwarmRecords(t, res)
		if recs[0].CommitSHA == "" || recs[1].CommitSHA == "" {
			t.Fatalf("missing CommitSHA on records: %+v", recs)
		}
		mu.Lock()
		gotCalls := append([]commitInvocation(nil), calls...)
		mu.Unlock()
		if len(gotCalls) != 2 {
			t.Fatalf("commit calls = %d, want 2: %+v", len(gotCalls), gotCalls)
		}
		if !slices.Contains(gotCalls[0].args, "openrouter/model-a") || !slices.Contains(gotCalls[0].args, "api") || !slices.Contains(gotCalls[0].args, "--push=false") || !slices.Contains(gotCalls[0].args, "a.go") {
			t.Fatalf("unexpected s1 commit args: %v", gotCalls[0].args)
		}
		if !slices.Contains(gotCalls[1].args, "agy/model-b") || !slices.Contains(gotCalls[1].args, "agy") || !slices.Contains(gotCalls[1].args, "b.go") {
			t.Fatalf("unexpected s2 commit args: %v", gotCalls[1].args)
		}
	})

	t.Run("overlay_commits_per_worker_after_promotion", func(t *testing.T) {
		installDelegationGuardForTest(t)
		t.Setenv(DelegationDepthEnvVar, "0")
		t.Setenv("BUCKLEY_OVERLAY_BACKEND", "snapshot_dir")
		t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())
		mu.Lock()
		calls = nil
		mu.Unlock()
		swarmCommitExec = mockRealGitCommit

		dir := t.TempDir()
		initTestGitRepo(t, dir, map[string]string{
			"a.go": "package demo\nfunc A() int { return 1 }\n",
			"b.go": "package demo\nfunc B() int { return 2 }\n",
		})

		fakeScript := filepath.Join(t.TempDir(), "fake-overlay-commit.sh")
		script := `#!/bin/sh
set -eu
task=""
for arg in "$@"; do task="$arg"; done
if [ "${BUCKLEY_TASK_STDIN:-}" = "1" ]; then task="$(cat)"; fi
case "$task" in
  *ov_a*)
    printf 'package demo\nfunc A() int { return 111 }\n' > "$PWD/a.go"
    ;;
  *ov_b*)
    printf 'package demo\nfunc B() int { return 222 }\n' > "$PWD/b.go"
    ;;
esac
echo ok
`
		_ = os.WriteFile(fakeScript, []byte(script), 0o755)
		st := &SubagentTool{command: fakeScript, workDir: dir}
		t.Cleanup(func() { _ = st.Close() })

		res, err := st.ExecuteUserCommand(context.Background(), map[string]any{
			"action":      "swarm",
			"overlay":     true,
			"auto_commit": true,
			"workers": []any{
				map[string]any{"id": "s1", "model": "model-one", "resources": []any{"a.go"}, "allowed_tools": []any{"read_file", "edit_file"}, "initial_task": "ov_a"},
				map[string]any{"id": "s2", "depends_on": []any{"s1"}, "model": "model-two", "resources": []any{"b.go"}, "allowed_tools": []any{"read_file", "edit_file"}, "initial_task": "ov_b"},
			},
		})
		if err != nil || !res.Success {
			t.Fatalf("overlay auto_commit failed: res=%+v err=%v", res, err)
		}
		recs := parseSwarmRecords(t, res)
		if recs[0].CommitSHA == "" || recs[1].CommitSHA == "" {
			t.Fatalf("expected CommitSHA on overlay workers, got %+v", recs)
		}
		mu.Lock()
		gotCalls := append([]commitInvocation(nil), calls...)
		mu.Unlock()
		if len(gotCalls) != 2 {
			t.Fatalf("overlay commit calls = %d, want 2", len(gotCalls))
		}
		if !slices.Contains(gotCalls[0].args, "model-one") || !slices.Contains(gotCalls[0].args, "a.go") {
			t.Fatalf("s1 commit args = %v", gotCalls[0].args)
		}
		if !slices.Contains(gotCalls[1].args, "model-two") || !slices.Contains(gotCalls[1].args, "b.go") {
			t.Fatalf("s2 commit args = %v", gotCalls[1].args)
		}
		statusOut, _ := exec.Command("git", "-C", dir, "status", "--porcelain").Output()
		if strings.TrimSpace(string(statusOut)) != "" {
			t.Fatalf("expected clean git status after overlay commits, got:\n%s", statusOut)
		}
	})

	_ = time.Second
	_ = agentcoord.RunCompleted
}

func TestSubagentTool_SwarmV2_ReviewerRoleGetsVerdictContractAndRetryTimeout(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())

	fake := newSwarmQueueFake(1)
	res, err := (&SubagentTool{}).swarm(context.Background(), fake, map[string]any{
		"max_concurrency": 1,
		"workers": []any{
			map[string]any{
				"id":            "rev",
				"role":          "reviewer",
				"gate":          false,
				"initial_task":  "check diff",
				"model":         "m-review",
				"allowed_tools": []any{"read_file"},
			},
		},
	}, false)
	if err != nil || res == nil || !res.Success {
		t.Fatalf("swarm failed: res=%+v err=%v", res, err)
	}
	snapshot := fake.snapshot()
	if len(snapshot) != 1 || !strings.Contains(snapshot[0].Task, "VERDICT: APPROVE") {
		t.Fatalf("reviewer role prompt missing VERDICT contract:\n%#v", snapshot)
	}

	r := 2
	if got := deriveSwarmTimeoutSecondsWithDAG([]swarmWorker{{timeoutSeconds: 100, maxRetries: &r}}, 1, false, true, nil); got != 300 {
		t.Fatalf("deriveSwarmTimeoutSecondsWithDAG with 2 retries = %d, want 300", got)
	}
	if got := deriveSwarmTimeoutSecondsWithDAG([]swarmWorker{{timeoutSeconds: 100}}, 1, false, true, nil); got != 100 {
		t.Fatalf("deriveSwarmTimeoutSecondsWithDAG with 0 retries = %d, want 100", got)
	}
}
