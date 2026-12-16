package builtin

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// WorktreeTool exposes `buckley worktree` (list / create / remove) as a tool.
//
// The underlying CLI (cmd/buckley/worktree.go) accepts:
//
//	buckley worktree create [--container] [--root path] <branch>
//
// Dispatch goes through runBuckleyCLI with a validated argv — never a shell.
type WorktreeTool struct {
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
} = (*WorktreeTool)(nil)

func (t *WorktreeTool) Name() string { return "worktree" }

func (t *WorktreeTool) Description() string {
	return "Manage git worktrees via `buckley worktree`: list worktrees, create a worktree for a branch, or remove one by branch or workdir-safe path."
}

func (t *WorktreeTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action": {
				Type:        "string",
				Description: "Worktree subcommand: list, create, or remove.",
				Enum:        []string{"list", "create", "remove"},
			},
			"branch": {
				Type:        "string",
				Description: "Branch name. Required for create/remove unless path is given.",
			},
			"path": {
				Type:        "string",
				Description: "Worktree path inside the tool workdir. Alternative to branch for create/remove; validated against the workdir boundary.",
			},
			"container": {
				Type:        "boolean",
				Description: "For create: provision containers using .buckley/container.yaml (CLI --container).",
				Default:     false,
			},
			"root": {
				Type:        "string",
				Description: "For create: override the worktree root path (CLI --root). Must resolve inside the tool workdir.",
			},
			"limit": {
				Type:        "integer",
				Description: "Maximum bytes of CLI output to capture per stream (0 = default). Excess output is truncated and flagged.",
				Default:     0,
			},
			"json": {
				Type:        "boolean",
				Description: "Decode CLI stdout as JSON into data[\"json\"] when it parses.",
				Default:     false,
			},
		},
		Required: []string{"action"},
	}
}

type worktreeRequest struct {
	action    string
	branch    string
	path      string // validated absolute path; empty when not given
	root      string // validated absolute path; empty when not given
	container bool
	limit     int
	jsonOut   bool
}

