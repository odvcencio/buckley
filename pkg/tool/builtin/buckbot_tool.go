package builtin

import (
	"fmt"
	"strings"
)

// BuckbotTool wraps the `buckley buckbot` CLI (the general-purpose review
// agent) as a governed builtin tool. Execution goes through runBuckleyCLI:
// direct exec with no shell, bounded output capture, and the tool's
// configured workdir/environment.
type BuckbotTool struct {
	workDirAware
	// Executable overrides the Buckley binary; empty resolves the running
	// binary (os.Executable) or a PATH lookup for "buckley".
	Executable string
}

// buckbotRunCLI is the runner used by BuckbotTool.Execute; indirected so
// unit tests can capture the options instead of spawning a process.
var buckbotRunCLI = runBuckleyCLI

var buckbotActions = []string{
	"review", "review_repo", "review_pr", "history", "stats", "findings", "dismiss", "confirm",
}

var buckbotDepths = []string{"", "spot", "balanced", "in-depth"}

var buckbotForges = []string{"", "github", "gitlab", "forgejo", "gitea"}

// buckbotJSONActions are the actions whose CLI form takes --json (and whose
// stdout is therefore parsed as JSON into data["json"]).
var buckbotJSONActions = map[string]bool{
	"history": true, "stats": true, "findings": true, "dismiss": true, "confirm": true,
}

func (t *BuckbotTool) Name() string {
	return "buckbot"
}

func (t *BuckbotTool) Description() string {
	return "Run Buckbot, Buckley's review agent: local/repo/PR reviews (post only with explicit post=true on review_pr) and stored review history, statistics, findings, and finding triage."
}

func (t *BuckbotTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action": {
				Type:        "string",
				Description: "Buckbot action to run (default: review)",
				Enum:        append([]string(nil), buckbotActions...),
				Default:     "review",
			},
			"pr": {
				Type:        "string",
				Description: "Pull request number or URL; required for review_pr, optional filter for history/findings",
			},
			"repo": {
				Type:        "string",
				Description: "Repository (owner/name) filter for history/findings",
			},
			"scope": {
				Type:        "string",
				Description: "Local review scope for review (worktree, branch, or changes)",
			},
			"depth": {
				Type:        "string",
				Description: "Review depth (empty uses the CLI default)",
				Enum:        append([]string(nil), buckbotDepths...),
			},
			"post": {
				Type:        "boolean",
				Description: "Explicitly post the review to the forge. Only honored for review_pr; reviews are never posted by default.",
				Default:     false,
			},
			"model": {
				Type:        "string",
				Description: "Model to use for the review",
			},
			"forge": {
				Type:        "string",
				Description: "Forge type for posting a PR review (empty uses the GitHub flow)",
				Enum:        append([]string(nil), buckbotForges...),
			},
			"forge_api_url": {
				Type:        "string",
				Description: "Forge API base URL for non-GitHub forges (used with forge)",
			},
			"finding_id": {
				Type:        "string",
				Description: "Stored finding ID; required for dismiss/confirm",
			},
			"reason": {
				Type:        "string",
				Description: "Reason recorded when dismissing/confirming a finding",
			},
			"status": {
				Type:        "string",
				Description: "Finding status filter for findings",
			},
			"limit": {
				Type:        "integer",
				Description: "Maximum number of entries for history/findings (must be positive when set)",
			},
		},
		Required: []string{"action"},
	}
}

// buckbotStringParam reads an optional string parameter, rejecting non-string
// values and flag-like values (a leading "-" would be re-parsed as a CLI flag
// by the buckbot command instead of being treated as a value).
func buckbotStringParam(params map[string]any, name string) (string, error) {
	raw, ok := params[name]
	if !ok || raw == nil {
		return "", nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s parameter must be a string", name)
	}
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "-") {
		return "", fmt.Errorf("%s parameter must not start with \"-\"", name)
	}
	return value, nil
}

func buckbotEnumParam(params map[string]any, name string, allowed []string) (string, error) {
	value, err := buckbotStringParam(params, name)
	if err != nil {
		return "", err
	}
	for _, candidate := range allowed {
		if value == candidate {
			return value, nil
		}
	}
	return "", fmt.Errorf("%s parameter must be one of %q, got %q", name, allowed, value)
}

