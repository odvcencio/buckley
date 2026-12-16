package builtin

import (
	"context"
	"fmt"
	"strings"
)

// VerifyReceiptTool exposes `buckley verify` (list / record / run) as a tool.
//
// The underlying CLI (cmd/buckley/verify.go) accepts:
//
//	buckley verify run    [--name NAME] [--paths GLOB]... [--dir DIR]
//	buckley verify record [--paths GLOB]... [--name NAME] [--dir DIR] -- COMMAND [ARGS...]
//	buckley verify list   [--dir DIR]
//
// The tool schema maps those flags onto friendly parameters: "label" is the
// CLI's --name, "paths" is the repeatable --paths, and "dir" is --dir. Two
// tool-level options have no CLI flag: "limit" caps captured CLI output in
// bytes (0 = the tool's configured cap / runner default) and "json" asks the
// runner to decode JSON stdout into data["json"] when present (the verify
// CLI prints text, so this is normally a no-op).
//
// Dispatch goes through runBuckleyCLI with a validated argv — never a shell —
// so command words for "record" cannot smuggle shell syntax.
type VerifyReceiptTool struct {
	workDirAware
	// Executable overrides the Buckley binary; empty resolves via
	// resolveBuckleyExecutable (running binary, then PATH).
	Executable string
}

var _ interface {
	Name() string
	Description() string
	Parameters() ParameterSchema
	Execute(map[string]any) (*Result, error)
} = (*VerifyReceiptTool)(nil)

func (t *VerifyReceiptTool) Name() string {
	return "verify_receipt"
}

func (t *VerifyReceiptTool) Description() string {
	return "Manage verification receipts via `buckley verify`: list receipts for the current tree, " +
		"run the repository's declared verification commands (run), or run a command and record a receipt for it (record). " +
		"Use record to wrap a test run you are doing anyway; paths scopes which files the command covers."
}

func (t *VerifyReceiptTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action": {
				Type:        "string",
				Description: "Verify subcommand: list (show receipts for the current tree), record (run a command and record a receipt), or run (run declared verifications).",
				Enum:        []string{"list", "record", "run"},
			},
			"command": {
				Type:        "array",
				Items:       &PropertySchema{Type: "string"},
				Description: "For action=record: the command to run as an argv array, e.g. [\"go\", \"test\", \"./pkg/...\"] (a single space-separated string is also accepted and split on whitespace). Passed after --, never through a shell.",
			},
			"label": {
				Type:        "string",
				Description: "Optional receipt/verification label (CLI --name). For run, only the declared verification with this name runs.",
			},
			"paths": {
				Type:        "array",
				Items:       &PropertySchema{Type: "string"},
				Description: "Repository-relative globs the command covers (CLI --paths, repeatable; '**' crosses directories). Record requires paths unless the command matches a declared verification; run uses them to select declared verifications.",
			},
			"dir": {
				Type:        "string",
				Description: "Optional directory inside the repository to run from (CLI --dir, default \".\"). Must resolve inside the tool workdir.",
			},
			"limit": {
				Type:        "integer",
				Description: "Maximum bytes of CLI output to capture per stream (0 = default). Excess output is truncated and flagged.",
				Default:     0,
			},
			"json": {
				Type:        "boolean",
				Description: "Decode CLI stdout as JSON into data[\"json\"] when it parses (verify normally prints text, so this is usually a no-op).",
				Default:     false,
			},
		},
		Required: []string{"action"},
	}
}

// verifyReceiptRequest is the validated shape of one tool invocation.
type verifyReceiptRequest struct {
	action  string
	command []string
	label   string
	paths   []string
	dir     string // already validated absolute path; empty = CLI default "."
	limit   int
	jsonOut bool
}

func (t *VerifyReceiptTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *VerifyReceiptTool) ExecuteWithContext(parent context.Context, params map[string]any) (*Result, error) {
	fail := func(msg string) (*Result, error) {
		return &Result{Success: false, Error: msg}, nil
	}
	if t == nil {
		return fail("verify_receipt tool is not available")
	}
	req, err := t.parseParams(params)
	if err != nil {
		return fail(err.Error())
	}
	args, err := buildVerifyReceiptArgs(req)
	if err != nil {
		return fail(err.Error())
	}

	execCtx, cancel := t.execContextWithParent(parent)
	defer cancel()
	if req.limit == 0 {
		req.limit = t.currentMaxOutputBytes()
	}

	result, err := runBuckleyCLI(execCtx, buckleyCLIRunOptions{
		Executable:     t.Executable,
		WorkDir:        t.currentWorkDir(),
		Env:            t.currentEnv(),
		Args:           args,
		MaxOutputBytes: req.limit,
		ParseJSON:      req.jsonOut,
	})
	if result != nil {
		if result.Data == nil {
			result.Data = map[string]any{}
		}
		result.Data["action"] = req.action
	}
	return result, err
}