func (t *WorktreeTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *WorktreeTool) ExecuteWithContext(parent context.Context, params map[string]any) (*Result, error) {
	fail := func(msg string) (*Result, error) {
		return &Result{Success: false, Error: msg}, nil
	}
	if t == nil {
		return fail("worktree tool is not available")
	}
	req, err := t.parseParams(params)
	if err != nil {
		return fail(err.Error())
	}
	args, err := buildWorktreeArgs(req)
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

func (t *WorktreeTool) parseParams(params map[string]any) (worktreeRequest, error) {
	var req worktreeRequest
	action := strings.ToLower(strings.TrimSpace(getStringParam(params, "action")))
	switch action {
	case "list", "create", "remove":
		req.action = action
	default:
		return req, fmt.Errorf("action parameter must be one of \"list\", \"create\", or \"remove\"")
	}

	req.branch = strings.TrimSpace(getStringParam(params, "branch"))
	if req.branch != "" {
		if err := validateWorktreeBranch(req.branch); err != nil {
			return req, fmt.Errorf("invalid branch parameter: %w", err)
		}
	}

	if raw := strings.TrimSpace(getStringParam(params, "path")); raw != "" {
		abs, err := validateWorkDirRelativePath(t.currentWorkDir(), raw)
		if err != nil {
			return req, fmt.Errorf("invalid path parameter: %w", err)
		}
		req.path = abs
	}
	if raw := strings.TrimSpace(getStringParam(params, "root")); raw != "" {
		abs, err := validateWorkDirRelativePath(t.currentWorkDir(), raw)
		if err != nil {
			return req, fmt.Errorf("invalid root parameter: %w", err)
		}
		req.root = abs
	}

	if raw, present := params["container"]; present && raw != nil {
		b, ok := raw.(bool)
		if !ok {
			return req, fmt.Errorf("container parameter must be a boolean")
		}
		req.container = b
	}

	switch req.action {
	case "list":
		if req.branch != "" {
			return req, fmt.Errorf("branch parameter is only valid for actions \"create\" and \"remove\"")
		}
		if req.path != "" {
			return req, fmt.Errorf("path parameter is only valid for actions \"create\" and \"remove\"")
		}
		if req.root != "" {
			return req, fmt.Errorf("root parameter is only valid for action \"create\"")
		}
		if req.container {
			return req, fmt.Errorf("container parameter is only valid for action \"create\"")
		}
	case "create", "remove":
		if req.branch == "" && req.path == "" {
			return req, fmt.Errorf("branch parameter is required for action %q (or provide path)", req.action)
		}
		if req.action == "remove" && req.root != "" {
			return req, fmt.Errorf("root parameter is only valid for action \"create\"")
		}
		if req.action == "remove" && req.container {
			return req, fmt.Errorf("container parameter is only valid for action \"create\"")
		}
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

// buildWorktreeArgs renders the validated `buckley worktree ...` argv. Flags
// precede the positional operand (Go's flag package stops at the first
// non-flag), and string flags use --flag=value form.
func buildWorktreeArgs(req worktreeRequest) ([]string, error) {
	args := []string{"worktree", req.action}
	switch req.action {
	case "list":
		return args, nil
	case "create", "remove":
		target := req.branch
		if req.path != "" {
			target = req.path
		}
		if strings.TrimSpace(target) == "" {
			return nil, fmt.Errorf("branch parameter is required for action %q (or provide path)", req.action)
		}
		if req.action == "create" {
			if req.container {
				args = append(args, "--container")
			}
			if req.root != "" {
				args = append(args, "--root="+req.root)
			}
		}
		args = append(args, target)
		return args, nil
	default:
		return nil, fmt.Errorf("action parameter must be one of \"list\", \"create\", or \"remove\"")
	}
}

func validateWorktreeBranch(branch string) error {
	if branch == "" {
		return fmt.Errorf("branch cannot be empty")
	}
	if strings.ContainsRune(branch, 0) {
		return fmt.Errorf("branch %q cannot contain NUL", branch)
	}
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("branch %q cannot start with '-'", branch)
	}
	if strings.Contains(branch, "..") {
		return fmt.Errorf("branch %q cannot contain '..'", branch)
	}
	for _, r := range branch {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("branch %q cannot contain whitespace or control characters", branch)
		}
	}
	return nil
}

// PullRequestTool exposes `buckley pr` (draft / create) as a tool.
//
// The underlying CLI (cmd/buckley/pr.go) accepts flags only:
//
//	buckley pr [--dry-run] [--yes] [--draft] [--base B] [--title T] [--model M] ...
//
// Safety: the run defaults to --dry-run. The PR is only actually created
// (with --yes, skipping the CLI's interactive confirmation) when
// action == "create" && publish == true. A "draft" action always dry-runs
// and adds --draft; publish never overrides that for drafts.
type PullRequestTool struct {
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
} = (*PullRequestTool)(nil)

func (t *PullRequestTool) Name() string { return "pull_request" }

func (t *PullRequestTool) Description() string {
	return "Draft or create a pull request via `buckley pr`. Defaults to a --dry-run preview; publishing an actual PR requires action=\"create\" with publish=true."
}

func (t *PullRequestTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action": {
				Type:        "string",
				Description: "PR action: draft (dry-run preview with --draft) or create (dry-run unless publish is true).",
				Enum:        []string{"draft", "create"},
			},
			"publish": {
				Type:        "boolean",
				Description: "When true with action=\"create\", actually create the PR (--yes) instead of dry-running. Ignored for action=\"draft\", which always dry-runs.",
				Default:     false,
			},
			"base": {
				Type:        "string",
				Description: "Optional base branch (CLI --base).",
			},
			"title": {
				Type:        "string",
				Description: "Optional PR title override (CLI --title); must be one line.",
			},
			"model": {
				Type:        "string",
				Description: "Optional model to use for PR text generation (CLI --model).",
			},
			"limit": {
				Type:        "integer",
				Description: "Maximum bytes of CLI output to capture per stream (0 = default). Excess output is truncated and flagged.",
				Default:     0,
			},
			"json": {
				Type:        "boolean",
				Description: "Decode CLI stdout as JSON into data[\"json\"] when it parses.",
				Default:     false,
			},
		},
		Required: []string{"action"},
	}
}

