package jobrunner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validJobDoc() JobDocument {
	return JobDocument{
		Schema:         SchemaVersion,
		JobID:          "job-review-42",
		Kind:           JobReview,
		Repository:     "m31labs/buckley",
		Workspace:      "/workspace/repo",
		PRNumber:       42,
		BaseSHA:        "abc1234",
		HeadSHA:        "def5678",
		Prompt:         "Review PR #42",
		TimeoutSeconds: 60,
		Metadata:       map[string]string{"trigger": "webhook"},
		Role:           RoleRunner,
	}
}

func TestValidateJobDocument_Table(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*JobDocument)
		wantErr string
	}{
		{
			name:   "valid review job",
			mutate: func(d *JobDocument) {},
		},
		{
			name: "valid review followup",
			mutate: func(d *JobDocument) {
				d.Kind = JobReviewFollowup
			},
		},
		{
			name: "valid index repo",
			mutate: func(d *JobDocument) {
				d.Kind = JobIndexRepo
				d.PRNumber = 0
			},
		},
		{
			name: "valid goal task minimal",
			mutate: func(d *JobDocument) {
				*d = JobDocument{
					Schema: SchemaVersion,
					JobID:  "goal-1",
					Kind:   JobGoalTask,
					Role:   RoleRunner,
				}
			},
		},
		{
			name: "unknown schema rejected",
			mutate: func(d *JobDocument) {
				d.Schema = "buckley.job/v2"
			},
			wantErr: "unsupported schema",
		},
		{
			name: "empty schema rejected",
			mutate: func(d *JobDocument) {
				d.Schema = ""
			},
			wantErr: "unsupported schema",
		},
		{
			name: "unknown kind rejected",
			mutate: func(d *JobDocument) {
				d.Kind = JobKind("deploy_prod")
			},
			wantErr: "unsupported job kind",
		},
		{
			name: "missing job_id rejected",
			mutate: func(d *JobDocument) {
				d.JobID = "   "
			},
			wantErr: "job_id is required",
		},
		{
			name: "job_id traversal rejected",
			mutate: func(d *JobDocument) {
				d.JobID = "../escape"
			},
			wantErr: "forbidden characters",
		},
		{
			name: "non-runner role rejected",
			mutate: func(d *JobDocument) {
				d.Role = "control"
			},
			wantErr: `role must be "runner"`,
		},
		{
			name: "empty role rejected",
			mutate: func(d *JobDocument) {
				d.Role = ""
			},
			wantErr: `role must be "runner"`,
		},
		{
			name: "workspace unix traversal rejected",
			mutate: func(d *JobDocument) {
				d.Workspace = "/workspace/../../etc/passwd"
			},
			wantErr: "path traversal",
		},
		{
			name: "workspace windows traversal rejected",
			mutate: func(d *JobDocument) {
				d.Workspace = `foo\..\bar`
			},
			wantErr: "path traversal",
		},
		{
			name: "repository traversal rejected",
			mutate: func(d *JobDocument) {
				d.Repository = "org/../../secret"
			},
			wantErr: "path traversal",
		},
		{
			name: "repository absolute path rejected",
			mutate: func(d *JobDocument) {
				d.Repository = "/etc/shadow"
			},
			wantErr: "absolute path",
		},
		{
			name: "repository file scheme rejected",
			mutate: func(d *JobDocument) {
				d.Repository = "file:///etc/passwd"
			},
			wantErr: "file scheme",
		},
		{
			name: "negative timeout rejected",
			mutate: func(d *JobDocument) {
				d.TimeoutSeconds = -5
			},
			wantErr: "timeout_seconds",
		},
		{
			name: "negative pr_number rejected",
			mutate: func(d *JobDocument) {
				d.PRNumber = -1
			},
			wantErr: "pr_number",
		},
		{
			name: "git rev range injection rejected",
			mutate: func(d *JobDocument) {
				d.HeadSHA = "--upload-pack=evil"
			},
			wantErr: "head_sha",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc := validJobDoc()
			tc.mutate(&doc)
			err := ValidateJobDocument(doc)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected valid document, got error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !errors.Is(err, ErrInvalidJobDocument) {
				t.Fatalf("expected ErrInvalidJobDocument, got %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}

func TestParseJobDocument_UnknownFieldRejected(t *testing.T) {
	raw := []byte(`{"schema":"buckley.job/v1","job_id":"j1","kind":"review","role":"runner","extra":true}`)
	_, err := ParseJobDocument(raw)
	if !errors.Is(err, ErrInvalidJobDocument) {
		t.Fatalf("expected ErrInvalidJobDocument for unknown field, got %v", err)
	}
}

func TestValidateRunnerDSN_RoleSeparation(t *testing.T) {
	tests := []struct {
		name    string
		dsn     string
		wantErr bool
	}{
		{
			name:    "postgres buckley_runner URL allowed",
			dsn:     "postgres://buckley_runner:secret@db.internal:5432/buckley?sslmode=require",
			wantErr: false,
		},
		{
			name:    "postgresql buckley_runner URL allowed",
			dsn:     "postgresql://buckley_runner:secret@db.internal:5432/buckley",
			wantErr: false,
		},
		{
			name:    "postgres conninfo buckley_runner allowed",
			dsn:     "host=db.internal port=5432 user=buckley_runner password='s e c r e t' dbname=buckley sslmode=require",
			wantErr: false,
		},
		{
			name:    "postgres superuser postgres rejected",
			dsn:     "postgres://postgres:secret@db.internal:5432/buckley",
			wantErr: true,
		},
		{
			name:    "postgres superuser uppercase POSTGRES rejected",
			dsn:     "postgres://POSTGRES:secret@db.internal:5432/buckley",
			wantErr: true,
		},
		{
			name:    "postgres root rejected",
			dsn:     "postgres://root:secret@db.internal:5432/buckley",
			wantErr: true,
		},
		{
			name:    "postgres admin rejected",
			dsn:     "postgres://admin:secret@db.internal:5432/buckley",
			wantErr: true,
		},
		{
			name:    "postgres buckley_control rejected",
			dsn:     "postgres://buckley_control:secret@db.internal:5432/buckley",
			wantErr: true,
		},
		{
			name:    "postgres buckley_admin rejected",
			dsn:     "postgres://buckley_admin:secret@db.internal:5432/buckley",
			wantErr: true,
		},
		{
			name:    "postgres conninfo buckley_control rejected",
			dsn:     "host=localhost user='buckley_control' dbname=buckley",
			wantErr: true,
		},
		{
			name:    "postgres query param user escalation rejected",
			dsn:     "postgres://buckley_runner:pw@localhost/buckley?user=postgres",
			wantErr: true,
		},
		{
			name:    "postgres options role override rejected",
			dsn:     "postgres://buckley_runner:pw@localhost/buckley?options=-c%20role=buckley_control",
			wantErr: true,
		},
		{
			name:    "postgres conninfo options session_authorization rejected",
			dsn:     "host=localhost user=buckley_runner options='-c session_authorization=postgres' dbname=buckley",
			wantErr: true,
		},
		{
			name:    "postgres missing user rejected fail-closed",
			dsn:     "postgres://db.internal:5432/buckley",
			wantErr: true,
		},
		{
			name:    "sqlite file path allowed",
			dsn:     "sqlite:///var/lib/buckley/runner.db",
			wantErr: false,
		},
		{
			name:    "sqlite memory allowed",
			dsn:     ":memory:",
			wantErr: false,
		},
		{
			name:    "sqlite with runner role allowed",
			dsn:     "file:/tmp/runner.sqlite?role=buckley_runner",
			wantErr: false,
		},
		{
			name:    "sqlite with control role rejected",
			dsn:     "file:/tmp/runner.sqlite?role=buckley_control",
			wantErr: true,
		},
		{
			name:    "sqlite with postgres user rejected",
			dsn:     "sqlite://postgres@localhost/tmp/runner.sqlite",
			wantErr: true,
		},
		{
			name:    "sqlite traversal path rejected",
			dsn:     "file:/tmp/../etc/runner.sqlite",
			wantErr: true,
		},
		{
			name:    "empty DSN rejected",
			dsn:     "   ",
			wantErr: true,
		},
		{
			name:    "unrecognized scheme rejected",
			dsn:     "mysql://buckley_runner:pw@localhost/buckley",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRunnerDSN(tc.dsn)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for DSN %q, got nil", tc.dsn)
				}
				if !errors.Is(err, ErrDisallowedDBRole) {
					t.Fatalf("expected ErrDisallowedDBRole, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected DSN %q to be allowed, got error: %v", tc.dsn, err)
			}
		})
	}
}

func TestStrictRunnerRolePolicy_RejectsArbitraryRole(t *testing.T) {
	policy := StrictRunnerRolePolicy()
	if err := policy.ValidateRunnerDSN("postgres://buckley_runner:pw@db/buckley"); err != nil {
		t.Fatalf("expected buckley_runner allowed, got %v", err)
	}
	if err := policy.ValidateRunnerDSN("postgres://custom_worker:pw@db/buckley"); !errors.Is(err, ErrDisallowedDBRole) {
		t.Fatalf("expected arbitrary role rejected under strict policy, got %v", err)
	}
}

func TestExecutor_ExecuteSuccessAndAtomicManifest(t *testing.T) {
	resultPath := filepath.Join(t.TempDir(), "nested", "result.json")
	clockTicks := []time.Time{
		time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 1, 10, 0, 1, 250000000, time.UTC),
	}
	tick := 0
	exec := NewExecutor(
		WithResultPath(resultPath),
		WithDSN("postgres://buckley_runner:pw@db.internal:5432/buckley"),
		WithClock(func() time.Time {
			ts := clockTicks[tick]
			if tick < len(clockTicks)-1 {
				tick++
			}
			return ts
		}),
	)

	if err := exec.RegisterFunc(JobReview, func(ctx context.Context, doc JobDocument) (JobOutput, error) {
		return JobOutput{
			Summary:   "reviewed PR #42 cleanly",
			Artifacts: []string{"review.json"},
		}, nil
	}); err != nil {
		t.Fatalf("RegisterFunc failed: %v", err)
	}

	doc := validJobDoc()
	res, err := exec.Execute(context.Background(), doc)
	if err != nil {
		t.Fatalf("Execute returned unexpected error: %v", err)
	}
	if res.Schema != ResultSchemaVersion || res.Status != StatusSucceeded || res.ExitCode != 0 {
		t.Fatalf("unexpected JobResult: %+v", res)
	}
	if res.DurationMS != 1250 {
		t.Fatalf("expected duration 1250ms, got %d", res.DurationMS)
	}
	if res.Summary != "reviewed PR #42 cleanly" || len(res.Artifacts) != 1 || res.Artifacts[0] != "review.json" {
		t.Fatalf("unexpected output fields: %+v", res)
	}

	raw, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read atomic manifest: %v", err)
	}
	var persisted JobResult
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("unmarshal persisted manifest: %v", err)
	}
	if persisted.JobID != doc.JobID || persisted.Status != StatusSucceeded || persisted.DurationMS != 1250 {
		t.Fatalf("persisted manifest mismatch: %+v", persisted)
	}

	// Single-execution enforcement: a second Execute must fail closed and not overwrite the manifest.
	res2, err2 := exec.Execute(context.Background(), doc)
	if !errors.Is(err2, ErrAlreadyExecuted) {
		t.Fatalf("expected ErrAlreadyExecuted on second Execute, got %v", err2)
	}
	if res2.Status != StatusFailed || res2.ExitCode == 0 {
		t.Fatalf("expected failed JobResult on second Execute, got %+v", res2)
	}
	rawAfter, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("re-read manifest: %v", err)
	}
	if string(rawAfter) != string(raw) {
		t.Fatalf("second Execute clobbered original result manifest")
	}
}

