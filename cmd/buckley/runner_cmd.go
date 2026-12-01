package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/durability/jobrunner"
	"m31labs.dev/buckley/pkg/durability/postgres"
)

type runnerExecutorFactory func(opts ...jobrunner.ExecutorOption) *jobrunner.Executor

var runnerNewExecutorFn runnerExecutorFactory = newDefaultRunnerExecutor

// runRunnerCommand handles `buckley runner <exec|schema>` subcommands for
// isolated ephemeral job execution and PostgreSQL DDL emission.
func runRunnerCommand(args []string) int {
	return runRunnerCommandIO(context.Background(), args, os.Stdin, os.Stdout, os.Stderr, runnerNewExecutorFn)
}

func runRunnerCommandIO(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	factory runnerExecutorFactory,
) int {
	if factory == nil {
		factory = newDefaultRunnerExecutor
	}
	if len(args) == 0 {
		printRunnerUsage(stderr)
		return 2
	}

	switch args[0] {
	case "-h", "--help", "help":
		printRunnerUsage(stdout)
		return 0
	case "exec":
		return runRunnerExecCommand(ctx, args[1:], stdin, stdout, stderr, factory)
	case "schema":
		return runRunnerSchemaCommand(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "Error: unknown runner subcommand %q\n", args[0])
		printRunnerUsage(stderr)
		return 2
	}
}

func printRunnerUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: buckley runner <subcommand> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Subcommands:")
	fmt.Fprintln(w, "  exec    --job <path|-> [--result <path>] [--dsn <dsn>]")
	fmt.Fprintln(w, "  schema  [--roles] [--migrations]")
}