type pullRequestRequest struct {
	action  string
	publish bool
	base    string
	title   string
	model   string
	limit   int
	jsonOut bool
}

// dryRun reports whether this request must not create a PR.
func (r pullRequestRequest) dryRun() bool {
	return !(r.action == "create" && r.publish)
}

const pullRequestTimeout = 10 * time.Minute

func (t *PullRequestTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *PullRequestTool) ExecuteWithContext(parent context.Context, params map[string]any) (*Result, error) {
	fail := func(msg string) (*Result, error) {
		return &Result{Success: false, Error: msg}, nil
	}
	if t == nil {
		return fail("pull_request tool is not available")
	}
	req, err := t.parseParams(params)
	if err != nil {
		return fail(err.Error())
	}
	args, err := buildPullRequestArgs(req)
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
		Timeout:        pullRequestTimeout,
		MaxOutputBytes: req.limit,
		ParseJSON:      req.jsonOut,
	})
	if result != nil {
		if result.Data == nil {
			result.Data = map[string]any{}
		}
		result.Data["action"] = req.action
		result.Data["dry_run"] = req.dryRun()
	}
	return result, err
}

func (t *PullRequestTool) parseParams(params map[string]any) (pullRequestRequest, error) {
	var req pullRequestRequest
	action := strings.ToLower(strings.TrimSpace(getStringParam(params, "action")))
	switch action {
	case "draft", "create":
		req.action = action
	default:
		return req, fmt.Errorf("action parameter must be one of \"draft\", or \"create\"")
	}

	if raw, present := params["publish"]; present && raw != nil {
		b, ok := raw.(bool)
		if !ok {
			return req, fmt.Errorf("publish parameter must be a boolean")
		}
		req.publish = b
	}

	req.base = strings.TrimSpace(getStringParam(params, "base"))
	if req.base != "" {
		if err := validatePullRequestRef("base", req.base); err != nil {
			return req, err
		}
	}
	req.model = strings.TrimSpace(getStringParam(params, "model"))
	if req.model != "" {
		if err := validatePullRequestRef("model", req.model); err != nil {
			return req, err
		}
	}
	req.title = strings.TrimSpace(getStringParam(params, "title"))
	if strings.ContainsAny(req.title, "\r\n\x00") {
		return req, fmt.Errorf("title parameter must be one line")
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

// buildPullRequestArgs renders the validated `buckley pr ...` argv. String
// flags use --flag=value form so a value can never be mistaken for a flag.
// --dry-run is present unless publishing a create; publishing adds --yes so
// the non-interactive tool run does not stall on the CLI confirmation.
func buildPullRequestArgs(req pullRequestRequest) ([]string, error) {
	switch req.action {
	case "draft", "create":
	default:
		return nil, fmt.Errorf("action parameter must be one of \"draft\", or \"create\"")
	}
	args := []string{"pr"}
	if req.dryRun() {
		args = append(args, "--dry-run")
	} else {
		args = append(args, "--yes")
	}
	if req.action == "draft" {
		args = append(args, "--draft")
	}
	if req.base != "" {
		args = append(args, "--base="+req.base)
	}
	if req.title != "" {
		args = append(args, "--title="+req.title)
	}
	if req.model != "" {
		args = append(args, "--model="+req.model)
	}
	return args, nil
}

func validatePullRequestRef(name, value string) error {
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("%s parameter cannot contain NUL", name)
	}
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s parameter %q cannot start with '-'", name, value)
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("%s parameter %q cannot contain whitespace or control characters", name, value)
		}
	}
	return nil
}
