package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/odvcencio/cells"
	"m31labs.dev/buckley/internal/commandoutput"
	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/persona"
	"m31labs.dev/buckley/pkg/runledger"
	"m31labs.dev/buckley/pkg/sandbox"
	"m31labs.dev/buckley/pkg/scratch"
	"m31labs.dev/buckley/pkg/subagent"
	"m31labs.dev/buckley/pkg/telemetry"
	"m31labs.dev/buckley/pkg/types"
)

// delegationCheck performs guardrail checks before delegation
func delegationCheck(toolName string) error {
	guard := GetDelegationGuard()
	return guard.CheckAndRecord(toolName)
}

func delegationCheckWithOptions(toolName string, opts DelegationCheckOptions) error {
	guard := GetDelegationGuard()
	return guard.CheckAndRecordWithOptions(toolName, opts)
}

func splitOneShotOutput(output string) (string, map[string]any) {
	output = strings.TrimSpace(output)
	if output == "" {
		return "", nil
	}
	lines := strings.Split(output, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "Session Statistics:" {
			stats := parseOneShotStats(lines[i+1:])
			cutIndex := i
			if i > 0 && strings.HasPrefix(strings.TrimSpace(lines[i-1]), "────") {
				cutIndex = i - 1
			}
			return strings.TrimSpace(strings.Join(lines[:cutIndex], "\n")), stats
		}
		if hasOneShotStatPrefix(trimmed) {
			stats := parseOneShotStats(lines[i:])
			if len(stats) >= 2 {
				return strings.TrimSpace(strings.Join(lines[:i], "\n")), stats
			}
		}
	}
	return output, nil
}

func hasOneShotStatPrefix(line string) bool {
	lower := strings.ToLower(strings.TrimSpace(line))
	return strings.HasPrefix(lower, "model:") ||
		strings.HasPrefix(lower, "provider:") ||
		strings.HasPrefix(lower, "time:") ||
		strings.HasPrefix(lower, "tokens:") ||
		strings.HasPrefix(lower, "cost:")
}

func parseOneShotStats(lines []string) map[string]any {
	stats := map[string]any{}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "────") {
			break
		}
		lower := strings.ToLower(trimmed)
		switch {
		case strings.HasPrefix(lower, "model:"):
			value := strings.TrimSpace(trimmed[len("model:"):])
			if value != "" {
				stats["model"] = value
			}
		case strings.HasPrefix(lower, "provider:"):
			value := strings.TrimSpace(trimmed[len("provider:"):])
			if value != "" {
				stats["provider"] = value
			}
		case strings.HasPrefix(lower, "time:"):
			value := strings.TrimSpace(trimmed[len("time:"):])
			if value != "" {
				stats["time"] = value
			}
		case strings.HasPrefix(lower, "tokens:"):
			value := strings.TrimSpace(trimmed[len("tokens:"):])
			if value == "" {
				continue
			}
			if tokens, err := strconv.Atoi(value); err == nil {
				stats["tokens"] = tokens
			} else {
				stats["tokens"] = value
			}
		case strings.HasPrefix(lower, "cost:"):
			value := strings.TrimSpace(trimmed[len("cost:"):])
			if value == "" {
				continue
			}
			stats["cost"] = value
			costValue := strings.TrimPrefix(value, "$")
			if costUSD, err := strconv.ParseFloat(costValue, 64); err == nil {
				stats["cost_usd"] = costUSD
			}
		}
	}
	if len(stats) == 0 {
		return nil
	}
	return stats
}

// CodexTool invokes the codex CLI with one-shot mode for specialized tasks
type CodexTool struct{ workDirAware }

func (t *CodexTool) Name() string {
	return "invoke_codex"
}

func (t *CodexTool) Description() string {
	return "Delegate a task to Codex CLI for code generation or transformation."
}

func (t *CodexTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"prompt": {
				Type:        "string",
				Description: "Prompt to send to Codex. Be specific and include all needed context.",
			},
			"timeout_seconds": {
				Type:        "integer",
				Description: "Timeout in seconds before the command is killed (default 120)",
				Default:     120,
			},
		},
		Required: []string{"prompt"},
	}
}

func (t *CodexTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *CodexTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	// Check delegation guardrails
	if err := delegationCheck("invoke_codex"); err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	prompt, ok := params["prompt"].(string)
	if !ok || strings.TrimSpace(prompt) == "" {
		return &Result{Success: false, Error: "prompt parameter must be a non-empty string"}, nil
	}

	timeout := parseInt(params["timeout_seconds"], 120)
	if timeout <= 0 || timeout > 600 {
		timeout = 120
	}

	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	// Check if codex is available
	if _, err := exec.LookPath("codex"); err != nil {
		return &Result{
			Success: false,
			Error:   "codex CLI not found in PATH. Please install codex to use this tool.",
		}, nil
	}

	command := exec.CommandContext(ctx, "codex", "-p", prompt)
	if strings.TrimSpace(t.workDir) != "" {
		command.Dir = t.workDir
	}
	// Configure with incremented delegation depth
	GetDelegationGuard().ConfigureCommand(command)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr

	start := time.Now()
	err := command.Run()
	elapsed := time.Since(start)
	exitCode := 0
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return &Result{
				Success: false,
				Error:   fmt.Sprintf("codex command timed out after %ds\n%s", timeout, strings.TrimSpace(stderr.String())),
			}, nil
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return &Result{
				Success: false,
				Error:   fmt.Sprintf("codex command failed: %v\n%s", err, strings.TrimSpace(stderr.String())),
			}, nil
		}
	}

	response := strings.TrimSpace(stdout.String())

	return &Result{
		Success: err == nil,
		Data: map[string]any{
			"prompt":     prompt,
			"response":   response,
			"stderr":     strings.TrimSpace(stderr.String()),
			"exit_code":  exitCode,
			"elapsed_ms": elapsed.Milliseconds(),
			"elapsed":    elapsed.Round(10 * time.Millisecond).String(),
		},
		Error: func() string {
			if err != nil {
				return fmt.Sprintf("codex exited with code %d", exitCode)
			}
			return ""
		}(),
	}, nil
}

// ClaudeTool invokes the Claude CLI with one-shot mode for specialized tasks
type ClaudeTool struct{ workDirAware }

func (t *ClaudeTool) Name() string {
	return "invoke_claude"
}

func (t *ClaudeTool) Description() string {
	return "Delegate a task to Claude CLI for analysis, review, or research."
}

func (t *ClaudeTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"prompt": {
				Type:        "string",
				Description: "Prompt to send to Claude. Be specific and include all needed context.",
			},
			"timeout_seconds": {
				Type:        "integer",
				Description: "Timeout in seconds before the command is killed (default 120)",
				Default:     120,
			},
		},
		Required: []string{"prompt"},
	}
}

func (t *ClaudeTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *ClaudeTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	// Check delegation guardrails
	if err := delegationCheck("invoke_claude"); err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	prompt, ok := params["prompt"].(string)
	if !ok || strings.TrimSpace(prompt) == "" {
		return &Result{Success: false, Error: "prompt parameter must be a non-empty string"}, nil
	}

	timeout := parseInt(params["timeout_seconds"], 120)
	if timeout <= 0 || timeout > 600 {
		timeout = 120
	}

	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	// Check if claude is available
	if _, err := exec.LookPath("claude"); err != nil {
		return &Result{
			Success: false,
			Error:   "claude CLI not found in PATH. Please install claude to use this tool.",
		}, nil
	}

	command := exec.CommandContext(ctx, "claude", "-p", prompt)
	if strings.TrimSpace(t.workDir) != "" {
		command.Dir = t.workDir
	}
	// Configure with incremented delegation depth
	GetDelegationGuard().ConfigureCommand(command)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr

	start := time.Now()
	err := command.Run()
	elapsed := time.Since(start)
	exitCode := 0
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return &Result{
				Success: false,
				Error:   fmt.Sprintf("claude command timed out after %ds\n%s", timeout, strings.TrimSpace(stderr.String())),
			}, nil
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return &Result{
				Success: false,
				Error:   fmt.Sprintf("claude command failed: %v\n%s", err, strings.TrimSpace(stderr.String())),
			}, nil
		}
	}

	response := strings.TrimSpace(stdout.String())

	return &Result{
		Success: err == nil,
		Data: map[string]any{
			"prompt":     prompt,
			"response":   response,
			"stderr":     strings.TrimSpace(stderr.String()),
			"exit_code":  exitCode,
			"elapsed_ms": elapsed.Milliseconds(),
			"elapsed":    elapsed.Round(10 * time.Millisecond).String(),
		},
		Error: func() string {
			if err != nil {
				return fmt.Sprintf("claude exited with code %d", exitCode)
			}
			return ""
		}(),
	}, nil
}

// BuckleyTool invokes Buckley itself in one-shot mode for focused tasks
type BuckleyTool struct{ workDirAware }

func (t *BuckleyTool) Name() string {
	return "invoke_buckley"
}

func (t *BuckleyTool) Description() string {
	return "Spawn a Buckley subagent to handle an isolated task independently."
}

func (t *BuckleyTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"prompt": {
				Type:        "string",
				Description: "Task prompt to send to the Buckley subagent. Be specific and include all needed context.",
			},
			"timeout_seconds": {
				Type:        "integer",
				Description: "Timeout in seconds before the command is killed (default 120)",
				Default:     120,
			},
		},
		Required: []string{"prompt"},
	}
}