func TestExecutor_TimeoutPanicCancelAndDSNEnforcement(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		resultPath := filepath.Join(t.TempDir(), "timeout.json")
		exec := NewExecutor(
			WithDefaultTimeout(40*time.Millisecond),
			WithResultPath(resultPath),
		)
		if err := exec.RegisterFunc(JobGoalTask, func(ctx context.Context, doc JobDocument) (JobOutput, error) {
			<-ctx.Done()
			return JobOutput{}, ctx.Err()
		}); err != nil {
			t.Fatal(err)
		}

		doc := validJobDoc()
		doc.Kind = JobGoalTask
		doc.TimeoutSeconds = 0

		res, err := exec.Execute(context.Background(), doc)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
		if res.Status != StatusTimedOut || res.ExitCode != 124 {
			t.Fatalf("expected timed_out/124, got %+v", res)
		}
		if _, statErr := os.Stat(resultPath); statErr != nil {
			t.Fatalf("expected manifest written on timeout: %v", statErr)
		}
	})

	t.Run("panic recovery", func(t *testing.T) {
		resultPath := filepath.Join(t.TempDir(), "panic.json")
		exec := NewExecutor(WithResultPath(resultPath))
		if err := exec.RegisterFunc(JobIndexRepo, func(ctx context.Context, doc JobDocument) (JobOutput, error) {
			panic("boom")
		}); err != nil {
			t.Fatal(err)
		}

		doc := validJobDoc()
		doc.Kind = JobIndexRepo

		res, err := exec.Execute(context.Background(), doc)
		if err == nil || !strings.Contains(err.Error(), "panicked: boom") {
			t.Fatalf("expected panic error, got %v", err)
		}
		if res.Status != StatusFailed || res.ExitCode != 1 {
			t.Fatalf("expected failed/1 on panic, got %+v", res)
		}
		if _, statErr := os.Stat(resultPath); statErr != nil {
			t.Fatalf("expected manifest written on panic: %v", statErr)
		}
	})

	t.Run("context cancel", func(t *testing.T) {
		exec := NewExecutor()
		if err := exec.RegisterFunc(JobReview, func(ctx context.Context, doc JobDocument) (JobOutput, error) {
			<-ctx.Done()
			return JobOutput{}, ctx.Err()
		}); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		res, err := exec.Execute(ctx, validJobDoc())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if res.Status != StatusCanceled || res.ExitCode != 130 {
			t.Fatalf("expected canceled/130, got %+v", res)
		}
	})

	t.Run("disallowed DSN blocks handler", func(t *testing.T) {
		called := false
		exec := NewExecutor(WithDSN("postgres://buckley_control:pw@db/buckley"))
		if err := exec.RegisterFunc(JobReview, func(ctx context.Context, doc JobDocument) (JobOutput, error) {
			called = true
			return JobOutput{}, nil
		}); err != nil {
			t.Fatal(err)
		}

		res, err := exec.Execute(context.Background(), validJobDoc())
		if !errors.Is(err, ErrDisallowedDBRole) {
			t.Fatalf("expected ErrDisallowedDBRole, got %v", err)
		}
		if called {
			t.Fatalf("handler must not execute when DSN role validation fails")
		}
		if res.Status != StatusFailed || res.ExitCode != 1 {
			t.Fatalf("expected failed/1, got %+v", res)
		}
	})
}
