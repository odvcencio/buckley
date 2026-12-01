package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/durability/jobrunner"
)

func TestRunnerCommand_SchemaSubcommand(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantCode    int
		wantContain []string
		wantAbsent  []string
	}{
		{
			name:        "roles only",
			args:        []string{"schema", "--roles"},
			wantCode:    0,
			wantContain: []string{"CREATE ROLE buckley_control", "CREATE ROLE buckley_runner", "GRANT USAGE ON SCHEMA public TO buckley_runner"},
			wantAbsent:  []string{"CREATE TABLE IF NOT EXISTS agent_runs"},
		},
		{
			name:        "migrations only",
			args:        []string{"schema", "--migrations"},
			wantCode:    0,
			wantContain: []string{"CREATE TABLE IF NOT EXISTS agent_runs", "CREATE TABLE IF NOT EXISTS review_findings", "embedding_vectors"},
			wantAbsent:  []string{"CREATE ROLE buckley_runner"},
		},
		{
			name:        "default prints migrations then roles",
			args:        []string{"schema"},
			wantCode:    0,
			wantContain: []string{"CREATE TABLE IF NOT EXISTS agent_runs", "CREATE ROLE buckley_runner"},
		},
		{
			name:     "unknown flag fails with exit 2",
			args:     []string{"schema", "--unknown"},
			wantCode: 2,
		},
		{
			name:     "unexpected positional arg fails with exit 2",
			args:     []string{"schema", "extra"},
			wantCode: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runRunnerCommandIO(context.Background(), tc.args, strings.NewReader(""), &stdout, &stderr, nil)
			if code != tc.wantCode {
				t.Fatalf("expected exit code %d, got %d (stderr=%q)", tc.wantCode, code, stderr.String())
			}
			out := stdout.String()
			for _, sub := range tc.wantContain {
				if !strings.Contains(out, sub) {
					t.Errorf("expected stdout to contain %q", sub)
				}
			}
			for _, sub := range tc.wantAbsent {
				if strings.Contains(out, sub) {
					t.Errorf("expected stdout NOT to contain %q", sub)
				}
			}
			if tc.name == "default prints migrations then roles" {
				migIdx := strings.Index(out, "CREATE TABLE IF NOT EXISTS agent_runs")
				roleIdx := strings.Index(out, "CREATE ROLE buckley_runner")
				if migIdx < 0 || roleIdx < 0 || migIdx > roleIdx {
					t.Errorf("expected migrations DDL before roles DDL (migIdx=%d, roleIdx=%d)", migIdx, roleIdx)
				}
			}
		})
	}
}

func TestRunnerCommand_ExecFileAndManifest(t *testing.T) {
	tmp := t.TempDir()
	workspace := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}

	doc := jobrunner.JobDocument{
		Schema:         jobrunner.SchemaVersion,
		JobID:          "job-101",
		Kind:           jobrunner.JobReview,
		Repository:     "m31labs/buckley",
		Workspace:      workspace,
		PRNumber:       101,
		BaseSHA:        "1111111",
		HeadSHA:        "2222222",
		TimeoutSeconds: 30,
		Role:           jobrunner.RoleRunner,
	}
	jobBytes, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	jobFile := filepath.Join(tmp, "job.json")
	if err := os.WriteFile(jobFile, jobBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	resultFile := filepath.Join(tmp, "out", "result.json")

	var stdout, stderr bytes.Buffer
	code := runRunnerCommandIO(
		context.Background(),
		[]string{
			"exec",
			"--job", jobFile,
			"--result", resultFile,
			"--dsn", "postgres://buckley_runner:secret@db.internal:5432/buckley?sslmode=require",
		},
		strings.NewReader(""),
		&stdout,
		&stderr,
		nil,
	)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%q, stdout=%q)", code, stderr.String(), stdout.String())
	}

	var stdoutRes jobrunner.JobResult
	if err := json.Unmarshal(stdout.Bytes(), &stdoutRes); err != nil {
		t.Fatalf("unmarshal stdout JobResult: %v (raw=%q)", err, stdout.String())
	}
	if stdoutRes.JobID != "job-101" || stdoutRes.Status != jobrunner.StatusSucceeded || stdoutRes.ExitCode != 0 {
		t.Fatalf("unexpected stdout JobResult: %+v", stdoutRes)
	}

	manifestBytes, err := os.ReadFile(resultFile)
	if err != nil {
		t.Fatalf("read result manifest: %v", err)
	}
	var manifestRes jobrunner.JobResult
	if err := json.Unmarshal(manifestBytes, &manifestRes); err != nil {
		t.Fatalf("unmarshal manifest JobResult: %v", err)
	}
	if manifestRes.JobID != "job-101" || manifestRes.Status != jobrunner.StatusSucceeded {
		t.Fatalf("unexpected manifest JobResult: %+v", manifestRes)
	}
}