func (t *BuckleyTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *BuckleyTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	guard := GetDelegationGuard()

	// Check delegation guardrails
	if err := delegationCheck("invoke_buckley"); err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	// Additional check: warn about self-delegation in deep contexts
	if guard.IsSelfDelegation("invoke_buckley") {
		currentDepth := guard.GetCurrentDepth()
		if currentDepth >= 2 {
			return &Result{
				Success: false,
				Error: fmt.Sprintf("Buckley self-delegation blocked at depth %d. "+
					"Deep recursive self-delegation is not allowed. "+
					"Consider handling this task directly or using a different approach.", currentDepth),
			}, nil
		}
	}

	prompt, ok := params["prompt"].(string)
	if !ok || strings.TrimSpace(prompt) == "" {
		return &Result{Success: false, Error: "prompt parameter must be a non-empty string"}, nil
	}

	timeout := parseInt(params["timeout_seconds"], 120)
	if timeout <= 0 || timeout > 600 {
		timeout = 120
	}

	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	// Find buckley executable - check current binary first, then PATH
	buckleyPath := os.Args[0]
	if _, err := os.Stat(buckleyPath); err != nil {
		// Fall back to PATH lookup
		buckleyPath, err = exec.LookPath("buckley")
		if err != nil {
			return &Result{
				Success: false,
				Error:   "buckley executable not found. Ensure buckley is built or in PATH.",
			}, nil
		}
	}

	command := exec.CommandContext(ctx, buckleyPath, "-p", prompt)
	if strings.TrimSpace(t.workDir) != "" {
		command.Dir = t.workDir
	}
	// Configure with incremented delegation depth
	guard.ConfigureCommand(command)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr

	start := time.Now()
	err := command.Run()
	elapsed := time.Since(start)
	exitCode := 0
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return &Result{
				Success: false,
				Error:   fmt.Sprintf("buckley subagent timed out after %ds\n%s", timeout, strings.TrimSpace(stderr.String())),
			}, nil
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return &Result{
				Success: false,
				Error:   fmt.Sprintf("buckley subagent failed: %v\n%s", err, strings.TrimSpace(stderr.String())),
			}, nil
		}
	}

	response := strings.TrimSpace(stdout.String())
	response, stats := splitOneShotOutput(response)

	data := map[string]any{
		"prompt":     prompt,
		"response":   response,
		"stderr":     strings.TrimSpace(stderr.String()),
		"exit_code":  exitCode,
		"elapsed_ms": elapsed.Milliseconds(),
		"elapsed":    elapsed.Round(10 * time.Millisecond).String(),
	}
	if stats != nil {
		data["stats"] = stats
	}

	return &Result{
		Success: err == nil,
		Data:    data,
		Error: func() string {
			if err != nil {
				return fmt.Sprintf("buckley subagent exited with code %d", exitCode)
			}
			return ""
		}(),
	}, nil
}

type OverlayCapable interface {
	OverlaySupported() bool
}

// SubagentTool manages asynchronous Buckley child-agent runs.
type SubagentTool struct {
	mu                 sync.Mutex
	manager            *subagent.Manager
	coordinator        agentcoord.Coordinator
	evaluator          types.RuleEvaluator
	workDir            string
	hub                *telemetry.Hub
	session            string
	runID              string
	taskID             string
	command            string
	maxChild           int
	ledger             runledger.Store
	evidence           evidence.Store
	cfg                *config.Config
	modelMgr           *model.Manager
	modelCallerFactory func(modelID string) agentloop.ModelCaller
	executionMode      string
	runner             *buckleySubagentRunner
}

func (t *SubagentTool) Name() string {
	return "spawn_subagent"
}

func (t *SubagentTool) Description() string {
	return "Spawn and manage Buckley subagents with optional explicit limits, including driving a bounded group of workers via action swarm. Recommended sweet spot for swarms: model=openai/gpt-6-luna, execution_mode=inproc, elastic=true, min_free_mem_mb=1536; recon uses isolation=none with max_concurrency=32..64; overlay writes use isolation=overlay, max_concurrency=8..16, verify_mode=standard, verification_command=auto, ::decl: entity claims, max_verify_concurrency=3, commit_policy=completed, and max_tool_calls=20. Address runs, comma-separated runs, agent:<name>, or active children with send, steer, and cancel."
}

