package builtin

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// GoalTool exposes `buckley goal` (list/status/report/audit/preflight/
// start) through governed CLI execution. It accepts no raw argv: every
// flag is built from validated, typed parameters matching
// cmd/buckley/goal.go and cmd/buckley/goal_preflight.go:
//
//	goal list                      [--limit]            (limit not exposed)
//	goal status   <run-id>                              (positional)
//	goal report   <run-id>                              (positional)
//	goal audit    <run-id>                              (positional)
//	goal preflight --launch-profile <p> [--workspace d] [--json]
//	goal start    "<statement>"                         (positional)
//
// The `dir` parameter is validated inside the tool workdir and used as
// the child process working directory (and, for preflight, as
// --workspace). `json` maps to the real --json flag on preflight and
// otherwise only enables JSON parsing of stdout.
type GoalTool struct {
	workDirAware
	// Executable overrides the Buckley binary; empty resolves the running
	// binary or a PATH lookup (see resolveBuckleyExecutable).
	Executable string
}

func (t *GoalTool) Name() string { return "goal" }

func (t *GoalTool) Description() string {
	return "Inspect and start durable Buckley goals via `buckley goal`: list goals, show status/report/audit for a run_id, run launch preflight, or start a new goal from a goal statement. Provide run_id for status/report/audit, goal for start, and launch_profile for preflight."
}

func (t *GoalTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action": {
				Type:        "string",
				Description: "Goal subcommand to run.",
				Enum:        []string{"list", "status", "report", "audit", "preflight", "start"},
			},
			"run_id": {
				Type:        "string",
				Description: "Goal run id. Required for status, report, and audit (positional <run-id>).",
			},
			"goal": {
				Type:        "string",
				Description: "Goal statement. Required for start (positional statement).",
			},
			"dir": {
				Type:        "string",
				Description: "Workdir-relative directory for the CLI invocation (child working directory; --workspace for preflight).",
			},
			"json": {
				Type:        "boolean",
				Description: "Preflight: emit JSON (--json). Other actions: parse stdout as JSON when possible.",
			},
			"launch_profile": {
				Type:        "string",
				Description: "Preflight only: launch profile. Required for preflight (--launch-profile).",
				Enum:        []string{"gsxmail", "gosx", "tqwebp"},
			},
			"timeout_seconds": {
				Type:        "integer",
				Description: "Timeout for the buckley CLI invocation itself in seconds (overrides the default).",
			},
		},
		Required: []string{"action"},
	}
}

func (t *GoalTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *GoalTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	workDir, executable := "", ""
	if t != nil {
		workDir = t.currentWorkDir()
		executable = t.Executable
	}
	args, parseJSON, runWorkDir, err := buildGoalArgs(params, workDir)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	opts := buckleyCLIRunOptions{
		Executable: executable,
		WorkDir:    runWorkDir,
		Args:       args,
		ParseJSON:  parseJSON,
	}
	if t != nil {
		opts.Env = t.currentEnv()
		opts.MaxOutputBytes = t.currentMaxOutputBytes()
	}
	if raw, ok := params["timeout_seconds"]; ok && raw != nil {
		secs, err := positiveIntParameter("timeout_seconds", raw)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		opts.Timeout = time.Duration(secs) * time.Second
	}
	return runBuckleyCLI(ctx, opts)
}

var goalActions = map[string]bool{
	"list": true, "status": true, "report": true,
	"audit": true, "preflight": true, "start": true,
}

