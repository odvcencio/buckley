package builtin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/overlay"
)

func TestSubagentTool_SwarmCompletedBatchVerification(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("combined verification runs a POSIX shell script")
	}
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	const workerFailure = "unrelated worker stopped"
	const verify = `#!/bin/sh
set -eu
read -r good < good.txt
read -r bad < bad.txt
read -r failed < failed.txt
printf '%s %s %s\n' "$good" "$bad" "$failed" >> "$BUCKLEY_TEST_VERIFY_LOG"
[ "$bad" = original ]
`
	enabled, disabled := true, false
	for _, tc := range []struct {
		name, policy             string
		bisect                   *bool
		workerFailed, wantBisect bool
	}{
		{name: "verification_failure", policy: "completed", wantBisect: true},
		{name: "verification_and_worker_failure", policy: "completed", workerFailed: true, wantBisect: true},
		{name: "explicit_false", policy: "completed", bisect: &disabled},
		{name: "explicit_false_and_worker_failure", policy: "completed", workerFailed: true, bisect: &disabled},
		{name: "default_policy_all"},
		{name: "all_explicit_true", policy: "all", bisect: &enabled, wantBisect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())
			log := filepath.Join(t.TempDir(), "checks")
			t.Setenv("BUCKLEY_TEST_VERIFY_LOG", log)
			if err := os.Mkdir(filepath.Join(dir, "scripts"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "scripts", "test.sh"), []byte(verify), 0o755); err != nil {
				t.Fatal(err)
			}
			var workers []any
			for _, id := range []string{"good", "bad", "failed"} {
				if err := os.WriteFile(filepath.Join(dir, id+".txt"), []byte("original\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if id != "failed" || tc.workerFailed {
					workers = append(workers, map[string]any{
						"id": id, "model": "mock/" + id, "initial_task": "edit " + id + ".txt",
						"resources": []any{id + ".txt"}, "allowed_tools": []any{"read_file", "edit_file"},
					})
				}
			}
			tool := newTestSwarmSubagentTool(t, dir, func(modelID string) agentloop.ModelCaller {
				id := strings.TrimPrefix(modelID, "mock/")
				return &scriptedInProcCaller{onCall: func(_ context.Context, i int, _ model.ChatRequest) (*model.ChatResponse, error) {
					if i == 0 {
						return inProcToolCallResponse("edit-"+id, "edit_file", map[string]any{
							"path": id + ".txt", "old_string": "original", "new_string": id,
						}, "tool_calls", 10, 5), nil
					}
					if id == "failed" {
						return nil, errors.New(workerFailure)
					}
					return inProcFinalResponse("edited "+id, 10, 5), nil
				}}
			})
			t.Cleanup(func() { _ = tool.Close() })
			params := map[string]any{
				"action": "swarm", "swarm_id": "isolation", "workers": workers,
				"execution_mode": "inproc", "isolation": "overlay", "max_concurrency": len(workers),
				"verify_mode":          "batch",
				"verification_command": "./scripts/test.sh", "verification_wrapper": "",
			}
			if tc.policy != "" {
				params["commit_policy"] = tc.policy
			}
			if tc.bisect != nil {
				params["bisect_on_verify_failure"] = *tc.bisect
			}
			res, err := tool.ExecuteUserCommand(t.Context(), params)
			if err != nil || res == nil || res.Success || res.Error == "" {
				t.Fatalf("expected a failed group, got %+v, %v", res, err)
			}
			records := parseSwarmRecords(t, res)
			if len(records) != len(workers) {
				t.Fatalf("worker records = %+v, group error = %s", records, res.Error)
			}
			good, bad := records[0], records[1]
			if tc.workerFailed {
				failed := records[2]
				if failed.State != string(agentcoord.RunFailed) || failed.Promoted || !strings.Contains(failed.Error, workerFailure) || !strings.Contains(res.Error, workerFailure) {
					t.Fatalf("lost original failure: worker=%+v group=%s", failed, res.Error)
				}
			}
			checks, err := os.ReadFile(log)
			if err != nil {
				t.Fatalf("no combined verification: %v, group=%s, workers=%+v", err, res.Error, records)
			}
			probes := strings.Split(strings.TrimSpace(string(checks)), "\n")
			if probes[0] != "good bad original" {
				t.Fatalf("unexpected initial batch: %q", checks)
			}
			for _, probe := range probes {
				if !strings.HasSuffix(probe, " original") {
					t.Fatalf("verification included failed changes: %q", checks)
				}
			}
			wantGood := "good\n"
			if !tc.wantBisect {
				wantGood = "original\n"
			}
			for name, want := range map[string]string{"good.txt": wantGood, "bad.txt": "original\n", "failed.txt": "original\n"} {
				got, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || string(got) != want {
					t.Fatalf("%s = %q, %v, want %q, group=%s", name, got, err, want, res.Error)
				}
			}
			receipt, _ := res.Data["overlay"].(overlay.OverlayReceipt)
			if !tc.wantBisect {
				if len(probes) != 1 || res.Data["bisected"] == true || len(receipt.PromotedFiles) != 0 || good.Promoted || bad.Promoted {
					t.Fatalf("expected rejection of the entire batch: checks=%q result=%+v", checks, res)
				}
				return
			}
			if good.State != string(agentcoord.RunCompleted) || !good.Promoted || good.Error != "" || bad.State != string(agentcoord.RunFailed) || bad.Error == "" || bad.Promoted {
				t.Fatalf("wrong worker outcomes: %+v", records)
			}
			culprits, _ := res.Data["culprit_workers"].([]string)
			committed, _ := res.Data["committed_workers"].([]string)
			if res.Data["bisected"] != true || !slices.Equal(culprits, []string{bad.RunID}) || !slices.Equal(committed, []string{good.RunID}) ||
				!slices.Equal(receipt.PromotedFiles, []string{"good.txt"}) || !slices.Contains(probes, "good original original") {
				t.Fatalf("missing verified subset or exclusion: checks=%q result=%+v", checks, res)
			}
			if !strings.Contains(res.Error, bad.ID) && !strings.Contains(res.Error, bad.RunID) {
				t.Fatalf("group error did not identify the excluded worker: %s", res.Error)
			}
			controlDir, _ := res.Data["control_dir"].(string)
			resume, err := ReadSwarmResumeFile(controlDir)
			if err != nil || len(resume.CompletedRecords) != 1 || resume.CompletedRecords[0].RunID != good.RunID || len(resume.StagedChanges) != 0 || !slices.Contains(resume.RemainingIndices, bad.Index) {
				t.Fatalf("resume credited an excluded worker: %+v, %v", resume, err)
			}
		})
	}
}