func (t *SubagentTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action": {
				Type:        "string",
				Description: "Management action: spawn, swarm, list, status, wait, steer (human priority), send (parent command), messages, cancel, claim, release, or swarm control actions (swarm_list, swarm_profiles, swarm_status, swarm_steer, swarm_enrich, swarm_redirect, swarm_recall, swarm_pause, swarm_resume, swarm_add, swarm_abort, swarm_plan, swarm_diff, swarm_scratch_put, swarm_scratch_query, swarm_grant_scope, swarm_wait_until) (default spawn)",
				Enum:        []string{"spawn", "swarm", "list", "status", "wait", "steer", "send", "messages", "cancel", "claim", "release", "swarm_list", "swarm_profiles", "swarm_status", "swarm_steer", "swarm_enrich", "swarm_redirect", "swarm_recall", "swarm_pause", "swarm_resume", "swarm_add", "swarm_abort", "swarm_plan", "swarm_diff", "swarm_scratch_put", "swarm_scratch_query", "swarm_grant_scope", "swarm_wait_until"},
				Default:     "spawn",
			},
			"limit": {
				Type:        "integer",
				Description: "Maximum runs per newest-first list page (default 10, maximum 20).",
				Default:     DefaultSubagentListLimit,
			},
			"cursor": {
				Type:        "string",
				Description: "Opaque next_cursor from a previous list result; omit for the first page.",
			},
			"agent": {
				Type:        "string",
				Description: "Named subagent from the discovered project agent profile. Omit for a generic Buckley child.",
			},
			"spec": {
				Type:        "string",
				Description: "Optional project agent spec selector used with a named subagent.",
			},
			"persona": {
				Type:        "string",
				Description: "Optional discovered persona to resolve before starting the child.",
			},
			"model": {
				Type:        "string",
				Description: "Child model. Swarm workers inherit it unless they specify their own.",
			},
			"effort": {
				Type:        "string",
				Description: "Reasoning effort. Swarm workers can override it.",
			},
			"allowed_tools": {
				Type:        "array",
				Description: "Optional explicit child tool allowlist; an empty array disables tools.",
				Items:       &PropertySchema{Type: "string"},
			},
			"source_scope": {
				Type:                 "object",
				Description:          "Optional source-only child contract: literal workspace-relative files, optionally bounded by both start_line and end_line. Empty files denies all source reads. Discovery and execution are unavailable when supplied.",
				AdditionalProperties: false,
				Properties: map[string]PropertySchema{
					"files": {Type: "array", Items: &PropertySchema{
						Type: "object", AdditionalProperties: false, Required: []string{"path"},
						Properties: map[string]PropertySchema{
							"path":       {Type: "string"},
							"start_line": {Type: "integer"},
							"end_line":   {Type: "integer"},
						},
					}},
				},
				Required: []string{"files"},
			},
			"step_cap": {
				Type:        "integer",
				Description: "Optional maximum model/tool iterations for the child; omitted or zero is unbounded.",
			},
			"max_tool_calls": {
				Type:        "integer",
				Description: "Optional maximum child tool executions; omitted or zero is unbounded.",
			},
			"max_model_requests": {
				Type:        "integer",
				Description: "Optional maximum child model requests; omitted or zero is unbounded.",
			},
			"max_elapsed_seconds": {
				Type:        "integer",
				Description: "Optional child wall-time budget in seconds; omitted or zero is unbounded.",
			},
			"max_cost_usd": {
				Type:        "number",
				Description: "Optional child model-spend ceiling in USD; omitted or zero is unbounded.",
			},
			"approval_posture": {
				Type:        "string",
				Description: "Optional child approval posture: ask, safe, auto, or yolo.",
			},
			"output_schema": {
				Type:        "string",
				Description: "Optional required structured output schema identifier.",
			},
			"initial_task": {
				Type:        "string",
				Description: "Task for action=spawn.",
			},
			"id": {
				Type:        "string",
				Description: "Child run ID. For steer, send, or cancel, may also be comma-separated IDs, agent:<name>, role:<name>, active, or all.",
			},
			"message": {
				Type:        "string",
				Description: "Message body for steer or send.",
			},
			"resources": {
				Type:        "array",
				Description: "Workspace-relative paths to claim or release, or graft entity keys such as pkg/example/example.go::decl:function_declaration::ExampleFunc:0. Claimed resources are automatically locked by the parent for regular workers (including workers with no tools); explicitly allow graft_coord (alongside read_file/edit_file) for graft-guarded writes with manual coordination, and a graft repository must exist in the workspace. Explicitly allow run_verification (alongside edit_file) if the worker should run verification after edits; otherwise the run reports incomplete.",
				Items:       &PropertySchema{Type: "string"},
			},
			"reason": {
				Type:        "string",
				Description: "Optional reason for cancellation or claim release.",
			},
			"timeout_seconds": {
				Type:        "integer",
				Description: "Spawn runtime (unlimited by default), wait limit (default 300), or total swarm deadline including queue time.",
			},
			"max_concurrency": {
				Type:        "integer",
				Description: "Run 1 to 64 swarm workers at once, subject to host limits (defaults to 4). Sweet spot: 32..64 for recon (isolation=none), 8..16 for verified overlay edits.",
			},
			"min_concurrency": {
				Type:        "integer",
				Description: "Elastic concurrency floor for active workers (recommended 8..12 for recon, 4 for overlay writes).",
			},
			"elastic": {
				Type:        "boolean",
				Description: "Adaptively scale active swarm concurrency between min_concurrency and max_concurrency (recommended true).",
			},
			"min_free_mem_mb": {
				Type:        "integer",
				Description: "Minimum free host memory floor in MB before elastic scale-up pauses or clamps concurrency (recommended 1536).",
			},
			"verify_mode": {
				Type:        "string",
				Description: "Verification strategy: standard (per-worker verified via in-flight coalescing train, recommended with verification_command=auto), adversarial (red/blue test+code split), or batch (wave-end verification only; best for mechanical waves with commit_policy=completed).",
				Enum:        []string{"standard", "adversarial", "batch"},
			},
			"max_verify_concurrency": {
				Type:        "integer",
				Description: "Maximum concurrent verification subprocesses (defaults to min(3, max(2, NumCPU/6)) when concurrency >= 2; sweet spot 2..3).",
			},
			"economy": {
				Type:        "boolean",
				Description: "Give each worker one request, no tools, and minimal effort unless overridden. Conflicting caps or tools are rejected.",
			},
			"verification_command": {Type: "string", Description: "Verification command or \"auto\" (recommended for Go overlays: Canopy derives ::decl:-targeted tests and coalesces concurrent runs on the verification train)."},
			"isolation":            {Type: "string", Description: "Workspace isolation mode: none, shared, overlay, cell, or vm.", Enum: []string{"none", "shared", "overlay", "cell", "vm"}},
			"overlay":              {Type: "boolean", Description: "Run writable swarm workers inside copy-on-write filesystem overlays and reconcile changes atomically."},
			"hydrate":              {Type: "boolean", Description: "Auto-hydrate worker prompts with Canopy structural outlines and claimed declarations."},
			"verification_wrapper": {Type: "string", Description: "Optional wrapper prepended to worker run_verification commands (for example, local-heavy)."},
			"swarm_id":             {Type: "string", Description: "Optional swarm identifier (1..48 chars of [A-Za-z0-9._-]) for live control and resume."},
			"control_dir":          {Type: "string", Description: "Optional private control directory override for live swarm inspection/control."},
			"handoff":              {Type: "boolean", Description: "Include bounded upstream worker answers/files as handoffs to dependent workers (default true)."},
			"max_retries":          {Type: "integer", Description: "Maximum automatic retries per failed worker (0..3)."},
			"fallback_model":       {Type: "string", Description: "Model to escalate to when retrying a failed worker."},
			"auto_repair":          {Type: "boolean", Description: "Spawn a repair worker inside the combined overlay on reconciliation conflict or combined verification failure."},
			"repair_model":         {Type: "string", Description: "Model used for combined-overlay auto-repair passes."},
			"max_repair_attempts":  {Type: "integer", Description: "Maximum auto-repair attempts (0..2)."},
			"commit_policy":        {Type: "string", Description: "Overlay promotion policy on partial failures: all (default) or completed.", Enum: []string{"all", "completed"}},
			"pause_after":          {Type: "array", Description: "Worker IDs that trigger a swarm pause after completing.", Items: &PropertySchema{Type: "string"}},
			"progress":             {Type: "boolean", Description: "Emit live progress lines during swarm execution."},
			"eus":                  {Type: "string", Description: "Eusocia (.eus) swarm definition or worker block(s) (for swarm or swarm_add). Compiled fields populate the request before applying explicit top-level overrides."},
			"allow_sunset":         {Type: "boolean", Description: "Allow execution of Eusocia sources whose lifecycle status is sunset."},
			"params":               {Type: "object", Description: "Typed parameter bindings for top-level `param` declarations inside an Eusocia swarm definition.", AdditionalProperties: true},
			"source": {
				Type:        "object",
				Description: "Optional declarative swarm definition in Eusocia (.eus). Compiled fields populate the swarm request before applying explicit top-level overrides.",
				Properties: map[string]PropertySchema{
					"format":       {Type: "string", Description: "Source format: eus.", Enum: []string{"eus"}},
					"text":         {Type: "string", Description: "Eusocia (.eus) document contents."},
					"allow_sunset": {Type: "boolean", Description: "Allow execution of sources whose Eusocia lifecycle is sunset."},
					"params":       {Type: "object", Description: "Typed parameter bindings for Eusocia `param` declarations.", AdditionalProperties: true},
				},
			},
			"execution_mode":          {Type: "string", Description: "Swarm worker execution mode: auto (default in-process goroutines when safe), inproc, or process (isolated child processes).", Enum: []string{"auto", "inproc", "process"}, Default: "auto"},
			"auto_commit":             {Type: "boolean", Description: "Have writable workers invoke `buckley commit` with their own model before completing / after promotion."},
			"commit_push":             {Type: "boolean", Description: "Allow worker `buckley commit` calls to push (default false)."},
			"target":                  {Type: "string", Description: "Swarm control target (worker id, index, run_id, comma-separated, active, pending, or all)."},
			"files":                   {Type: "array", Description: "Files (path[:start-end]) to inject for swarm_enrich.", Items: &PropertySchema{Type: "string"}},
			"rehydrate":               {Type: "boolean", Description: "Recompute Canopy hydration for target workers during swarm_enrich."},
			"requeue":                 {Type: "boolean", Description: "Requeue recalled worker instead of failing downstream dependencies."},
			"no_cascade":              {Type: "boolean", Description: "Prevent recall from cascading skips to downstream dependents."},
			"restart":                 {Type: "boolean", Description: "Cancel/discard and relaunch target worker during swarm_redirect."},
			"goal":                    {Type: "string", Description: "Goal description for swarm_plan."},
			"profile":                 {Type: "string", Description: "Worker profile name or alias to inspect (for swarm_profiles)."},
			"include_finished":        {Type: "boolean", Description: "Include completed, failed, and aborted swarms in swarm_list (default false)."},
			"targets":                 {Type: "array", Description: "Target paths for swarm_plan.", Items: &PropertySchema{Type: "string"}},
			"max_files_per_worker":    {Type: "integer", Description: "Shard limit per planned worker in swarm_plan (default 3)."},
			"max_entities_per_worker": {Type: "integer", Description: "Entity-slice shard limit per planned worker in swarm_plan (default 3)."},
			"file_slices":             {Type: "boolean", Description: "Plan whole-file slices instead of Canopy ::decl: entity slices in swarm_plan."},
			"auto_verify":             {Type: "boolean", Description: "Derive suggested verification commands in swarm_plan (default true)."},
			"workers": {
				Type:        "array",
				Description: "Supply 1 to 256 tasks. Each needs initial_task and a model here or at group level. The rolling limit per parent is 256 workers per minute at root and 10 when nested.",

				Items: &PropertySchema{
					Type:                 "object",
					AdditionalProperties: false,
					Required:             []string{"initial_task"},
					Properties: map[string]PropertySchema{
						"id":                   {Type: "string"},
						"depends_on":           {Type: "array", Items: &PropertySchema{Type: "string"}},
						"hydrate":              {Type: "boolean"},
						"isolation":            {Type: "string", Enum: []string{"none", "shared", "overlay", "cell", "vm"}},
						"role":                 {Type: "string", Enum: []string{"worker", "scout", "review", "reviewer", "repair", "repairer", "implementer", "entity_editor", "verifier"}},
						"gate":                 {Type: "boolean"},
						"handoff":              {Type: "boolean"},
						"max_retries":          {Type: "integer"},
						"fallback_model":       {Type: "string"},
						"pause_before":         {Type: "boolean"},
						"auto_commit":          {Type: "boolean"},
						"initial_task":         {Type: "string"},
						"model":                {Type: "string"},
						"effort":               {Type: "string"},
						"allowed_tools":        {Type: "array", Items: &PropertySchema{Type: "string"}},
						"max_model_requests":   {Type: "integer"},
						"max_tool_calls":       {Type: "integer"},
						"max_cost_usd":         {Type: "number"},
						"timeout_seconds":      {Type: "integer"},
						"verification_command": {Type: "string", Description: "Optional accepted verification command automatically executed before final synthesis when edits remain unverified."},
						"resources":            {Type: "array", Description: "Workspace-relative paths to claim, or graft entity keys such as pkg/example/example.go::decl:function_declaration::ExampleFunc:0. Claimed resources are automatically locked by the parent for regular workers (including workers with no tools); graft_coord remains available for explicit manual coordination (with read_file/edit_file), and a graft repository must exist in the workspace. Explicitly allow run_verification for verification after edits.", Items: &PropertySchema{Type: "string"}},
					},
				},
			},
		},
	}
}

func (t *SubagentTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

type userInitiatedSubagentCommandKey struct{}

// WithUserInitiatedSubagentCommand marks a trusted, explicit human control
// request. The private key cannot be forged through tool parameters; callers
// still execute through the registry and all of its middleware.
func WithUserInitiatedSubagentCommand(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, userInitiatedSubagentCommandKey{}, true)
}