// buildBuckbotArgs validates params and builds the clean argv (excluding
// argv[0]) for `buckley buckbot ...`, reporting whether stdout is JSON.
// Flags precede positional arguments for dismiss/confirm because the CLI's
// flag parsing stops at the first positional.
func buildBuckbotArgs(params map[string]any) (args []string, parseJSON bool, err error) {
	if params == nil {
		params = map[string]any{}
	}
	actionRaw, err := buckbotStringParam(params, "action")
	if err != nil {
		return nil, false, err
	}
	action := actionRaw
	if action == "" {
		action = "review"
	} else {
		valid := false
		for _, candidate := range buckbotActions {
			if action == candidate {
				valid = true
				break
			}
		}
		if !valid {
			return nil, false, fmt.Errorf("%s parameter must be one of %q, got %q", "action", buckbotActions, action)
		}
	}
	depth, err := buckbotEnumParam(params, "depth", buckbotDepths)
	if err != nil {
		return nil, false, err
	}
	forge, err := buckbotEnumParam(params, "forge", buckbotForges)
	if err != nil {
		return nil, false, err
	}
	pr, err := buckbotStringParam(params, "pr")
	if err != nil {
		return nil, false, err
	}
	repo, err := buckbotStringParam(params, "repo")
	if err != nil {
		return nil, false, err
	}
	scope, err := buckbotStringParam(params, "scope")
	if err != nil {
		return nil, false, err
	}
	model, err := buckbotStringParam(params, "model")
	if err != nil {
		return nil, false, err
	}
	forgeAPIURL, err := buckbotStringParam(params, "forge_api_url")
	if err != nil {
		return nil, false, err
	}
	findingID, err := buckbotStringParam(params, "finding_id")
	if err != nil {
		return nil, false, err
	}
	reason, err := buckbotStringParam(params, "reason")
	if err != nil {
		return nil, false, err
	}
	status, err := buckbotStringParam(params, "status")
	if err != nil {
		return nil, false, err
	}
	post := parseBool(params["post"], false)

	limit := 0
	if _, present := params["limit"]; present {
		limit = parseInt(params["limit"], 0)
		if limit <= 0 {
			return nil, false, fmt.Errorf("limit parameter must be a positive integer")
		}
	}

	addFlag := func(flag, value string) {
		if value != "" {
			args = append(args, flag, value)
		}
	}
	addReviewFlags := func() {
		addFlag("--depth", depth)
		addFlag("--model", model)
	}

	switch action {
	case "review":
		args = []string{"buckbot"}
		addFlag("--scope", scope)
		addReviewFlags()
	case "review_repo":
		args = []string{"buckbot", "repo"}
		addReviewFlags()
	case "review_pr":
		if pr == "" {
			return nil, false, fmt.Errorf("pr parameter is required for review_pr")
		}
		args = []string{"buckbot", "pr", pr}
		addReviewFlags()
		// Posting is an explicit opt-in, honored only for review_pr.
		if post {
			args = append(args, "--post")
		}
		addFlag("--forge", forge)
		addFlag("--forge-api-url", forgeAPIURL)
	case "history":
		args = []string{"buckbot", "history"}
		addFlag("--repo", repo)
		addFlag("--pr", pr)
		if limit > 0 {
			addFlag("--limit", fmt.Sprint(limit))
		}
	case "stats":
		args = []string{"buckbot", "stats"}
	case "findings":
		args = []string{"buckbot", "findings"}
		addFlag("--repo", repo)
		addFlag("--pr", pr)
		addFlag("--status", status)
		if limit > 0 {
			addFlag("--limit", fmt.Sprint(limit))
		}
	case "dismiss", "confirm":
		if findingID == "" {
			return nil, false, fmt.Errorf("finding_id parameter is required for %s", action)
		}
		args = []string{"buckbot", action}
		addFlag("--reason", reason)
	default: // unreachable: action validated against buckbotActions above
		return nil, false, fmt.Errorf("unsupported action %q", action)
	}

	if buckbotJSONActions[action] {
		if action == "dismiss" || action == "confirm" {
			// Flags must precede the finding-id positional.
			args = append(args, "--json", findingID)
		} else {
			args = append(args, "--json")
		}
		return args, true, nil
	}
	return args, false, nil
}

func (t *BuckbotTool) Execute(params map[string]any) (*Result, error) {
	args, parseJSON, err := buildBuckbotArgs(params)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	ctx, cancel := t.execContext()
	defer cancel()

	return buckbotRunCLI(ctx, buckleyCLIRunOptions{
		Executable: t.Executable,
		WorkDir:    t.currentWorkDir(),
		Env:        t.currentEnv(),
		Args:       args,
		ParseJSON:  parseJSON,
	})
}