// parseParams validates params into a verifyReceiptRequest, resolving dir
// against the tool workdir (without requiring it to exist as a flag yet —
// the CLI itself re-checks containment).
func (t *VerifyReceiptTool) parseParams(params map[string]any) (verifyReceiptRequest, error) {
	var req verifyReceiptRequest
	action := strings.ToLower(strings.TrimSpace(getStringParam(params, "action")))
	switch action {
	case "list", "record", "run":
		req.action = action
	default:
		return req, fmt.Errorf("action parameter must be one of \"list\", \"record\", or \"run\"")
	}

	req.label = strings.TrimSpace(getStringParam(params, "label"))
	if req.label == "" {
		// Accept the CLI's own spelling as an alias.
		req.label = strings.TrimSpace(getStringParam(params, "name"))
	}
	if strings.ContainsRune(req.label, 0) {
		return req, fmt.Errorf("label parameter cannot contain NUL")
	}

	paths, err := verifyReceiptStringListParam(params, "paths")
	if err != nil {
		return req, err
	}
	req.paths = paths

	command, err := verifyReceiptStringListParam(params, "command")
	if err != nil {
		return req, err
	}
	req.command = command

	switch req.action {
	case "list":
		if len(command) > 0 {
			return req, fmt.Errorf("command parameter is only valid for action \"record\"")
		}
		if len(paths) > 0 {
			return req, fmt.Errorf("paths parameter is only valid for actions \"record\" and \"run\"")
		}
		if req.label != "" {
			return req, fmt.Errorf("label parameter is only valid for actions \"record\" and \"run\"")
		}
	case "run":
		if len(command) > 0 {
			return req, fmt.Errorf("command parameter is only valid for action \"record\"; run executes declared verifications from configuration")
		}
	case "record":
		if len(command) == 0 {
			return req, fmt.Errorf("command parameter is required for action \"record\"")
		}
	}

	if rawDir := strings.TrimSpace(getStringParam(params, "dir")); rawDir != "" {
		abs, err := validateWorkDirRelativePath(t.currentWorkDir(), rawDir)
		if err != nil {
			return req, fmt.Errorf("invalid dir parameter: %w", err)
		}
		req.dir = abs
	}

	if lim, present := params["limit"]; present && lim != nil {
		req.limit = getIntParam(params, "limit", 0)
		if req.limit < 0 {
			return req, fmt.Errorf("limit parameter cannot be negative")
		}
	}

	if v, ok := params["json"].(bool); ok {
		req.jsonOut = v
	}
	return req, nil
}

// buildVerifyReceiptArgs renders the validated `buckley verify ...` argv.
// Flags use --flag=value form so a value can never be mistaken for a flag,
// and the record command is placed after "--" so its own leading dashes
// survive CLI flag parsing.
func buildVerifyReceiptArgs(req verifyReceiptRequest) ([]string, error) {
	args := []string{"verify", req.action}
	appendStrFlag := func(name, value string) {
		if value != "" {
			args = append(args, "--"+name+"="+value)
		}
	}
	switch req.action {
	case "list":
		appendStrFlag("dir", req.dir)
	case "run":
		appendStrFlag("name", req.label)
		for _, p := range req.paths {
			appendStrFlag("paths", p)
		}
		appendStrFlag("dir", req.dir)
	case "record":
		for _, p := range req.paths {
			appendStrFlag("paths", p)
		}
		appendStrFlag("name", req.label)
		appendStrFlag("dir", req.dir)
		if len(req.command) == 0 {
			return nil, fmt.Errorf("command parameter is required for action \"record\"")
		}
		args = append(args, "--")
		args = append(args, req.command...)
	default:
		return nil, fmt.Errorf("action parameter must be one of \"list\", \"record\", or \"run\"")
	}
	return args, nil
}

// verifyReceiptStringListParam reads params[key] as a string list. It accepts a
// []string, a []any of strings, or a single string (split on whitespace for
// "command"; taken verbatim as one element for other keys such as "paths").
func verifyReceiptStringListParam(params map[string]any, key string) ([]string, error) {
	raw, ok := params[key]
	if !ok || raw == nil {
		return nil, nil
	}
	switch v := raw.(type) {
	case string:
		if key == "command" {
			if fields := strings.Fields(v); len(fields) > 0 {
				return fields, nil
			}
			return nil, nil
		}
		if strings.TrimSpace(v) == "" {
			return nil, nil
		}
		return []string{v}, nil
	case []string:
		out := make([]string, 0, len(v))
		for i, s := range v {
			if err := validateVerifyReceiptArg(key, s, i); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, nil
	case []any:
		out := make([]string, 0, len(v))
		for i, el := range v {
			s, ok := el.(string)
			if !ok {
				return nil, fmt.Errorf("%s parameter element %d must be a string", key, i)
			}
			if err := validateVerifyReceiptArg(key, s, i); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s parameter must be a string or array of strings", key)
	}
}

func validateVerifyReceiptArg(key, s string, idx int) error {
	if strings.TrimSpace(s) == "" {
		return fmt.Errorf("%s parameter element %d cannot be empty", key, idx)
	}
	if strings.ContainsRune(s, 0) {
		return fmt.Errorf("%s parameter element %d cannot contain NUL", key, idx)
	}
	return nil
}