func (t *SubagentTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	userInitiated, _ := ctx.Value(userInitiatedSubagentCommandKey{}).(bool)
	return t.executeWithContext(ctx, params, userInitiated)
}

// ExecuteUserCommand runs an explicit human control request. It bypasses only
// the model anti-recursion cooldown; coordinator admission, concurrency,
// workspace claims, and child execution policy remain in force.
func (t *SubagentTool) ExecuteUserCommand(ctx context.Context, params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(WithUserInitiatedSubagentCommand(ctx), params)
}

func (t *SubagentTool) executeWithContext(ctx context.Context, params map[string]any, userInitiated bool) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	action := strings.ToLower(strings.TrimSpace(delegateStringParam(params, "action")))
	if action == "" {
		action = "spawn"
	}
	coordinator := t.getCoordinator()
	switch action {
	case "spawn":
		return t.spawn(ctx, coordinator, params, userInitiated)
	case "swarm":
		return t.swarm(ctx, coordinator, params, userInitiated)
	case "list":
		return t.list(ctx, coordinator, params)
	case "status":
		run, err := t.runInCurrentSession(ctx, coordinator, delegateStringParam(params, "id"))
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return subagentRunResult(run), nil
	case "wait":
		id := delegateStringParam(params, "id")
		if _, err := t.runInCurrentSession(ctx, coordinator, id); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		seconds := parseInt(params["timeout_seconds"], 300)
		if seconds <= 0 || seconds > 3600 {
			seconds = 300
		}
		waitCtx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
		defer cancel()
		run, err := coordinator.Wait(waitCtx, id)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return subagentRunResult(run), nil
	case "steer":
		return t.messageTargets(ctx, coordinator, "steer", params)
	case "send":
		return t.messageTargets(ctx, coordinator, "send", params)
	case "messages":
		if _, err := t.runInCurrentSession(ctx, coordinator, delegateStringParam(params, "id")); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		messages, err := coordinator.Messages(ctx, delegateStringParam(params, "id"))
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"messages": messages, "count": len(messages)}}, nil
	case "cancel":
		return t.cancelTargets(ctx, coordinator, params)
	case "claim":
		id := delegateStringParam(params, "id")
		if _, err := t.runInCurrentSession(ctx, coordinator, id); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		claim, err := coordinator.Claim(ctx, agentcoord.ClaimRequest{RunID: id, Resources: delegateStringSliceParam(params, "resources")})
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"claim": claim}, DisplayData: map[string]any{"summary": fmt.Sprintf("Subagent %s claimed %d resource(s)", claim.RunID, len(claim.Resources))}, ShouldAbridge: true}, nil
	case "release":
		id := delegateStringParam(params, "id")
		if _, err := t.runInCurrentSession(ctx, coordinator, id); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		if err := coordinator.Release(ctx, agentcoord.ClaimRequest{RunID: id, Resources: delegateStringSliceParam(params, "resources")}, delegateStringParam(params, "reason")); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"id": id}, DisplayData: map[string]any{"summary": fmt.Sprintf("Subagent %s claim release recorded", id)}, ShouldAbridge: true}, nil
	case "swarm_list", "swarm_profiles", "swarm_status", "swarm_steer", "swarm_enrich", "swarm_redirect", "swarm_recall", "swarm_pause", "swarm_resume", "swarm_add", "swarm_abort", "swarm_plan":
		return t.executeSwarmControlAction(ctx, action, params)
	case "swarm_diff", "swarm_scratch_put", "swarm_scratch_query", "swarm_grant_scope", "swarm_wait_until":
		return t.executeSwarmControlActionV3(ctx, action, params)
	default:
		return &Result{Success: false, Error: fmt.Sprintf("unknown subagent action: %s", action)}, nil
	}
}

func (t *SubagentTool) SetWorkDir(workDir string) {
	t.mu.Lock()
	t.workDir = strings.TrimSpace(workDir)
	if t.runner != nil {
		t.runner.setWorkDir(workDir)
	}
	t.mu.Unlock()
}

func (t *SubagentTool) SetTelemetry(hub *telemetry.Hub, sessionID string) {
	t.mu.Lock()
	t.hub = hub
	t.session = strings.TrimSpace(sessionID)
	manager := t.manager
	t.mu.Unlock()
	if manager != nil {
		manager.SetTelemetry(hub, sessionID)
	}
}

// SetExecutionContext supplies the current run/task lineage used when this
// agent delegates again. The spawned child gets the current run as its parent;
// its own task identity remains independently generated by the coordinator.
func (t *SubagentTool) SetExecutionContext(runID, taskID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.runID = strings.TrimSpace(runID)
	t.taskID = strings.TrimSpace(taskID)
	t.mu.Unlock()
}

// SetCoordinator injects a shared AgentCoordinator. It is primarily used by
// hosts that already own durable run/evidence stores; without one, this tool
// constructs the compatible local-process adapter lazily.
func (t *SubagentTool) SetCoordinator(coordinator agentcoord.Coordinator) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.coordinator = coordinator
	t.mu.Unlock()
}

// SetEvaluator wires Arbiter delegation policy into the local coordinator.
// The existing delegation depth/rate guard remains an emergency fuse only.
func (t *SubagentTool) SetEvaluator(evaluator types.RuleEvaluator) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.evaluator = evaluator
	coordinator := t.coordinator
	t.mu.Unlock()
	if local, ok := coordinator.(*subagent.Coordinator); ok {
		local.SetAdmissionPolicy(subagent.NewArbiterAdmissionPolicy(evaluator))
	}
}

// SetDurability supplies the shared run ledger and evidence store before the
// local coordinator is first created. The tool remains usable without this
// optional adapter, but hosts that provide both stores get durable child-run
// identity, mailboxes, claims, and replayable reports.
func (t *SubagentTool) SetDurability(ledger runledger.Store, store evidence.Store) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.coordinator == nil {
		t.ledger = ledger
		t.evidence = store
	}
	runner := t.runner
	t.mu.Unlock()
	if runner != nil {
		runner.mu.Lock()
		runner.ledger = ledger
		runner.evidence = store
		runner.mu.Unlock()
	}
}

// SetModelManager supplies a shared Buckley config and initialized model
// manager for in-process swarm workers so concurrent goroutines reuse one
// provider client and HTTP connection pool without spawning child processes.
func (t *SubagentTool) SetModelManager(cfg *config.Config, mgr *model.Manager) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if cfg != nil {
		t.cfg = cfg
	}
	if mgr != nil {
		t.modelMgr = mgr
	}
	runner := t.runner
	t.mu.Unlock()
	if runner != nil {
		runner.setModelManager(cfg, mgr)
	}
}

func (t *SubagentTool) Close() error {
	t.mu.Lock()
	manager := t.manager
	t.mu.Unlock()
	if manager == nil {
		return nil
	}
	return manager.Close()
}

func (t *SubagentTool) getCoordinator() agentcoord.Coordinator {
	t.mu.Lock()
	createdManager := false
	var manager *subagent.Manager
	workDir := t.workDir
	if t.manager == nil {
		maxChild := t.maxChild
		if maxChild <= 0 {
			maxChild = subagent.DefaultMaxConcurrent
		}
		t.runner = &buckleySubagentRunner{
			command:            t.command,
			workDir:            t.workDir,
			cfg:                t.cfg,
			modelMgr:           t.modelMgr,
			modelCallerFactory: t.modelCallerFactory,
			executionMode:      t.executionMode,
			ledger:             t.ledger,
			evidence:           t.evidence,
		}
		t.manager = subagent.NewManager(t.runner, maxChild)
		t.manager.SetTelemetry(t.hub, t.session)
		createdManager = true
	}
	manager = t.manager
	if t.coordinator == nil {
		opts := []subagent.CoordinatorOption{
			subagent.WithAdmissionPolicy(subagent.NewArbiterAdmissionPolicy(t.evaluator)),
		}
		if strings.TrimSpace(t.workDir) != "" {
			opts = append(opts, subagent.WithWorkspaceRoot(t.workDir))
		}
		if t.ledger != nil || t.evidence != nil {
			opts = append(opts, subagent.WithRunLedger(t.ledger), subagent.WithEvidence(t.evidence))
		}
		t.coordinator = subagent.NewCoordinator(t.manager, opts...)
	}
	coordinator := t.coordinator
	t.mu.Unlock()

	if createdManager {
		configureSubagentPersonas(manager, workDir)
	}
	return coordinator
}

