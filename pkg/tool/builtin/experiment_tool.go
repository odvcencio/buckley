package builtin

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ExperimentTool exposes `buckley experiment` (list/show/compare/diff/
// profile/run) through governed CLI execution. It accepts no raw argv:
// every flag is built from validated, typed parameters matching
// cmd/buckley/experiment.go and experiment_profile.go.
type ExperimentTool struct {
	workDirAware
	// Executable overrides the Buckley binary; empty resolves the running
	// binary or a PATH lookup (see resolveBuckleyExecutable).
	Executable string
}

func (t *ExperimentTool) Name() string { return "experiment" }

func (t *ExperimentTool) Description() string {
	return "Inspect and run Buckley experiments via `buckley experiment`: list, show, compare (offline snapshot), diff, profile, or run model variants for a prompt. Provide action-specific parameters (id for show/diff/profile, snapshot for compare, name/prompt/models for run)."
}

func (t *ExperimentTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action": {
				Type:        "string",
				Description: "Experiment subcommand to run.",
				Enum:        []string{"list", "show", "compare", "diff", "profile", "run"},
			},
			"id": {
				Type:        "string",
				Description: "Experiment id or name. Required for show, diff, and profile; for compare it is accepted as an alias for snapshot.",
			},
			"snapshot": {
				Type:        "string",
				Description: "Experiment snapshot JSON file (workdir-relative or absolute inside the workdir). Required for compare (--snapshot).",
			},
			"name": {
				Type:        "string",
				Description: "Experiment name. Required for run (positional name argument).",
			},
			"prompt": {
				Type:        "string",
				Description: "Task prompt. Required for run (--prompt).",
			},
			"models": {
				Type:        "array",
				Description: "Model ids to compare. Required for run; each emitted as a repeatable --model flag.",
				Items:       &PropertySchema{Type: "string"},
			},
			"model": {
				Type:        "string",
				Description: "Single model id for run; appended to models when both are given.",
			},
			"criteria": {
				Type:        "array",
				Description: "Success criteria for run as type:target entries (test_pass, file_exists, contains, command, manual), emitted as repeatable --criteria flags.",
				Items:       &PropertySchema{Type: "string"},
			},
			"status": {
				Type:        "string",
				Description: "List filter: pending, running, completed, failed, or cancelled.",
				Enum:        []string{"pending", "running", "completed", "failed", "cancelled"},
			},
			"limit": {
				Type:        "integer",
				Description: "Maximum experiments to list (list only, default 20).",
			},
			"format": {
				Type:        "string",
				Description: "Show output format.",
				Enum:        []string{"auto", "terminal", "markdown", "compact", "json"},
			},
			"show_output": {
				Type:        "boolean",
				Description: "Diff only: show full output comparison (--output).",
			},
			"max_output": {
				Type:        "integer",
				Description: "Diff only: maximum output length per variant (--max-output, default 500).",
			},
			"version": {
				Type:        "string",
				Description: "Profile only: immutable profile version (default experiment-<id>).",
			},
			"class": {
				Type:        "string",
				Description: "Profile only: model class override.",
				Enum:        []string{"auto", "weak", "balanced", "frontier"},
			},
			"dry_run": {
				Type:        "boolean",
				Description: "Profile only: preview profiles without storing them (--dry-run).",
			},
			"json": {
				Type:        "boolean",
				Description: "Profile only: print profiles as JSON (--json); also forces JSON parsing of stdout.",
			},
			"timeout": {
				Type:        "string",
				Description: "Run only: per-variant timeout duration such as 30s or 5m (--timeout).",
			},
			"max_concurrent": {
				Type:        "integer",
				Description: "Run only: maximum concurrent variants (--max-concurrent).",
			},
			"timeout_seconds": {
				Type:        "integer",
				Description: "Timeout for the buckley CLI invocation itself in seconds (overrides the default; run defaults to 30 minutes).",
			},
		},
		Required: []string{"action"},
	}
}

func (t *ExperimentTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *ExperimentTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	workDir := ""
	executable := ""
	if t != nil {
		workDir = t.currentWorkDir()
		executable = t.Executable
	}
	args, parseJSON, err := buildExperimentArgs(params, workDir)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	opts := buckleyCLIRunOptions{
		Executable: executable,
		WorkDir:    workDir,
		Env:        tEnv(t),
		Args:       args,
		ParseJSON:  parseJSON,
	}
	if t != nil {
		opts.MaxOutputBytes = t.currentMaxOutputBytes()
	}
	if raw, ok := params["timeout_seconds"]; ok && raw != nil {
		secs, err := positiveIntParameter("timeout_seconds", raw)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		opts.Timeout = time.Duration(secs) * time.Second
	} else if args[1] == "run" {
		// Experiment runs spawn variants/worktrees and outlive the
		// generic 2-minute CLI default.
		opts.Timeout = 30 * time.Minute
	}
	return runBuckleyCLI(ctx, opts)
}