func TestRunnerCommand_ExecStdinAndCustomHandler(t *testing.T) {
	doc := jobrunner.JobDocument{
		Schema:     jobrunner.SchemaVersion,
		JobID:      "job-stdin-1",
		Kind:       jobrunner.JobIndexRepo,
		Repository: "m31labs/buckley",
		Role:       jobrunner.RoleRunner,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}

	factory := func(opts ...jobrunner.ExecutorOption) *jobrunner.Executor {
		exec := jobrunner.NewExecutor(opts...)
		_ = exec.RegisterFunc(jobrunner.JobIndexRepo, func(ctx context.Context, d jobrunner.JobDocument) (jobrunner.JobOutput, error) {
			return jobrunner.JobOutput{
				Summary:   "indexed 42 files",
				Artifacts: []string{"index.manifest.json"},
			}, nil
		})
		return exec
	}

	var stdout, stderr bytes.Buffer
	code := runRunnerCommandIO(
		context.Background(),
		[]string{"exec", "--job", "-"},
		bytes.NewReader(raw),
		&stdout,
		&stderr,
		factory,
	)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%q)", code, stderr.String())
	}

	var res jobrunner.JobResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal stdout JSON: %v", err)
	}
	if res.Summary != "indexed 42 files" || len(res.Artifacts) != 1 || res.Artifacts[0] != "index.manifest.json" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestRunnerCommand_ExecDSNRoleRejection(t *testing.T) {
	deniedDSNs := []string{
		"postgres://postgres:pw@db:5432/buckley",
		"postgres://root:pw@db:5432/buckley",
		"postgres://admin:pw@db:5432/buckley",
		"postgres://buckley_control:pw@db:5432/buckley",
		"postgres://buckley_admin:pw@db:5432/buckley",
		"host=db user=buckley_control dbname=buckley",
	}

	for _, dsn := range deniedDSNs {
		t.Run(dsn, func(t *testing.T) {
			resultFile := filepath.Join(t.TempDir(), "rejected.json")
			handlerCalled := false
			factory := func(opts ...jobrunner.ExecutorOption) *jobrunner.Executor {
				exec := jobrunner.NewExecutor(opts...)
				_ = exec.RegisterFunc(jobrunner.JobReview, func(ctx context.Context, d jobrunner.JobDocument) (jobrunner.JobOutput, error) {
					handlerCalled = true
					return jobrunner.JobOutput{}, nil
				})
				return exec
			}

			var stdout, stderr bytes.Buffer
			code := runRunnerCommandIO(
				context.Background(),
				[]string{"exec", "--job", "-", "--result", resultFile, "--dsn", dsn},
				strings.NewReader(`{"schema":"buckley.job/v1","job_id":"j1","kind":"review","role":"runner"}`),
				&stdout,
				&stderr,
				factory,
			)
			if code == 0 {
				t.Fatalf("expected non-zero exit code for privileged DSN %q", dsn)
			}
			if handlerCalled {
				t.Fatalf("handler must not run when DSN %q is rejected", dsn)
			}

			var res jobrunner.JobResult
			if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
				t.Fatalf("expected structured JSON JobResult on DSN error: %v (stdout=%q)", err, stdout.String())
			}
			if res.Status != jobrunner.StatusFailed || !strings.Contains(res.Error, "disallowed runner database role") {
				t.Fatalf("unexpected failed JobResult: %+v", res)
			}
			if _, statErr := os.Stat(resultFile); statErr != nil {
				t.Fatalf("expected failure manifest written to %s: %v", resultFile, statErr)
			}
		})
	}
}