func configureSubagentPersonas(manager *subagent.Manager, workDir string) {
	if manager == nil {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	registry, err := persona.Discover(strings.TrimSpace(workDir), home)
	if err != nil {
		return
	}
	manager.SetPersonaContext(registry, persona.Persona{})
}

func (t *SubagentTool) runtimeContext() (string, string, string, types.RuleEvaluator) {
	if t == nil {
		return "", "", "", nil
	}
	t.mu.Lock()
	session, runID, taskID, evaluator := t.session, t.runID, t.taskID, t.evaluator
	t.mu.Unlock()
	return session, runID, taskID, evaluator
}

// runInCurrentSession enforces the host-supplied session boundary. An empty
// session deliberately preserves compatibility for embedded callers that do
// not wire execution lineage.
func (t *SubagentTool) runInCurrentSession(ctx context.Context, coordinator agentcoord.Coordinator, id string) (agentcoord.Run, error) {
	id = strings.TrimSpace(id)
	run, err := coordinator.Status(ctx, id)
	if err != nil {
		return agentcoord.Run{}, err
	}
	session, _, _, _ := t.runtimeContext()
	if session != "" && strings.TrimSpace(run.ParentSessionID) != session {
		return agentcoord.Run{}, fmt.Errorf("subagent not found: %s", id)
	}
	return run, nil
}

func (t *SubagentTool) spawn(ctx context.Context, coordinator agentcoord.Coordinator, params map[string]any, userInitiated bool) (*Result, error) {
	return t.spawnAdmitted(ctx, coordinator, params, userInitiated, false)
}

func (t *SubagentTool) spawnAdmitted(ctx context.Context, coordinator agentcoord.Coordinator, params map[string]any, userInitiated bool, admitted bool) (*Result, error) {
	task := delegateStringParam(params, "initial_task")
	if task == "" {
		return &Result{Success: false, Error: "initial_task parameter must be a non-empty string"}, nil
	}
	maxCostUSD, err := parseNonNegativeFloatParam(params["max_cost_usd"], 0)
	if err != nil {
		return &Result{Success: false, Error: "max_cost_usd " + err.Error()}, nil
	}
	iso := delegateStringParam(params, "isolation")
	if iso != "" && iso != "none" && iso != "shared" && iso != "overlay" && iso != "cell" && iso != "vm" {
		return &Result{Success: false, Error: fmt.Sprintf("invalid isolation %q (must be none, shared, overlay, cell, or vm)", iso)}, nil
	}
	if vw := delegateStringParam(params, "verification_wrapper"); vw != "" {
		if err := ValidateVerificationWrapper(vw); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
	}
	var sourceScope *agentcoord.SourceScope
	if value, present := params["source_scope"]; present {
		if value == nil {
			return &Result{Success: false, Error: "source_scope must be an object, not null"}, nil
		}
		data, err := json.Marshal(value)
		if err == nil {
			sourceScope = &agentcoord.SourceScope{}
			err = json.Unmarshal(data, sourceScope)
		}
		if err != nil {
			return &Result{Success: false, Error: "source_scope: " + err.Error()}, nil
		}
	}
	if !admitted {
		if err := delegationCheckWithOptions("spawn_subagent", DelegationCheckOptions{
			SkipSameToolCooldown: userInitiated,
		}); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
	}
	guard := GetDelegationGuard()
	timeout := parseInt(params["timeout_seconds"], 0)
	session, parentRunID, parentTaskID, _ := t.runtimeContext()
	metadata := map[string]string(nil)
	if parentTaskID != "" {
		metadata = map[string]string{"parent_task_id": parentTaskID}
	}
	run, err := coordinator.Spawn(ctx, agentcoord.TaskSpec{
		ParentSessionID: session,
		ParentRunID:     parentRunID,
		ID:              delegateStringParam(params, "task_id"),
		Agent:           delegateStringParam(params, "agent"),
		Spec:            delegateStringParam(params, "spec"),
		Task:            task,
		Persona:         delegateStringParam(params, "persona"),
		Model:           delegateStringParam(params, "model"),
		Effort:          delegateStringParam(params, "effort"),
		AllowedTools:    delegateStringSliceParam(params, "allowed_tools"),
		SourceScope:     sourceScope,
		StepCap:         parseInt(params["step_cap"], 0),
		TimeoutSeconds:  timeout,
		Budget: agentcoord.Budget{
			MaxToolCalls:     parseInt(params["max_tool_calls"], 0),
			MaxModelRequests: parseInt(params["max_model_requests"], 0),
			MaxElapsedSecond: parseInt(params["max_elapsed_seconds"], 0),
			MaxCostUSD:       maxCostUSD,
		},
		WorkspaceClaims:     delegateStringSliceParam(params, "resources"),
		Dependencies:        delegateStringSliceParam(params, "dependencies"),
		OutputSchema:        delegateStringParam(params, "output_schema"),
		ApprovalPosture:     delegateStringParam(params, "approval_posture"),
		VerificationCommand: delegateStringParam(params, "verification_command"),
		Isolation:           iso,
		DelegationDepth:     guard.GetCurrentDepth(),
		Metadata:            metadata,
	})
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	result := subagentRunResult(run)
	result.DisplayData = map[string]any{"summary": fmt.Sprintf("Subagent %s started", run.ID)}
	return result, nil
}

func parseNonNegativeFloatParam(value any, defaultValue float64) (float64, error) {
	if value == nil {
		return defaultValue, nil
	}
	var parsed float64
	switch typed := value.(type) {
	case float64:
		parsed = typed
	case float32:
		parsed = float64(typed)
	case int:
		parsed = float64(typed)
	case int64:
		parsed = float64(typed)
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return defaultValue, nil
		}
		var err error
		parsed, err = strconv.ParseFloat(text, 64)
		if err != nil {
			return 0, fmt.Errorf("must be a number")
		}
	default:
		return 0, fmt.Errorf("must be a number")
	}
	if parsed < 0 || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0, fmt.Errorf("must be finite and non-negative")
	}
	return parsed, nil
}

func subagentRunResult(run agentcoord.Run) *Result {
	success := run.State == agentcoord.RunQueued || run.State == agentcoord.RunRunning || run.State == agentcoord.RunCompleted
	return &Result{
		Success: success,
		Data:    map[string]any{"run": run},
		Error:   run.Result.Error,
		DisplayData: map[string]any{
			"summary": fmt.Sprintf("Subagent %s is %s", run.ID, run.State),
			"run":     subagentRunView(run, 4096),
		},
		ShouldAbridge: true,
	}
}

func delegateStringParam(params map[string]any, key string) string {
	value, _ := params[key].(string)
	return strings.TrimSpace(value)
}