func tEnv(t *ExperimentTool) map[string]string {
	if t == nil {
		return nil
	}
	return t.currentEnv()
}

var experimentActions = map[string]bool{
	"list": true, "show": true, "compare": true,
	"diff": true, "profile": true, "run": true,
}

// buildExperimentArgs validates params and builds the argv for
// `buckley experiment <action> ...`. Flag values are emitted in
// --flag=value form so values beginning with "-" cannot be reinterpreted
// as flags; positional identifiers beginning with "-" are rejected.
func buildExperimentArgs(params map[string]any, workDir string) ([]string, bool, error) {
	action := strings.ToLower(strings.TrimSpace(getStringParam(params, "action")))
	if action == "" {
		return nil, false, fmt.Errorf("action is required (list, show, compare, diff, profile, run)")
	}
	if !experimentActions[action] {
		return nil, false, fmt.Errorf("invalid action %q (want list, show, compare, diff, profile, or run)", action)
	}
	args := []string{"experiment", action}
	parseJSON := false

	// Shared field validation (only emitted for the relevant action).
	id := strings.TrimSpace(getStringParam(params, "id"))
	if err := validateExperimentPositional("id", id); err != nil && id != "" {
		return nil, false, err
	}

	switch action {
	case "list":
		if status := strings.ToLower(strings.TrimSpace(getStringParam(params, "status"))); status != "" {
			switch status {
			case "pending", "running", "completed", "failed", "cancelled":
			default:
				return nil, false, fmt.Errorf("invalid status %q (want pending, running, completed, failed, or cancelled)", status)
			}
			args = append(args, "--status="+status)
		}
		if raw, ok := params["limit"]; ok && raw != nil {
			limit, err := positiveIntParameter("limit", raw)
			if err != nil {
				return nil, false, err
			}
			args = append(args, "--limit="+strconv.Itoa(limit))
		}

	case "show":
		if id == "" {
			return nil, false, fmt.Errorf("id is required for show")
		}
		args = append(args, id)
		if format := strings.ToLower(strings.TrimSpace(getStringParam(params, "format"))); format != "" {
			switch format {
			case "auto", "terminal", "markdown", "compact", "json":
			default:
				return nil, false, fmt.Errorf("invalid format %q (want auto, terminal, markdown, compact, or json)", format)
			}
			args = append(args, "--format="+format)
			if format == "json" {
				parseJSON = true
			}
		}

	case "compare":
		// Real CLI: `experiment compare --snapshot <file>` (offline).
		snapshot := strings.TrimSpace(getStringParam(params, "snapshot"))
		if snapshot == "" {
			snapshot = id // id accepted as alias for the snapshot path
		}
		if snapshot == "" {
			return nil, false, fmt.Errorf("snapshot is required for compare")
		}
		resolved, err := validateWorkDirRelativePath(workDir, snapshot)
		if err != nil {
			return nil, false, fmt.Errorf("invalid snapshot path: %w", err)
		}
		args = append(args, "--snapshot="+resolved)
		parseJSON = true // compare always emits JSON

	case "diff":
		if id == "" {
			return nil, false, fmt.Errorf("id is required for diff")
		}
		args = append(args, id)
		if b, present, err := experimentBoolParam(params, "show_output"); err != nil {
			return nil, false, err
		} else if present && b {
			args = append(args, "--output")
		}
		if raw, ok := params["max_output"]; ok && raw != nil {
			n, err := nonNegativeIntParameter("max_output", raw)
			if err != nil {
				return nil, false, err
			}
			args = append(args, "--max-output="+strconv.Itoa(n))
		}

	case "profile":
		if id == "" {
			return nil, false, fmt.Errorf("id is required for profile")
		}
		args = append(args, id)
		if version := strings.TrimSpace(getStringParam(params, "version")); version != "" {
			if err := validateExperimentNoFlagLike("version", version); err != nil {
				return nil, false, err
			}
			args = append(args, "--version="+version)
		}
		if class := strings.ToLower(strings.TrimSpace(getStringParam(params, "class"))); class != "" {
			switch class {
			case "auto", "weak", "balanced", "frontier":
			default:
				return nil, false, fmt.Errorf("invalid class %q (want auto, weak, balanced, or frontier)", class)
			}
			args = append(args, "--class="+class)
		}
		if b, present, err := experimentBoolParam(params, "dry_run"); err != nil {
			return nil, false, err
		} else if present && b {
			args = append(args, "--dry-run")
		}
		if b, present, err := experimentBoolParam(params, "json"); err != nil {
			return nil, false, err
		} else if present && b {
			args = append(args, "--json")
			parseJSON = true
		}

	case "run":
		name := strings.TrimSpace(getStringParam(params, "name"))
		if err := validateExperimentPositional("name", name); err != nil {
			return nil, false, err
		}
		if name == "" {
			return nil, false, fmt.Errorf("name is required for run")
		}
		prompt := strings.TrimSpace(getStringParam(params, "prompt"))
		if prompt == "" {
			return nil, false, fmt.Errorf("prompt is required for run")
		}
		models, err := experimentStringListParam(params, "models")
		if err != nil {
			return nil, false, err
		}
		if model := strings.TrimSpace(getStringParam(params, "model")); model != "" {
			models = append(models, model)
		}
		if len(models) == 0 {
			return nil, false, fmt.Errorf("models is required for run (at least one model)")
		}
		for _, m := range models {
			if err := validateExperimentNoFlagLike("models", m); err != nil {
				return nil, false, err
			}
		}
		criteria, err := experimentStringListParam(params, "criteria")
		if err != nil {
			return nil, false, err
		}
		for _, c := range criteria {
			if err := validateExperimentCriterion(c); err != nil {
				return nil, false, err
			}
		}
		// Positional name first (CLI extracts it before flag parsing),
		// then =-form flags.
		args = append(args, name, "--prompt="+prompt)
		for _, m := range models {
			args = append(args, "--model="+m)
		}
		for _, c := range criteria {
			args = append(args, "--criteria="+c)
		}
		if timeout := strings.TrimSpace(getStringParam(params, "timeout")); timeout != "" {
			d, err := time.ParseDuration(timeout)
			if err != nil || d <= 0 {
				return nil, false, fmt.Errorf("invalid timeout %q (want a positive duration such as 30s or 5m)", timeout)
			}
			args = append(args, "--timeout="+d.String())
		}
		if raw, ok := params["max_concurrent"]; ok && raw != nil {
			n, err := positiveIntParameter("max_concurrent", raw)
			if err != nil {
				return nil, false, err
			}
			args = append(args, "--max-concurrent="+strconv.Itoa(n))
		}
	}
	return args, parseJSON, nil
}