func TestRunnerCommand_ExecValidationAndErrorModes(t *testing.T) {
	t.Run("missing --job flag", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runRunnerCommandIO(context.Background(), []string{"exec"}, strings.NewReader(""), &stdout, &stderr, nil)
		if code != 2 {
			t.Fatalf("expected exit 2, got %d", code)
		}
	})

	t.Run("invalid job document emits structured failed result", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runRunnerCommandIO(
			context.Background(),
			[]string{"exec", "--job", "-"},
			strings.NewReader(`{"schema":"buckley.job/v1","job_id":"j1","kind":"review","role":"admin"}`),
			&stdout,
			&stderr,
			nil,
		)
		if code == 0 {
			t.Fatal("expected non-zero exit for non-runner role")
		}
		var res jobrunner.JobResult
		if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
			t.Fatalf("unmarshal stdout JSON: %v", err)
		}
		if res.Status != jobrunner.StatusFailed || !strings.Contains(res.Error, `role must be "runner"`) {
			t.Fatalf("unexpected failed result: %+v", res)
		}
	})

	t.Run("handler error and timeout exit codes", func(t *testing.T) {
		errFactory := func(opts ...jobrunner.ExecutorOption) *jobrunner.Executor {
			exec := jobrunner.NewExecutor(opts...)
			_ = exec.RegisterFunc(jobrunner.JobGoalTask, func(ctx context.Context, d jobrunner.JobDocument) (jobrunner.JobOutput, error) {
				return jobrunner.JobOutput{}, errors.New("boom")
			})
			return exec
		}
		var stdout, stderr bytes.Buffer
		code := runRunnerCommandIO(
			context.Background(),
			[]string{"exec", "--job", "-"},
			strings.NewReader(`{"schema":"buckley.job/v1","job_id":"j-err","kind":"goal_task","role":"runner"}`),
			&stdout,
			&stderr,
			errFactory,
		)
		if code != 1 {
			t.Fatalf("expected exit 1, got %d", code)
		}

		timeoutFactory := func(opts ...jobrunner.ExecutorOption) *jobrunner.Executor {
			allOpts := append([]jobrunner.ExecutorOption{jobrunner.WithDefaultTimeout(30 * time.Millisecond)}, opts...)
			exec := jobrunner.NewExecutor(allOpts...)
			_ = exec.RegisterFunc(jobrunner.JobGoalTask, func(ctx context.Context, d jobrunner.JobDocument) (jobrunner.JobOutput, error) {
				<-ctx.Done()
				return jobrunner.JobOutput{}, ctx.Err()
			})
			return exec
		}
		stdout.Reset()
		stderr.Reset()
		code = runRunnerCommandIO(
			context.Background(),
			[]string{"exec", "--job", "-"},
			strings.NewReader(`{"schema":"buckley.job/v1","job_id":"j-to","kind":"goal_task","role":"runner"}`),
			&stdout,
			&stderr,
			timeoutFactory,
		)
		if code != 124 {
			t.Fatalf("expected exit 124 on timeout, got %d", code)
		}
		var res jobrunner.JobResult
		if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
			t.Fatalf("unmarshal timeout result: %v", err)
		}
		if res.Status != jobrunner.StatusTimedOut {
			t.Fatalf("expected timed_out status, got %+v", res)
		}
	})

	t.Run("help and unknown subcommand", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := runRunnerCommandIO(context.Background(), []string{"--help"}, strings.NewReader(""), &stdout, &stderr, nil); code != 0 {
			t.Fatalf("expected exit 0 for --help, got %d", code)
		}
		if code := runRunnerCommandIO(context.Background(), []string{"bogus"}, strings.NewReader(""), &stdout, &stderr, nil); code != 2 {
			t.Fatalf("expected exit 2 for unknown subcommand, got %d", code)
		}
		if code := runRunnerCommandIO(context.Background(), nil, strings.NewReader(""), &stdout, &stderr, nil); code != 2 {
			t.Fatalf("expected exit 2 for missing subcommand, got %d", code)
		}
	})
}

func TestRunnerCommand_TopLevelEntryPoint(t *testing.T) {
	if code := runRunnerCommand([]string{"--help"}); code != 0 {
		t.Fatalf("expected runRunnerCommand(--help) exit 0, got %d", code)
	}
}