func delegateStringSliceParam(params map[string]any, key string) []string {
	value, ok := params[key]
	if !ok || value == nil {
		return nil
	}
	var raw []string
	switch typed := value.(type) {
	case []string:
		raw = append(raw, typed...)
	case []any:
		for _, item := range typed {
			if text, ok := item.(string); ok {
				raw = append(raw, text)
			}
		}
	case string:
		raw = strings.Split(typed, ",")
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, exists := seen[item]; exists {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

type swarmWorkerLaunch struct {
	depRunIDs     []string
	seedChanges   []overlay.FileChange
	resumePartial []overlay.FileChange
}

type swarmOverlayBatch struct {
	reconciler            *overlay.Reconciler
	verificationWrapper   string
	executionMode         string
	swarmID               string
	scratchNamespace      string
	scratchStore          scratch.Store
	signalFn              func(ctx context.Context, workerID, action, message string, resources []string) (SwarmControlActionResult, error)
	addWorkersFn          func(SwarmAddRequest) (SwarmControlActionResult, error)
	mu                    sync.Mutex
	toolNameSets          []inProcToolNames
	workerReceipts        map[string]overlay.OverlayReceipt
	workerModes           map[string]string
	launches              map[string]swarmWorkerLaunch
	partialChanges        map[string][]overlay.FileChange
	verifyTmpPool         chan string
	verifyTmpDirs         []string
	cargoTargetPool       chan string
	cargoTargetDirs       []string
	verifySem             chan struct{}
	verifyChildGOMAXPROCS int
	egressGateway         *sandbox.EgressGateway
	egressGatewayDir      string
	gatewaySocket         string
	gatewayAllowlist      []string
	verifyTrain           *swarmVerifyTrain
	batchVerifyUsed       bool
	batchVerifyCmds       []string
}

func (b *swarmOverlayBatch) recordBatchVerifyCommand(cmd string) {
	if b == nil {
		return
	}
	trimmed := strings.TrimSpace(cmd)
	b.mu.Lock()
	b.batchVerifyUsed = true
	if trimmed != "" && !strings.EqualFold(trimmed, "auto") && !slices.Contains(b.batchVerifyCmds, trimmed) {
		b.batchVerifyCmds = append(b.batchVerifyCmds, trimmed)
	}
	b.mu.Unlock()
}

func (b *swarmOverlayBatch) resolvedCombinedVerifyCommand(defaultCmd string) string {
	trimmed := strings.TrimSpace(defaultCmd)
	if trimmed != "" {
		return trimmed
	}
	if b == nil {
		return ""
	}
	b.mu.Lock()
	used := b.batchVerifyUsed
	cmds := append([]string(nil), b.batchVerifyCmds...)
	b.mu.Unlock()
	if !used {
		return ""
	}
	if len(cmds) == 1 {
		return cmds[0]
	}
	return "auto"
}

func (b *swarmOverlayBatch) acquireVerifyTmpDir() (string, func(), error) {
	if b == nil {
		return acquirePooledTmpDir(nil, nil, nil, "buckley-inproc-gotmp-")
	}
	return acquirePooledTmpDir(b.verifyTmpPool, &b.mu, &b.verifyTmpDirs, "buckley-inproc-gotmp-")
}

func (b *swarmOverlayBatch) acquireCargoTargetDir() (string, func(), error) {
	if b == nil {
		return acquirePooledTmpDir(nil, nil, nil, "buckley-cargo-target-")
	}
	return acquirePooledTmpDir(b.cargoTargetPool, &b.mu, &b.cargoTargetDirs, "buckley-cargo-target-")
}

func acquirePooledTmpDir(pool chan string, mu *sync.Mutex, dirs *[]string, prefix string) (string, func(), error) {
	if pool != nil {
		select {
		case dir := <-pool:
			return dir, func() {
				select {
				case pool <- dir:
				default:
				}
			}, nil
		default:
		}
	}
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", nil, err
	}
	if mu != nil && dirs != nil {
		mu.Lock()
		*dirs = append(*dirs, dir)
		mu.Unlock()
		return dir, func() {
			if pool != nil {
				select {
				case pool <- dir:
					return
				default:
				}
			}
		}, nil
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

func (b *swarmOverlayBatch) cleanupVerifyTmpDirs() {
	if b == nil {
		return
	}
	b.mu.Lock()
	dirs := append(append([]string(nil), b.verifyTmpDirs...), b.cargoTargetDirs...)
	b.verifyTmpDirs = nil
	b.cargoTargetDirs = nil
	gw := b.egressGateway
	gwDir := b.egressGatewayDir
	b.egressGateway = nil
	b.egressGatewayDir = ""
	b.gatewaySocket = ""
	b.gatewayAllowlist = nil
	b.mu.Unlock()
	for _, d := range dirs {
		_ = os.RemoveAll(d)
	}
	if gw != nil {
		_ = gw.Close(context.Background())
	}
	if gwDir != "" {
		_ = os.RemoveAll(gwDir)
	}
}

func cloneOverlayChanges(changes []overlay.FileChange) []overlay.FileChange {
	if changes == nil {
		return nil
	}
	cloned := append(changes[:0:0], changes...)
	for i := range cloned {
		if changes[i].Base != nil {
			cloned[i].Base = append(changes[i].Base[:0:0], changes[i].Base...)
		}
		if changes[i].After != nil {
			cloned[i].After = append(changes[i].After[:0:0], changes[i].After...)
		}
	}
	return cloned
}

func (b *swarmOverlayBatch) recordPartialChanges(taskID string, changes []overlay.FileChange) {
	if b == nil || strings.TrimSpace(taskID) == "" || len(changes) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.partialChanges == nil {
		b.partialChanges = make(map[string][]overlay.FileChange)
	}
	b.partialChanges[taskID] = cloneOverlayChanges(changes)
}

func (b *swarmOverlayBatch) takePartialChanges(taskID string) []overlay.FileChange {
	if b == nil || strings.TrimSpace(taskID) == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	changes, ok := b.partialChanges[taskID]
	if !ok {
		return nil
	}
	delete(b.partialChanges, taskID)
	return changes
}

func (b *swarmOverlayBatch) registerWorkerLaunch(taskID string, depRunIDs []string, seedChanges, resumePartial []overlay.FileChange) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.launches == nil {
		b.launches = make(map[string]swarmWorkerLaunch)
	}
	var clonedDeps []string
	if depRunIDs != nil {
		clonedDeps = append(depRunIDs[:0:0], depRunIDs...)
	}
	b.launches[taskID] = swarmWorkerLaunch{
		depRunIDs:     clonedDeps,
		seedChanges:   cloneOverlayChanges(seedChanges),
		resumePartial: cloneOverlayChanges(resumePartial),
	}
}

func (b *swarmOverlayBatch) takeWorkerLaunch(taskID string) ([]string, []overlay.FileChange, []overlay.FileChange) {
	if b == nil || strings.TrimSpace(taskID) == "" {
		return nil, nil, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.launches[taskID]
	if !ok {
		return nil, nil, nil
	}
	delete(b.launches, taskID)
	return entry.depRunIDs, entry.seedChanges, entry.resumePartial
}

type buckleySubagentRunner struct {
	command            string
	workDir            string
	outputSpoolLimit   int64
	mu                 sync.Mutex
	initModelMu        sync.Mutex
	cfg                *config.Config
	modelMgr           *model.Manager
	modelCallerFactory func(modelID string) agentloop.ModelCaller
	executionMode      string
	ledger             runledger.Store
	evidence           evidence.Store
	activeBatch        *swarmOverlayBatch
	workerEnv          map[string]map[string]string
}

func (r *buckleySubagentRunner) registerWorkerEnv(taskID string, env map[string]string) {
	if r == nil || strings.TrimSpace(taskID) == "" || len(env) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.workerEnv == nil {
		r.workerEnv = make(map[string]map[string]string)
	}
	r.workerEnv[taskID] = mapsCloneOrNil(env)
}

func (r *buckleySubagentRunner) takeWorkerEnv(taskID string) map[string]string {
	if r == nil || strings.TrimSpace(taskID) == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	env := r.workerEnv[taskID]
	delete(r.workerEnv, taskID)
	return env
}

func (r *buckleySubagentRunner) OverlaySupported() bool {
	return r != nil && strings.TrimSpace(r.getWorkDir()) != "" && overlay.Available()
}

func (r *buckleySubagentRunner) getWorkDir() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.workDir
}

func (r *buckleySubagentRunner) setWorkDir(workDir string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.workDir = strings.TrimSpace(workDir)
}

func (r *buckleySubagentRunner) setBatch(batch *swarmOverlayBatch) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.activeBatch = batch
}

func (r *buckleySubagentRunner) clearBatch(batch *swarmOverlayBatch) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.activeBatch == batch {
		r.activeBatch = nil
	}
}

func (r *buckleySubagentRunner) currentBatch() *swarmOverlayBatch {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.activeBatch
}

func (r *buckleySubagentRunner) Run(ctx context.Context, request subagent.Request, started func(pid int)) (string, error) {
	return r.runLegacy(ctx, request, started, nil)
}

func (r *buckleySubagentRunner) RunInteractive(ctx context.Context, request subagent.Request, started func(pid int), commands <-chan subagent.CommandDelivery) (string, error) {
	return r.runLegacy(ctx, request, started, commands)
}

func (r *buckleySubagentRunner) RunCaptured(ctx context.Context, request subagent.Request, started func(pid int)) (subagent.CapturedOutput, error) {
	return r.runCaptured(ctx, request, started, nil)
}

func (r *buckleySubagentRunner) RunInteractiveCaptured(ctx context.Context, request subagent.Request, started func(pid int), commands <-chan subagent.CommandDelivery) (subagent.CapturedOutput, error) {
	return r.runCaptured(ctx, request, started, commands)
}

func (r *buckleySubagentRunner) runLegacy(ctx context.Context, request subagent.Request, started func(pid int), commands <-chan subagent.CommandDelivery) (string, error) {
	capture, runErr := r.runCaptured(ctx, request, started, commands)
	if capture.SpoolPath == "" {
		if capture.Answer != nil {
			return strings.TrimSpace(*capture.Answer), runErr
		}
		if runErr != nil {
			return "", runErr
		}
		return "", fmt.Errorf("buckley subagent output spool is unavailable")
	}
	if capture.SpoolPath != "" {
		defer os.Remove(capture.SpoolPath)
	}
	body, readErr := os.ReadFile(capture.SpoolPath)
	output := strings.TrimSpace(string(body))
	if readErr != nil {
		return output, fmt.Errorf("read buckley subagent output: %w", readErr)
	}
	if runErr != nil {
		return output, runErr
	}
	if capture.Truncated {
		return output, fmt.Errorf("buckley subagent output exceeded its %d-byte disk ceiling after observing %d bytes; result is incomplete", capture.LimitBytes, capture.ObservedBytes)
	}
	return output, nil
}

func (b *swarmOverlayBatch) recordWorkerMode(runID, mode string) {
	if b == nil || strings.TrimSpace(runID) == "" || strings.TrimSpace(mode) == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.workerModes == nil {
		b.workerModes = make(map[string]string)
	}
	b.workerModes[runID] = mode
}

func (r *buckleySubagentRunner) runCaptured(ctx context.Context, request subagent.Request, started func(pid int), commands <-chan subagent.CommandDelivery) (capture subagent.CapturedOutput, err error) {
	command := strings.TrimSpace(r.command)
	resolved := subagent.ChildContractFromRequest(request)
	runID := strings.TrimSpace(resolved.RunID)
	if runID == "" {
		runID = uuid.NewString()
		resolved.RunID = runID
	}
	parentSessionID := strings.TrimSpace(resolved.ParentSessionID)
	if parentSessionID == "" {
		parentSessionID = runID
		resolved.ParentSessionID = parentSessionID
	}
	if slices.Contains(request.AllowedTools, "graft_coord") {
		for _, tool := range request.AllowedTools {
			if tool != "graft_coord" && tool != "read_file" && tool != "search_text" && tool != "find_files" && tool != "list_directory" && tool != "code_outline" && tool != "find_symbol" && tool != "edit_file" && tool != "run_verification" {
				return subagent.CapturedOutput{}, fmt.Errorf("graft_coord subagent allows only graft_coord, read_file, edit_file, and run_verification tools, got %q", tool)
			}
		}
		if resolved.SourceScope != nil {
			return subagent.CapturedOutput{}, fmt.Errorf("graft_coord subagent does not allow source scope")
		}
		resolved.SchemaVersion = subagent.ChildContractGraftVersion
	} else {
		resolved.SchemaVersion = subagent.ChildContractAutoVersion
	}
	batch := r.currentBatch()
	var depRunIDs []string
	var seedChanges []overlay.FileChange
	var resumePartial []overlay.FileChange
	if batch != nil && strings.TrimSpace(request.TaskID) != "" {
		depRunIDs, seedChanges, resumePartial = batch.takeWorkerLaunch(request.TaskID)
	}
	workDir := r.getWorkDir()
	effectiveMode := r.getExecutionMode()
	if batch != nil && strings.TrimSpace(batch.executionMode) != "" {
		effectiveMode = strings.TrimSpace(batch.executionMode)
	}
	useInProc := shouldRunInProcess(effectiveMode, request, command)

	var worker *graft.Worker
	if !useInProc {
		var err error
		worker, err = graft.BeginWorker(workDir, resolved.RunID, resolved.ParentSessionID, request.WorkspaceClaims)
		if err != nil {
			return subagent.CapturedOutput{}, fmt.Errorf("begin graft worker: %w", err)
		}
		resolved.GraftAgentID = worker.ID()
		defer func() {
			if worker != nil {
				if cerr := worker.Close(); cerr != nil {
					err = errors.Join(err, fmt.Errorf("close graft worker: %w", cerr))
				}
			}
		}()
	}
	resolved.GraftResources = request.WorkspaceClaims
	isoMode := strings.ToLower(strings.TrimSpace(request.Isolation))
	useCell := (isoMode == overlay.ModeCell || isoMode == overlay.ModeVM) && strings.TrimSpace(workDir) != ""
	if useCell && !useInProc {
		return subagent.CapturedOutput{}, fmt.Errorf("isolation %q requires inproc execution mode so model calls stay outside the isolated cell", isoMode)
	}
	useOverlay := isoMode == overlay.ModeOverlay && strings.TrimSpace(workDir) != ""
	var sess *overlay.Session
	var snapshotWorker *graft.Worker
	if useCell {
		var cellOpts overlay.CellSessionOptions
		if isoMode == overlay.ModeVM {
			cellOpts.MinimumTier = cells.TierDedicatedVM
		}
		if batch != nil && strings.TrimSpace(batch.gatewaySocket) != "" {
			cellOpts.GatewaySocket = strings.TrimSpace(batch.gatewaySocket)
			cellOpts.Allowlist = append([]string(nil), batch.gatewayAllowlist...)
		}
		var err error
		sess, err = overlay.PrepareCellSessionWithOptions(workDir, request.WorkspaceClaims, seedChanges, cellOpts)
		if err != nil {
			return subagent.CapturedOutput{}, fmt.Errorf("prepare cell session: %w", err)
		}
		defer func() {
			if sess != nil {
				_ = sess.Close()
			}
		}()
	} else if useOverlay {
		var err error
		sess, err = overlay.PrepareSessionWithSeed(workDir, request.WorkspaceClaims, seedChanges)
		if err != nil {
			return subagent.CapturedOutput{}, fmt.Errorf("prepare overlay session: %w", err)
		}
		defer func() {
			if sess != nil {
				_ = sess.Close()
			}
		}()
		if !useInProc && sess.Backend() == overlay.BackendSnapshotDir {
			snapshotWorker, err = graft.BeginWorker(sess.Root(), resolved.RunID, resolved.ParentSessionID, request.WorkspaceClaims)
			if err != nil {
				return subagent.CapturedOutput{}, fmt.Errorf("begin snapshot graft worker: %w", err)
			}
			resolved.GraftAgentID = snapshotWorker.ID()
			defer func() {
				if snapshotWorker != nil {
					if cerr := snapshotWorker.Close(); cerr != nil {
						err = errors.Join(err, fmt.Errorf("close snapshot graft worker: %w", cerr))
					}
				}
			}()
		}
	}

	workerEnv := r.takeWorkerEnv(request.TaskID)

	var runErr error
	if useInProc {
		batch.recordWorkerMode(request.ID, executionModeInProc)
		capture, runErr = r.runInProcess(ctx, request, resolved, workDir, sess, worker, snapshotWorker, batch, workerEnv, started, commands)
	} else {
		batch.recordWorkerMode(request.ID, executionModeProcess)
		capture, runErr = r.runSubprocessCaptured(ctx, request, resolved, command, workDir, sess, batch, workerEnv, started, commands)
	}

	if runErr == nil && sess != nil {
		if status, incomplete := detectDeclaredIncompleteStatus(capturedAnswerPrefix(capture)); incomplete {
			runErr = fmt.Errorf("worker declared incomplete status (%s); refusing to promote overlay", status)
		}
	}
	if runErr != nil {
		if sess != nil && batch != nil && strings.TrimSpace(request.TaskID) != "" {
			if partial, chErr := sess.Changes(); chErr == nil {
				if merged := mergeOverlayChanges(resumePartial, partial); len(merged) > 0 {
					batch.recordPartialChanges(request.TaskID, merged)
				}
			}
		}
		return capture, runErr
	}
	if snapshotWorker != nil {
		if cerr := snapshotWorker.Close(); cerr != nil {
			return capture, fmt.Errorf("close snapshot graft worker: %w", cerr)
		}
		snapshotWorker = nil
	}
	if sess != nil {
		if batch != nil && batch.reconciler != nil {
			changes, chErr := sess.Changes()
			if chErr != nil {
				return capture, fmt.Errorf("overlay changes: %w", chErr)
			}
			if len(resumePartial) > 0 {
				changes = mergeOverlayChanges(resumePartial, changes)
			}
			if err := batch.reconciler.StageWithDeps(request.ID, depRunIDs, sess.Backend(), changes); err != nil {
				return capture, fmt.Errorf("stage overlay changes: %w", err)
			}
			relPaths := make([]string, 0, len(changes))
			for _, change := range changes {
				relPaths = append(relPaths, change.RelPath)
			}
			batch.mu.Lock()
			if batch.workerReceipts == nil {
				batch.workerReceipts = make(map[string]overlay.OverlayReceipt)
			}
			batch.workerReceipts[request.ID] = overlay.OverlayReceipt{Backend: string(sess.Backend()), PromotedFiles: relPaths}
			batch.mu.Unlock()
		} else {
			rec, rErr := overlay.NewReconciler(workDir)
			if rErr != nil {
				return capture, fmt.Errorf("create overlay reconciler: %w", rErr)
			}
			if _, rErr := rec.PromoteSingle(request.ID, sess); rErr != nil {
				return capture, fmt.Errorf("promote overlay changes: %w", rErr)
			}
		}
	}
	return capture, nil
}

var declaredIncompleteStatuses = map[string]bool{
	"incomplete": true,
	"failed":     true,
	"blocked":    true,
	"aborted":    true,
	"partial":    true,
	"unfinished": true,
}

func detectDeclaredIncompleteStatus(answer string) (string, bool) {
	lines := strings.Split(answer, "\n")
	checked := 0
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			break
		}
		checked++
		if checked > 5 {
			break
		}
		cleaned := strings.TrimLeft(trimmed, "#*_-> \t")
		if len(cleaned) < len("status:") || !strings.EqualFold(cleaned[:len("status:")], "status:") {
			continue
		}
		rest := strings.TrimSpace(cleaned[len("status:"):])
		rest = strings.TrimLeft(rest, "*_`[: \t")
		if rest == "" {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		word := strings.ToLower(strings.Trim(fields[0], "*_`[]:,.;—- \t"))
		if declaredIncompleteStatuses[word] {
			return word, true
		}
	}
	return "", false
}