func validateExperimentPositional(field, value string) error {
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("%s cannot contain NUL", field)
	}
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s %q must not start with \"-\"", field, value)
	}
	return nil
}

// validateExperimentNoFlagLike is for values emitted in --flag=value form:
// a leading "-" is harmless there, but NUL and emptiness are not.
func validateExperimentNoFlagLike(field, value string) error {
	if value == "" {
		return fmt.Errorf("%s entry cannot be empty", field)
	}
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("%s entry cannot contain NUL", field)
	}
	return nil
}

var experimentCriterionTypes = map[string]bool{
	"test_pass": true, "file_exists": true, "contains": true, "command": true, "manual": true,
}

func validateExperimentCriterion(raw string) error {
	parts := strings.SplitN(raw, ":", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
		return fmt.Errorf("invalid criteria %q (expected type:target)", raw)
	}
	typ := strings.ToLower(strings.TrimSpace(parts[0]))
	if !experimentCriterionTypes[typ] {
		return fmt.Errorf("invalid criteria %q (unknown criterion type %q; want test_pass, file_exists, contains, command, or manual)", raw, typ)
	}
	return nil
}

func experimentStringListParam(params map[string]any, key string) ([]string, error) {
	raw, ok := params[key]
	if !ok || raw == nil {
		return nil, nil
	}
	var out []string
	switch typed := raw.(type) {
	case []string:
		out = append(out, typed...)
	case []any:
		for _, item := range typed {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s parameter must be an array of strings", key)
			}
			out = append(out, s)
		}
	case string:
		out = append(out, typed)
	default:
		return nil, fmt.Errorf("%s parameter must be an array of strings", key)
	}
	result := out[:0]
	for _, s := range out {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result, nil
}

func experimentBoolParam(params map[string]any, key string) (bool, bool, error) {
	raw, ok := params[key]
	if !ok || raw == nil {
		return false, false, nil
	}
	b, ok := raw.(bool)
	if !ok {
		return false, true, fmt.Errorf("%s parameter must be a boolean", key)
	}
	return b, true, nil
}

func nonNegativeIntParameter(name string, value any) (int, error) {
	switch typed := value.(type) {
	case int:
		if typed < 0 {
			return 0, fmt.Errorf("%s parameter must be a non-negative integer", name)
		}
		return typed, nil
	case int64:
		if typed < 0 {
			return 0, fmt.Errorf("%s parameter must be a non-negative integer", name)
		}
		return int(typed), nil
	case float64:
		if typed < 0 || typed != float64(int(typed)) {
			return 0, fmt.Errorf("%s parameter must be a non-negative integer", name)
		}
		return int(typed), nil
	default:
		return 0, fmt.Errorf("%s parameter must be a non-negative integer", name)
	}
}