func runRunnerExecCommand(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	factory runnerExecutorFactory,
) int {
	fs := flag.NewFlagSet("runner exec", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jobPath := fs.String("job", "", "Path to job manifest JSON file, or '-' to read from stdin")
	resultPath := fs.String("result", "", "Optional path to write atomic JSON JobResult manifest")
	dsn := fs.String("dsn", "", "Optional runner database DSN (validated for least-privilege role separation)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "Error: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if strings.TrimSpace(*jobPath) == "" {
		fmt.Fprintln(stderr, "Error: --job is required (path to job JSON or '-')")
		return 2
	}

	now := time.Now().UTC()
	trimmedDSN := strings.TrimSpace(*dsn)
	if trimmedDSN != "" {
		if err := jobrunner.ValidateRunnerDSN(trimmedDSN); err != nil {
			res := failedJobResult("", "", err, now)
			emitRunnerResult(stdout, stderr, *resultPath, res)
			return res.ExitCode
		}
	}

	var (
		doc jobrunner.JobDocument
		err error
	)
	if strings.TrimSpace(*jobPath) == "-" {
		doc, err = jobrunner.LoadJobDocumentFromReader(stdin)
	} else {
		doc, err = jobrunner.LoadJobDocument(*jobPath)
	}
	if err != nil {
		res := failedJobResult("", "", err, now)
		emitRunnerResult(stdout, stderr, *resultPath, res)
		return res.ExitCode
	}

	opts := make([]jobrunner.ExecutorOption, 0, 2)
	if trimmedDSN != "" {
		opts = append(opts, jobrunner.WithDSN(trimmedDSN))
	}
	if strings.TrimSpace(*resultPath) != "" {
		opts = append(opts, jobrunner.WithResultPath(*resultPath))
	}

	exec := factory(opts...)
	res, execErr := exec.Execute(ctx, doc)
	if writeErr := writeJSONResult(stdout, res); writeErr != nil {
		fmt.Fprintf(stderr, "Error: encode job result: %v\n", writeErr)
		return 1
	}
	if execErr != nil {
		fmt.Fprintf(stderr, "Error: %v\n", execErr)
		if res.ExitCode == 0 {
			return 1
		}
	}
	return res.ExitCode
}

func runRunnerSchemaCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("runner schema", flag.ContinueOnError)
	fs.SetOutput(stderr)
	showRoles := fs.Bool("roles", false, "Print PostgreSQL least-privilege roles DDL")
	showMigrations := fs.Bool("migrations", false, "Print PostgreSQL ADR-0014 migrations DDL")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "Error: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}

	printMigrations := *showMigrations || (!*showRoles && !*showMigrations)
	printRoles := *showRoles || (!*showRoles && !*showMigrations)

	var out strings.Builder
	if printMigrations {
		out.WriteString(strings.TrimRight(postgres.MigrationsDDL(), "\n"))
		out.WriteByte('\n')
	}
	if printMigrations && printRoles {
		out.WriteByte('\n')
	}
	if printRoles {
		out.WriteString(strings.TrimRight(postgres.RolesDDL(), "\n"))
		out.WriteByte('\n')
	}

	if _, err := io.WriteString(stdout, out.String()); err != nil {
		fmt.Fprintf(stderr, "Error: write schema DDL: %v\n", err)
		return 1
	}
	return 0
}

func newDefaultRunnerExecutor(opts ...jobrunner.ExecutorOption) *jobrunner.Executor {
	exec := jobrunner.NewExecutor(opts...)
	for _, kind := range []jobrunner.JobKind{
		jobrunner.JobReview,
		jobrunner.JobReviewFollowup,
		jobrunner.JobIndexRepo,
		jobrunner.JobGoalTask,
	} {
		_ = exec.RegisterFunc(kind, defaultJobHandler)
	}
	return exec
}

func defaultJobHandler(ctx context.Context, doc jobrunner.JobDocument) (jobrunner.JobOutput, error) {
	if err := ctx.Err(); err != nil {
		return jobrunner.JobOutput{}, err
	}
	if doc.Workspace != "" {
		info, err := os.Stat(doc.Workspace)
		if err != nil {
			return jobrunner.JobOutput{}, fmt.Errorf("workspace %s unavailable: %w", doc.Workspace, err)
		}
		if !info.IsDir() {
			return jobrunner.JobOutput{}, fmt.Errorf("workspace %s is not a directory", doc.Workspace)
		}
	}

	var parts []string
	parts = append(parts, fmt.Sprintf("executed %s job %s", doc.Kind, doc.JobID))
	if doc.Repository != "" {
		parts = append(parts, fmt.Sprintf("repo=%s", doc.Repository))
	}
	if doc.PRNumber > 0 {
		parts = append(parts, fmt.Sprintf("pr=#%d", doc.PRNumber))
	}
	if doc.HeadSHA != "" {
		parts = append(parts, fmt.Sprintf("head=%s", doc.HeadSHA))
	}
	return jobrunner.JobOutput{
		Summary: strings.Join(parts, " "),
	}, nil
}

func failedJobResult(jobID string, kind jobrunner.JobKind, err error, started time.Time) jobrunner.JobResult {
	finished := time.Now().UTC()
	return jobrunner.JobResult{
		Schema:     jobrunner.ResultSchemaVersion,
		JobID:      jobID,
		Kind:       kind,
		Status:     jobrunner.StatusFailed,
		ExitCode:   1,
		Error:      err.Error(),
		StartedAt:  started,
		FinishedAt: finished,
		DurationMS: max(0, finished.Sub(started).Milliseconds()),
	}
}

func emitRunnerResult(stdout, stderr io.Writer, resultPath string, res jobrunner.JobResult) {
	if strings.TrimSpace(resultPath) != "" {
		if err := jobrunner.WriteResultAtomic(resultPath, res); err != nil {
			fmt.Fprintf(stderr, "Error: write result manifest: %v\n", err)
		}
	}
	if err := writeJSONResult(stdout, res); err != nil {
		fmt.Fprintf(stderr, "Error: encode job result: %v\n", err)
	}
	if res.Error != "" {
		fmt.Fprintf(stderr, "Error: %s\n", res.Error)
	}
}

func writeJSONResult(w io.Writer, res jobrunner.JobResult) error {
	payload, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	_, err = w.Write(payload)
	return err
}