func capturedAnswerPrefix(capture subagent.CapturedOutput) string {
	if capture.Answer != nil && strings.TrimSpace(*capture.Answer) != "" {
		return *capture.Answer
	}
	if strings.TrimSpace(capture.Preview) != "" {
		return capture.Preview
	}
	if capture.SpoolPath != "" {
		f, err := os.Open(capture.SpoolPath)
		if err != nil {
			return ""
		}
		defer f.Close()
		var buf [2048]byte
		n, _ := f.Read(buf[:])
		if n > 0 {
			return string(buf[:n])
		}
	}
	return ""
}

func (r *buckleySubagentRunner) runSubprocessCaptured(
	ctx context.Context,
	request subagent.Request,
	resolved subagent.ChildContract,
	command string,
	workDir string,
	sess *overlay.Session,
	batch *swarmOverlayBatch,
	workerEnv map[string]string,
	started func(pid int),
	commands <-chan subagent.CommandDelivery,
) (subagent.CapturedOutput, error) {
	if command == "" {
		command = os.Args[0]
		if _, err := os.Stat(command); err != nil {
			resolvedBin, lookupErr := exec.LookPath("buckley")
			if lookupErr != nil {
				return subagent.CapturedOutput{}, fmt.Errorf("buckley executable not found")
			}
			command = resolvedBin
		}
	}
	args, cleanup, err := subagentCommandArgs(request)
	if err != nil {
		return subagent.CapturedOutput{}, err
	}
	defer cleanup()
	args, taskStdin := largeTaskStdin(args, request.Task)
	contract, err := subagent.EncodeChildContract(resolved)
	if err != nil {
		return subagent.CapturedOutput{}, err
	}
	var mailbox *subagent.FileMailbox
	if commands != nil {
		mailbox, err = subagent.NewFileMailbox()
		if err != nil {
			return subagent.CapturedOutput{}, err
		}
		defer mailbox.Close()
	}
	usagePath := ""
	if usageDir, err := os.MkdirTemp("", "buckley-child-usage-"); err == nil {
		defer os.RemoveAll(usageDir)
		if usageFile, err := os.CreateTemp(usageDir, "usage-*"); err == nil {
			usagePath = usageFile.Name()
			if err := usageFile.Close(); err != nil {
				usagePath = ""
			}
		}
	}
	execBin, execArgs, execDir := command, args, workDir
	if sess != nil {
		execBin, execArgs, execDir = sess.WrapCommand(command, args)
	}
	goTmpDir := ""
	if sess != nil {
		goTmpDir, err = os.MkdirTemp("", "buckley-overlay-gotmp-")
		if err != nil {
			return subagent.CapturedOutput{}, fmt.Errorf("create overlay GOTMPDIR: %w", err)
		}
		defer os.RemoveAll(goTmpDir)
	}
	cmd := exec.CommandContext(ctx, execBin, execArgs...)
	cleanupProcess := configureSubagentCancellation(cmd)
	defer cleanupProcess()
	cmd.Dir = execDir
	cmd.Env = replaceEnvironmentValue(GetDelegationGuard().PrepareChildEnv(), subagent.ChildContractEnv, contract)
	if os.Getenv("GRAFT_LOCK_WAIT_MS") == "" {
		cmd.Env = replaceEnvironmentValue(cmd.Env, "GRAFT_LOCK_WAIT_MS", "15000")
	}
	if goTmpDir != "" {
		cmd.Env = replaceEnvironmentValue(cmd.Env, "GOTMPDIR", goTmpDir)
	}
	if batch != nil && batch.verificationWrapper != "" {
		cmd.Env = replaceEnvironmentValue(cmd.Env, "BUCKLEY_VERIFICATION_WRAPPER", batch.verificationWrapper)
	}
	for k, v := range workerEnv {
		cmd.Env = replaceEnvironmentValue(cmd.Env, k, v)
	}
	if taskStdin != nil {
		cmd.Stdin = taskStdin
		cmd.Env = replaceEnvironmentValue(cmd.Env, subagent.ChildTaskStdinEnv, subagent.ChildTaskStdinMarker)
	}
	if mailbox != nil {
		cmd.Env = replaceEnvironmentValue(cmd.Env, subagent.ChildMailboxEnv, mailbox.Path())
	}
	if usagePath != "" {
		cmd.Env = replaceEnvironmentValue(cmd.Env, childUsagePathEnv, usagePath)
	}
	limit := r.outputSpoolLimit
	if limit <= 0 {
		limit = subagent.DefaultOutputSpoolLimit
	}
	spool, err := newBoundedSubagentSpool(limit)
	if err != nil {
		return subagent.CapturedOutput{}, err
	}
	answerCapture := commandoutput.NewCapture(subagentOutputPreviewLimit)
	cmd.Stdout = io.MultiWriter(spool, answerCapture)
	cmd.Stderr = spool
	if err := cmd.Start(); err != nil {
		_ = spool.remove()
		return subagent.CapturedOutput{}, fmt.Errorf("start buckley subagent: %w", err)
	}
	if started != nil {
		started(cmd.Process.Pid)
	}
	stopRelay := make(chan struct{})
	relayStopped := make(chan struct{})
	if mailbox != nil {
		go relaySubagentCommands(ctx, mailbox, commands, stopRelay, relayStopped)
	} else {
		close(relayStopped)
	}
	runErr := cmd.Wait()
	close(stopRelay)
	<-relayStopped
	capture, captureErr := spool.finish()
	if usagePath != "" {
		capture.Usage = readChildUsageFile(usagePath)
	}
	answer, answerTruncated := answerCapture.Finish()
	capture.Answer = &answer
	if captureErr != nil {
		if runErr != nil {
			return capture, fmt.Errorf("buckley subagent: %v; capture output: %w", runErr, captureErr)
		}
		return capture, fmt.Errorf("capture buckley subagent output: %w", captureErr)
	}
	if runErr != nil {
		return capture, fmt.Errorf("buckley subagent: %w", runErr)
	}
	if answerTruncated && !capture.Truncated {
		return capture, fmt.Errorf("buckley subagent answer exceeded its %d-byte preview limit; result is incomplete", subagentOutputPreviewLimit)
	}
	return capture, nil
}