// buildGoalArgs validates params and builds the argv for
// `buckley goal <action> ...`, returning the effective child workdir
// (the validated `dir` override, or workDir itself). Positional values
// beginning with "-" are rejected; flag values use --flag=value form.
func buildGoalArgs(params map[string]any, workDir string) ([]string, bool, string, error) {
	action := strings.ToLower(strings.TrimSpace(getStringParam(params, "action")))
	if action == "" {
		return nil, false, "", fmt.Errorf("action is required (list, status, report, audit, preflight, start)")
	}
	if !goalActions[action] {
		return nil, false, "", fmt.Errorf("invalid action %q (want list, status, report, audit, preflight, or start)", action)
	}
	args := []string{"goal", action}
	parseJSON := false

	runWorkDir := workDir
	resolvedDir := ""
	if dir := strings.TrimSpace(getStringParam(params, "dir")); dir != "" {
		resolved, err := validateWorkDirRelativePath(workDir, dir)
		if err != nil {
			return nil, false, "", fmt.Errorf("invalid dir: %w", err)
		}
		resolvedDir = resolved
		runWorkDir = resolved
	}

	jsonFlag, _, err := experimentBoolParam(params, "json")
	if err != nil {
		return nil, false, "", err
	}

	runID := strings.TrimSpace(getStringParam(params, "run_id"))
	if runID != "" {
		if err := validateGoalOpsPositional("run_id", runID); err != nil {
			return nil, false, "", err
		}
	}

	switch action {
	case "list":
		// `goal list` takes no positional; --limit exists but is not
		// exposed by this tool's parameter surface.
		if jsonFlag {
			parseJSON = true
		}
	case "status", "report", "audit":
		if runID == "" {
			return nil, false, "", fmt.Errorf("run_id is required for %s", action)
		}
		args = append(args, runID)
		if jsonFlag {
			parseJSON = true
		}
	case "preflight":
		// Real CLI: `goal preflight --launch-profile <p> [--workspace d] [--json]`
		profile := strings.ToLower(strings.TrimSpace(getStringParam(params, "launch_profile")))
		switch profile {
		case "gsxmail", "gosx", "tqwebp":
		case "":
			return nil, false, "", fmt.Errorf("launch_profile is required for preflight (gsxmail, gosx, or tqwebp)")
		default:
			return nil, false, "", fmt.Errorf("invalid launch_profile %q (want gsxmail, gosx, or tqwebp)", profile)
		}
		args = append(args, "--launch-profile="+profile)
		if resolvedDir != "" {
			args = append(args, "--workspace="+resolvedDir)
		}
		if jsonFlag {
			args = append(args, "--json")
			parseJSON = true
		}
	case "start":
		goal := strings.TrimSpace(getStringParam(params, "goal"))
		if goal == "" {
			return nil, false, "", fmt.Errorf("goal is required for start")
		}
		if err := validateGoalOpsPositional("goal", goal); err != nil {
			return nil, false, "", err
		}
		args = append(args, goal)
		if jsonFlag {
			parseJSON = true
		}
	}
	return args, parseJSON, runWorkDir, nil
}

// BuckleyOpsTool exposes read/maintenance Buckley CLI surfaces through
// governed CLI execution, matching cmd/buckley/doctor.go (doctor
// defaults to the config check), cmd/buckley/models_refresh.go
// (models refresh), cmd/buckley/session_export.go (session), cmd/
// buckley/hunt.go (--dir/--limit/--min-severity), and cmd/buckley/
// dream.go (--dir/--ideas/--plan). It accepts no raw argv.
type BuckleyOpsTool struct {
	workDirAware
	// Executable overrides the Buckley binary; empty resolves the running
	// binary or a PATH lookup (see resolveBuckleyExecutable).
	Executable string
}

func (t *BuckleyOpsTool) Name() string { return "buckley_ops" }

func (t *BuckleyOpsTool) Description() string {
	return "Run Buckley operational CLI surfaces via `buckley doctor`, `buckley models refresh`, `buckley session list`, `buckley hunt`, or `buckley dream`. Optional dir selects the scan root for hunt/dream; limit/min_severity tune hunt; ideas/plan extend dream; dry_run previews a models refresh."
}

func (t *BuckleyOpsTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action": {
				Type:        "string",
				Description: "Operational subcommand to run.",
				Enum:        []string{"doctor", "models", "sessions", "hunt", "dream"},
			},
			"dir": {
				Type:        "string",
				Description: "Workdir-relative directory to scan (hunt/dream --dir); for other actions, the child working directory.",
			},
			"json": {
				Type:        "boolean",
				Description: "Parse stdout as JSON when possible (none of these subcommands emit a --json flag).",
			},
			"limit": {
				Type:        "integer",
				Description: "Hunt only: maximum suggestions to show (--limit, default 10).",
			},
			"min_severity": {
				Type:        "integer",
				Description: "Hunt only: minimum severity level 1-10 (--min-severity, default 1).",
			},
			"ideas": {
				Type:        "boolean",
				Description: "Dream only: generate improvement ideas (--ideas).",
			},
			"plan": {
				Type:        "boolean",
				Description: "Dream only: generate a prioritized improvement plan (--plan).",
			},
			"dry_run": {
				Type:        "boolean",
				Description: "Models only: preview the catalog merge without writing the cache (--dry-run).",
			},
			"timeout_seconds": {
				Type:        "integer",
				Description: "Timeout for the buckley CLI invocation itself in seconds (overrides the default).",
			},
		},
		Required: []string{"action"},
	}
}