const subagentOutputPreviewLimit = 256 * 1024

type boundedSubagentSpool struct {
	mu       sync.Mutex
	file     *os.File
	limit    int64
	written  int64
	observed int64
}

func newBoundedSubagentSpool(limit int64) (*boundedSubagentSpool, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("subagent output spool limit must be positive")
	}
	file, err := os.CreateTemp("", "buckley-subagent-output-*.log")
	if err != nil {
		return nil, fmt.Errorf("create subagent output spool: %w", err)
	}
	return &boundedSubagentSpool{file: file, limit: limit}, nil
}

func (s *boundedSubagentSpool) Write(p []byte) (int, error) {
	if s == nil || s.file == nil {
		return 0, fmt.Errorf("subagent output spool is closed")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	original := len(p)
	s.observed += int64(original)
	remaining := s.limit - s.written
	if remaining <= 0 {
		return original, nil
	}
	retained := p
	if int64(len(retained)) > remaining {
		retained = retained[:int(remaining)]
	}
	written, err := s.file.Write(retained)
	s.written += int64(written)
	if err != nil {
		return written, err
	}
	if written != len(retained) {
		return written, io.ErrShortWrite
	}
	// Discarding bytes beyond the explicit ceiling is intentional. Returning
	// the original length keeps a verbose child from failing on a closed pipe;
	// Manager turns this into an explicit incomplete terminal result.
	return original, nil
}

func (s *boundedSubagentSpool) finish() (subagent.CapturedOutput, error) {
	if s == nil || s.file == nil {
		return subagent.CapturedOutput{}, fmt.Errorf("subagent output spool is unavailable")
	}
	s.mu.Lock()
	path := s.file.Name()
	written := s.written
	observed := s.observed
	closeErr := s.file.Close()
	s.file = nil
	s.mu.Unlock()
	capture := subagent.CapturedOutput{
		SpoolPath:     path,
		ObservedBytes: observed,
		CapturedBytes: written,
		LimitBytes:    s.limit,
		Truncated:     observed > written,
	}
	if closeErr != nil {
		return capture, closeErr
	}
	preview, err := readSubagentSpoolPreview(path, written)
	if err != nil {
		return capture, err
	}
	capture.Preview = preview
	return capture, nil
}

func (s *boundedSubagentSpool) remove() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	path := ""
	if s.file != nil {
		path = s.file.Name()
		_ = s.file.Close()
		s.file = nil
	}
	s.mu.Unlock()
	if path == "" {
		return nil
	}
	return os.Remove(path)
}

func readSubagentSpoolPreview(path string, size int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if size <= subagentOutputPreviewLimit {
		body, err := io.ReadAll(io.LimitReader(file, size))
		return strings.TrimSpace(string(body)), err
	}
	const marker = "\n... subagent output preview elided ...\n"
	half := (subagentOutputPreviewLimit - len(marker)) / 2
	head := make([]byte, half)
	if _, err := io.ReadFull(file, head); err != nil {
		return "", err
	}
	tail := make([]byte, half)
	if _, err := file.ReadAt(tail, size-int64(half)); err != nil {
		return "", err
	}
	return strings.TrimSpace(string(head) + marker + string(tail)), nil
}

func relaySubagentCommands(ctx context.Context, mailbox *subagent.FileMailbox, commands <-chan subagent.CommandDelivery, stop <-chan struct{}, stopped chan<- struct{}) {
	defer close(stopped)
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case delivery, ok := <-commands:
			if !ok {
				return
			}
			delivery.Acknowledge(mailbox.Append(delivery.Message))
		}
	}
}

func subagentCommandArgs(request subagent.Request) ([]string, func(), error) {
	if agent := strings.TrimSpace(request.Agent); agent != "" {
		args := []string{"agent", "run", "--project"}
		if spec := strings.TrimSpace(request.Spec); spec != "" {
			args = append(args, "--spec", spec)
		}
		return append(args, agent, request.Task), func() {}, nil
	}

	file, err := os.CreateTemp("", "buckley-subagent-*.yaml")
	if err != nil {
		return nil, nil, fmt.Errorf("create generic subagent profile: %w", err)
	}
	path := file.Name()
	const profile = "version: buckley.agent/v1\nname: buckley-subprocess\nsubagents:\n  - name: worker\n"
	if _, err := file.WriteString(profile); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, nil, fmt.Errorf("write generic subagent profile: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return nil, nil, fmt.Errorf("close generic subagent profile: %w", err)
	}
	return []string{"agent", "run", path, "worker", request.Task}, func() { _ = os.Remove(path) }, nil
}

const largeSubagentTaskThreshold = 16 * 1024

func largeTaskStdin(args []string, task string) ([]string, *strings.Reader) {
	if len(task) <= largeSubagentTaskThreshold || len(args) == 0 {
		return args, nil
	}
	out := append([]string(nil), args...)
	out[len(out)-1] = subagent.ChildTaskSentinel(task)
	return out, strings.NewReader(task)
}

func replaceEnvironmentValue(env []string, key, value string) []string {
	prefix := key + "="
	out := append([]string(nil), env...)
	for i, entry := range out {
		if strings.HasPrefix(entry, prefix) {
			out[i] = prefix + value
			return out
		}
	}
	return append(out, prefix+value)
}