func (t *BuckleyOpsTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *BuckleyOpsTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	workDir, executable := "", ""
	if t != nil {
		workDir = t.currentWorkDir()
		executable = t.Executable
	}
	args, parseJSON, runWorkDir, err := buildBuckleyOpsArgs(params, workDir)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	opts := buckleyCLIRunOptions{
		Executable: executable,
		WorkDir:    runWorkDir,
		Args:       args,
		ParseJSON:  parseJSON,
	}
	if t != nil {
		opts.Env = t.currentEnv()
		opts.MaxOutputBytes = t.currentMaxOutputBytes()
	}
	if raw, ok := params["timeout_seconds"]; ok && raw != nil {
		secs, err := positiveIntParameter("timeout_seconds", raw)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		opts.Timeout = time.Duration(secs) * time.Second
	}
	return runBuckleyCLI(ctx, opts)
}

var buckleyOpsActions = map[string]bool{
	"doctor": true, "models": true, "sessions": true,
	"hunt": true, "dream": true,
}

// buildBuckleyOpsArgs validates params and builds the argv for the
// selected operational subcommand, returning the effective child
// workdir (the validated `dir` override, or workDir itself).
func buildBuckleyOpsArgs(params map[string]any, workDir string) ([]string, bool, string, error) {
	action := strings.ToLower(strings.TrimSpace(getStringParam(params, "action")))
	if action == "" {
		return nil, false, "", fmt.Errorf("action is required (doctor, models, sessions, hunt, dream)")
	}
	if !buckleyOpsActions[action] {
		return nil, false, "", fmt.Errorf("invalid action %q (want doctor, models, sessions, hunt, or dream)", action)
	}

	runWorkDir := workDir
	var args []string
	switch action {
	case "doctor":
		// Bare `doctor` defaults to the config check in the real CLI.
		args = []string{"doctor", "check"}
	case "models":
		// The only real models subcommand is `models refresh`.
		args = []string{"models", "refresh"}
	case "sessions":
		args = []string{"session", "list"}
	case "hunt":
		args = []string{"hunt"}
	case "dream":
		args = []string{"dream"}
	}

	// dir: --dir flag for hunt/dream, child workdir otherwise.
	if dir := strings.TrimSpace(getStringParam(params, "dir")); dir != "" {
		resolved, err := validateWorkDirRelativePath(workDir, dir)
		if err != nil {
			return nil, false, "", fmt.Errorf("invalid dir: %w", err)
		}
		runWorkDir = resolved
		if action == "hunt" || action == "dream" {
			args = append(args, "--dir="+resolved)
		}
	}

	parseJSON := false
	if jsonFlag, _, err := experimentBoolParam(params, "json"); err != nil {
		return nil, false, "", err
	} else if jsonFlag {
		parseJSON = true
	}

	switch action {
	case "hunt":
		if raw, ok := params["limit"]; ok && raw != nil {
			n, err := positiveIntParameter("limit", raw)
			if err != nil {
				return nil, false, "", err
			}
			args = append(args, "--limit="+strconv.Itoa(n))
		}
		if raw, ok := params["min_severity"]; ok && raw != nil {
			n, err := positiveIntParameter("min_severity", raw)
			if err != nil {
				return nil, false, "", err
			}
			if n < 1 || n > 10 {
				return nil, false, "", fmt.Errorf("min_severity parameter must be between 1 and 10")
			}
			args = append(args, "--min-severity="+strconv.Itoa(n))
		}
	case "dream":
		if b, _, err := experimentBoolParam(params, "ideas"); err != nil {
			return nil, false, "", err
		} else if b {
			args = append(args, "--ideas")
		}
		if b, _, err := experimentBoolParam(params, "plan"); err != nil {
			return nil, false, "", err
		} else if b {
			args = append(args, "--plan")
		}
	case "models":
		if b, _, err := experimentBoolParam(params, "dry_run"); err != nil {
			return nil, false, "", err
		} else if b {
			args = append(args, "--dry-run")
		}
	}
	return args, parseJSON, runWorkDir, nil
}

func validateGoalOpsPositional(field, value string) error {
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("%s cannot contain NUL", field)
	}
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s %q must not start with \"-\"", field, value)
	}
	return nil
}
