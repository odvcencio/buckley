package builtin

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/overlay"
)

// EusociaTool exposes Eusocia (.eus) compilation, diagnostics, templates, and
// run lifecycle operations (`check`, `explain`, `run`, `resume`, `status`,
// `pause`, `stop`, `runs`, `history`, `templates`, `sunset`) as a governed
// builtin tool. `check` and `templates` run purely in-process; execution and
// lifecycle actions invoke `buckley eusocia` directly without a shell.
type EusociaTool struct {
	workDirAware
	// Executable overrides the Buckley binary; empty resolves the running
	// binary or a PATH lookup (see resolveBuckleyExecutable).
	Executable string
}

var eusociaRunCLI = runBuckleyCLI

var eusociaActions = []string{
	"check", "plan", "explain", "run", "resume", "status",
	"pause", "stop", "runs", "history", "templates", "sunset",
}

var eusociaActionSet = map[string]bool{
	"check": true, "plan": true, "explain": true, "run": true, "resume": true,
	"status": true, "pause": true, "stop": true, "runs": true,
	"history": true, "templates": true, "sunset": true,
}

func (t *EusociaTool) Name() string { return "eusocia" }

func (t *EusociaTool) Description() string {
	return "Manage Eusocia (.eus) pipelines and workflows: compile/validate configs (check), generate swarm plans in-process (plan), inspect embedded templates (templates), explain run plans, launch or resume durable runs, check status, pause, stop, list runs/history, and sunset old configs."
}

func (t *EusociaTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action": {
				Type:        "string",
				Description: "Eusocia operation to run.",
				Enum:        append([]string(nil), eusociaActions...),
			},
			"path": {
				Type:        "string",
				Description: "Workspace-relative .eus file path or @template reference (for check, explain, run, optional for resume, required file path for sunset).",
			},
			"run_id": {
				Type:        "string",
				Description: "Eusocia run or swarm ID (required for resume, status, pause, stop).",
			},
			"template": {
				Type:        "string",
				Description: "Optional template name (with or without leading @) to inspect full source during templates.",
			},
			"pipeline": {
				Type:        "string",
				Description: "Optional pipeline name filter/override (for run, resume, runs, history, sunset).",
			},
			"params": {
				Type:                 "object",
				Description:          "Optional key/value parameters passed as --param K=V for explain/run/resume (and bound during in-process check).",
				AdditionalProperties: true,
			},
			"status": {
				Type:        "string",
				Description: "Optional status filter for runs (waiting, running, ok, failed).",
				Enum:        []string{"", "waiting", "running", "ok", "failed"},
			},
			"reason": {
				Type:        "string",
				Description: "Reason for pause, stop, or sunset (required for sunset).",
			},
			"replaced_by": {
				Type:        "string",
				Description: "Optional replacement .eus path recorded when sunsetting a pipeline.",
			},
			"allow_sunset": {
				Type:        "boolean",
				Description: "Allow sunset configs during check, explain, run, or resume.",
				Default:     false,
			},
			"events": {
				Type:        "boolean",
				Description: "Include journal event history when querying status.",
				Default:     false,
			},
			"targets": {
				Type:        "array",
				Description: "Files or directories to include in an in-process plan.",
				Items:       &PropertySchema{Type: "string"},
			},
			"goal": {
				Type:        "string",
				Description: "Goal or initial task for an in-process plan.",
			},
			"model": {
				Type:        "string",
				Description: "Optional model used for planned workers.",
			},
			"effort": {
				Type:        "string",
				Description: "Optional effort setting for planned workers.",
			},
			"isolation": {
				Type:        "string",
				Description: "Optional isolation setting for planned workers.",
			},
			"max_concurrency": {
				Type:        "integer",
				Description: "Optional maximum number of concurrent workers.",
			},
			"file_slices": {
				Type:        "boolean",
				Description: "Plan file-level slices and dependency waves instead of entity slices.",
			},
			"auto_verify": {
				Type:        "boolean",
				Description: "Automatically include verification work in the plan.",
				Default:     true,
			},
			"calibrate": {
				Type:        "boolean",
				Description: "Calibrate the plan from Corkscrew history.",
				Default:     true,
			},
			"promote_incremental": {
				Type:        "boolean",
				Description: "Promote successful incremental work automatically.",
				Default:     true,
			},
			"verify_timeout_seconds": {
				Type:        "number",
				Description: "Optional verification timeout in seconds; must be non-negative.",
			},
			"write_to": {
				Type:        "string",
				Description: "Optional workspace-relative .eus path where a generated plan is written.",
			},
			"timeout_seconds": {
				Type:        "integer",
				Description: "Timeout for subprocess execution actions in seconds (overrides default).",
			},
		},
		Required: []string{"action"},
	}
}

func (t *EusociaTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *EusociaTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if params == nil {
		params = map[string]any{}
	}
	action := strings.ToLower(strings.TrimSpace(getStringParam(params, "action")))
	if action == "" {
		return &Result{Success: false, Error: "action is required"}, nil
	}
	if !eusociaActionSet[action] {
		return &Result{Success: false, Error: fmt.Sprintf("invalid action %q (want one of %s)", action, strings.Join(eusociaActions, ", "))}, nil
	}

	workDir := ""
	executable := ""
	var env map[string]string
	maxOutputBytes := 0
	if t != nil {
		workDir = t.currentWorkDir()
		executable = t.Executable
		env = t.currentEnv()
		maxOutputBytes = t.currentMaxOutputBytes()
		var cancel context.CancelFunc
		ctx, cancel = t.execContextWithParent(ctx)
		defer cancel()
	}
	switch action {
	case "plan":
		return t.executePlan(workDir, params)
	case "check":
		return t.executeCheck(workDir, params)
	case "templates":
		return t.executeTemplates(params)
	}

	args, parseJSON, err := buildEusociaCLIArgs(action, workDir, params)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	opts := buckleyCLIRunOptions{
		Executable:     executable,
		WorkDir:        workDir,
		Env:            env,
		MaxOutputBytes: maxOutputBytes,
		Args:           args,
		ParseJSON:      parseJSON,
	}
	if raw, ok := params["timeout_seconds"]; ok && raw != nil {
		secs, err := positiveIntParameter("timeout_seconds", raw)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		opts.Timeout = time.Duration(secs) * time.Second
	}
	return eusociaRunCLI(ctx, opts)
}

func (t *EusociaTool) executeTemplates(params map[string]any) (*Result, error) {
	tmpl := strings.TrimSpace(getStringParam(params, "template"))
	if tmpl != "" {
		if strings.ContainsRune(tmpl, 0) {
			return &Result{Success: false, Error: "template parameter cannot contain NUL"}, nil
		}
		ref := "@" + strings.TrimPrefix(tmpl, "@")
		resolvedName, src, _, err := pkgeusocia.ResolveTemplate(ref)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		cleanName := strings.TrimSuffix(strings.TrimPrefix(resolvedName, "@"), ".eus")
		return &Result{
			Success: true,
			Data: map[string]any{
				"name":   cleanName,
				"ref":    "@" + cleanName,
				"source": string(src),
			},
		}, nil
	}

	templates := pkgeusocia.ListTemplates()
	items := make([]map[string]any, 0, len(templates))
	for _, info := range templates {
		items = append(items, map[string]any{
			"name":        info.Name,
			"ref":         "@" + info.Name,
			"description": info.Description,
		})
	}
	return &Result{
		Success: true,
		Data: map[string]any{
			"templates": items,
			"count":     len(items),
		},
	}, nil
}

func (t *EusociaTool) executePlan(workDir string, params map[string]any) (*Result, error) {
	targets := delegateStringSliceParam(params, "targets")
	cleanTargets := make([]string, 0, len(targets))
	for _, target := range targets {
		if target = strings.TrimSpace(target); target != "" {
			cleanTargets = append(cleanTargets, target)
		}
	}
	if len(cleanTargets) == 0 {
		return &Result{Success: false, Error: "targets are required for plan"}, nil
	}
	goal := strings.TrimSpace(delegateStringParam(params, "goal"))
	if goal == "" {
		return &Result{Success: false, Error: "goal is required for plan"}, nil
	}

	autoVerify := true
	if raw, ok := params["auto_verify"]; ok {
		autoVerify = parseBoolParam(raw, true)
	}
	calibrate := parseBoolParam(params["calibrate"], true)
	promoteIncremental := parseBoolParam(params["promote_incremental"], true)
	verifyTimeoutSeconds := float64(0)
	if raw, ok := params["verify_timeout_seconds"]; ok {
		switch value := raw.(type) {
		case float64:
			verifyTimeoutSeconds = value
		case float32:
			verifyTimeoutSeconds = float64(value)
		case int:
			verifyTimeoutSeconds = float64(value)
		case int8:
			verifyTimeoutSeconds = float64(value)
		case int16:
			verifyTimeoutSeconds = float64(value)
		case int32:
			verifyTimeoutSeconds = float64(value)
		case int64:
			verifyTimeoutSeconds = float64(value)
		case uint:
			verifyTimeoutSeconds = float64(value)
		case uint8:
			verifyTimeoutSeconds = float64(value)
		case uint16:
			verifyTimeoutSeconds = float64(value)
		case uint32:
			verifyTimeoutSeconds = float64(value)
		case uint64:
			verifyTimeoutSeconds = float64(value)
		default:
			return &Result{Success: false, Error: "verify_timeout_seconds must be a non-negative number"}, nil
		}
		if verifyTimeoutSeconds < 0 || math.IsNaN(verifyTimeoutSeconds) || math.IsInf(verifyTimeoutSeconds, 0) {
			return &Result{Success: false, Error: "verify_timeout_seconds must be a non-negative number"}, nil
		}
	}
	fileSlices := parseBoolParam(params["file_slices"], false)
	opts := overlay.PlanOptions{
		Model:          delegateStringParam(params, "model"),
		Effort:         delegateStringParam(params, "effort"),
		Isolation:      delegateStringParam(params, "isolation"),
		MaxConcurrency:       parseInt(params["max_concurrency"], 0),
		AutoVerify:           autoVerify,
		PromoteIncremental:   promoteIncremental,
		VerifyTimeoutSeconds: verifyTimeoutSeconds,
	}
	if calibrate {
		opts.Calibration = pkgeusocia.CalibratePlanFromHistory(workDir, "", "", opts.Model)
	}
	var (
		plan overlay.SwarmPlan
		err  error
	)
	if fileSlices {
		plan, err = overlay.PlanSwarmDAG(workDir, goal, cleanTargets, opts)
	} else {
		plan, err = overlay.PlanEntitySlices(workDir, goal, cleanTargets, opts)
	}
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	eusBytes, err := pkgeusocia.RenderPlanEUS(plan)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	compiled, compileErr := pkgeusocia.CompileSwarm("plan.eus", eusBytes, pkgeusocia.CompileOptions{CheckClaims: true})
	if compileErr != nil || eusocia.HasErrors(compiled.Diagnostics) {
		messages := make([]string, 0, len(compiled.Diagnostics)+1)
		for _, diagnostic := range compiled.Diagnostics {
			if formatted := strings.TrimSpace(diagnostic.Format()); formatted != "" {
				messages = append(messages, formatted)
			}
		}
		if compileErr != nil {
			messages = append(messages, compileErr.Error())
		}
		return &Result{Success: false, Error: strings.Join(messages, "\n")}, nil
	}

	data := map[string]any{
		"eus":        string(eusBytes),
		"workers":    len(plan.Workers),
		"waves":      plan.Waves,
		"calibrated": opts.Calibration != nil,
	}
	if opts.Calibration != nil {
		data["calibration"] = opts.Calibration
	}
	writeTo := strings.TrimSpace(getStringParam(params, "write_to"))
	if writeTo != "" {
		if !strings.HasSuffix(writeTo, ".eus") {
			return &Result{Success: false, Error: "write_to must end in .eus"}, nil
		}
		outputPath, err := eusociaPlanOutputPath(workDir, writeTo)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("create output directory: %v", err)}, nil
		}
		// Re-check after creating parents so pre-existing symlinks cannot route
		// the write outside the workspace.
		outputPath, err = eusociaPlanOutputPath(workDir, writeTo)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		if err := os.WriteFile(outputPath, eusBytes, 0o644); err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("write plan: %v", err)}, nil
		}
		if err := os.Chmod(outputPath, 0o644); err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("set plan permissions: %v", err)}, nil
		}
		data["path"] = writeTo
	}
	return &Result{
		Success: true,
		Data:    data,
		DisplayData: map[string]any{
			"summary": fmt.Sprintf("planned %d workers across %d waves (.eus)", len(plan.Workers), len(plan.Waves)),
		},
	}, nil
}

func eusociaPlanOutputPath(workDir, rel string) (string, error) {
	if strings.ContainsRune(rel, 0) || filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" {
		return "", fmt.Errorf("write_to must be a workspace-relative path")
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == ".." {
			return "", fmt.Errorf("write_to cannot traverse outside the workspace")
		}
	}
	clean := filepath.Clean(rel)
	if clean == "." || clean == "" {
		return "", fmt.Errorf("write_to must name a file")
	}
	root, err := filepath.Abs(workDir)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	target := filepath.Join(root, clean)
	if !pathWithinDirectory(root, target) {
		return "", fmt.Errorf("write_to must stay inside the workspace")
	}

	// Resolve the nearest existing ancestor (including the target itself) so
	// symlinks are checked even when the final file or parent does not exist.
	ancestor := target
	for {
		if _, err := os.Lstat(ancestor); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("inspect write_to: %w", err)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", fmt.Errorf("cannot resolve write_to")
		}
		ancestor = parent
	}
	resolvedAncestor, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", fmt.Errorf("resolve write_to: %w", err)
	}
	suffix, err := filepath.Rel(ancestor, target)
	if err != nil {
		return "", fmt.Errorf("resolve write_to: %w", err)
	}
	resolvedTarget := filepath.Join(resolvedAncestor, suffix)
	if !pathWithinDirectory(root, resolvedTarget) {
		return "", fmt.Errorf("write_to resolves outside the workspace")
	}
	return target, nil
}

func pathWithinDirectory(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (t *EusociaTool) executeCheck(workDir string, params map[string]any) (*Result, error) {
	rawPath := strings.TrimSpace(getStringParam(params, "path"))
	if rawPath == "" {
		return &Result{Success: false, Error: "path is required for check"}, nil
	}
	if strings.ContainsRune(rawPath, 0) {
		return &Result{Success: false, Error: "path parameter cannot contain NUL"}, nil
	}
	allowSunset, _, err := experimentBoolParam(params, "allow_sunset")
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	parsedParams, err := parseEusociaCompileParams(params["params"])
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	var (
		displayPath string
		src         []byte
	)
	if tplName, tplSrc, isTpl, rerr := pkgeusocia.ResolveTemplate(rawPath); isTpl {
		if rerr != nil {
			return &Result{Success: false, Error: rerr.Error()}, nil
		}
		displayPath = tplName
		src = tplSrc
	} else {
		resolved, verr := validateWorkDirRelativePath(workDir, rawPath)
		if verr != nil {
			return &Result{Success: false, Error: fmt.Sprintf("invalid path: %v", verr)}, nil
		}
		data, rerr := os.ReadFile(resolved)
		if rerr != nil {
			return &Result{Success: false, Error: fmt.Sprintf("read %s: %v", rawPath, rerr)}, nil
		}
		displayPath = rawPath
		src = data
	}

	return compileEUSSourceResult(workDir, displayPath, src, pkgeusocia.CompileOptions{
		AllowSunset: allowSunset,
		CheckClaims: true,
		WorkDir:     workDir,
		Params:      parsedParams,
	}), nil
}

// compileEUSSourceResult compiles a .eus source buffer and formats diagnostics
// and worker claim warnings consistently for both eusocia_check and eusocia check.
func compileEUSSourceResult(workDir, displayPath string, src []byte, opts pkgeusocia.CompileOptions) *Result {
	res, compileErr := pkgeusocia.CompileEUS(displayPath, src, opts)

	diagSeen := make(map[string]struct{}, len(res.Diagnostics))
	diags := make([]string, 0, len(res.Diagnostics))
	for _, d := range res.Diagnostics {
		formatted := strings.TrimSpace(d.Format())
		if formatted == "" {
			continue
		}
		if _, dup := diagSeen[formatted]; dup {
			continue
		}
		diagSeen[formatted] = struct{}{}
		diags = append(diags, formatted)
	}

	valid := compileErr == nil && !eusocia.HasErrors(res.Diagnostics)
	if !valid && len(diags) == 0 && compileErr != nil {
		diags = append(diags, compileErr.Error())
	}

	workerCount, warnings := summarizeCompiledEUSWorkers(workDir, res)
	data := map[string]any{
		"valid":              valid,
		"path":               displayPath,
		"has_swarm":          res.HasSwarm,
		"has_pipeline_nodes": res.HasPipelineNodes,
		"worker_count":       workerCount,
		"diagnostics":        diags,
	}
	if len(warnings) > 0 {
		data["warnings"] = warnings
	}

	errMsg := ""
	if !valid {
		switch {
		case compileErr != nil && !eusocia.HasErrors(res.Diagnostics):
			errMsg = compileErr.Error()
		case len(diags) > 0:
			errMsg = strings.Join(diags, "\n")
		case compileErr != nil:
			errMsg = compileErr.Error()
		}
	}
	return &Result{
		Success: valid,
		Error:   errMsg,
		Data:    data,
	}
}

func buildEusociaCLIArgs(action, workDir string, params map[string]any) ([]string, bool, error) {
	args := []string{"eusocia", action}
	if strings.TrimSpace(workDir) != "" {
		args = append(args, "--dir="+workDir)
	}

	allowSunset, _, err := experimentBoolParam(params, "allow_sunset")
	if err != nil {
		return nil, false, err
	}
	events, _, err := experimentBoolParam(params, "events")
	if err != nil {
		return nil, false, err
	}

	rawPath := strings.TrimSpace(getStringParam(params, "path"))
	runID := strings.TrimSpace(getStringParam(params, "run_id"))
	pipeline := strings.TrimSpace(getStringParam(params, "pipeline"))
	statusFilter := strings.TrimSpace(getStringParam(params, "status"))
	reason := strings.TrimSpace(getStringParam(params, "reason"))
	replacedBy := strings.TrimSpace(getStringParam(params, "replaced_by"))

	for field, val := range map[string]string{
		"path":        rawPath,
		"run_id":      runID,
		"pipeline":    pipeline,
		"status":      statusFilter,
		"reason":      reason,
		"replaced_by": replacedBy,
	} {
		if strings.ContainsRune(val, 0) {
			return nil, false, fmt.Errorf("%s cannot contain NUL", field)
		}
	}

	resolveTargetRef := func(raw string, allowTemplate bool) (string, error) {
		if allowTemplate && strings.HasPrefix(raw, "@") {
			if _, _, _, rerr := pkgeusocia.ResolveTemplate(raw); rerr != nil {
				return "", rerr
			}
			return raw, nil
		}
		if err := validateGoalOpsPositional("path", raw); err != nil {
			return "", err
		}
		resolved, verr := validateWorkDirRelativePath(workDir, raw)
		if verr != nil {
			return "", fmt.Errorf("invalid path: %w", verr)
		}
		if strings.TrimSpace(workDir) != "" {
			if rel, rerr := filepath.Rel(workDir, resolved); rerr == nil && rel != "" && !strings.HasPrefix(rel, "..") {
				return rel, nil
			}
		}
		return resolved, nil
	}

	paramArgs, err := formatEusociaParamFlags(params["params"])
	if err != nil {
		return nil, false, err
	}

	parseJSON := true
	switch action {
	case "explain":
		if rawPath == "" {
			return nil, false, fmt.Errorf("path is required for explain")
		}
		ref, err := resolveTargetRef(rawPath, true)
		if err != nil {
			return nil, false, err
		}
		if allowSunset {
			args = append(args, "--allow-sunset")
		}
		args = append(args, paramArgs...)
		args = append(args, "--format=json", ref)

	case "run":
		if rawPath == "" {
			return nil, false, fmt.Errorf("path is required for run")
		}
		ref, err := resolveTargetRef(rawPath, true)
		if err != nil {
			return nil, false, err
		}
		if pipeline != "" {
			args = append(args, "--pipeline="+pipeline)
		}
		if allowSunset {
			args = append(args, "--allow-sunset")
		}
		args = append(args, paramArgs...)
		args = append(args, "--format=json", ref)

	case "resume":
		if runID == "" {
			return nil, false, fmt.Errorf("run_id is required for resume")
		}
		if err := validateGoalOpsPositional("run_id", runID); err != nil {
			return nil, false, err
		}
		if pipeline != "" {
			args = append(args, "--pipeline="+pipeline)
		}
		if allowSunset {
			args = append(args, "--allow-sunset")
		}
		args = append(args, paramArgs...)
		args = append(args, "--format=json", runID)
		if rawPath != "" {
			ref, err := resolveTargetRef(rawPath, true)
			if err != nil {
				return nil, false, err
			}
			args = append(args, ref)
		}

	case "status":
		if runID == "" {
			return nil, false, fmt.Errorf("run_id is required for status")
		}
		if err := validateGoalOpsPositional("run_id", runID); err != nil {
			return nil, false, err
		}
		if events {
			args = append(args, "--events")
		}
		args = append(args, "--format=json", runID)

	case "pause", "stop":
		if runID == "" {
			return nil, false, fmt.Errorf("run_id is required for %s", action)
		}
		if err := validateGoalOpsPositional("run_id", runID); err != nil {
			return nil, false, err
		}
		if reason != "" {
			args = append(args, "--reason="+reason)
		}
		args = append(args, "--format=json", runID)

	case "runs":
		if statusFilter != "" {
			switch statusFilter {
			case "waiting", "running", "ok", "failed":
			default:
				return nil, false, fmt.Errorf("invalid status %q (want waiting, running, ok, or failed)", statusFilter)
			}
			args = append(args, "--status="+statusFilter)
		}
		if pipeline != "" {
			args = append(args, "--pipeline="+pipeline)
		}
		args = append(args, "--format=json")

	case "history":
		if pipeline != "" {
			args = append(args, "--pipeline="+pipeline)
		}
		args = append(args, "--format=json")

	case "sunset":
		if rawPath == "" {
			return nil, false, fmt.Errorf("path is required for sunset")
		}
		if reason == "" {
			return nil, false, fmt.Errorf("reason is required for sunset")
		}
		ref, err := resolveTargetRef(rawPath, false)
		if err != nil {
			return nil, false, err
		}
		if pipeline != "" {
			args = append(args, "--pipeline="+pipeline)
		}
		args = append(args, "--reason="+reason)
		if replacedBy != "" {
			replRef, err := resolveTargetRef(replacedBy, false)
			if err != nil {
				return nil, false, fmt.Errorf("invalid replaced_by: %w", err)
			}
			args = append(args, "--replaced-by="+replRef)
		}
		args = append(args, ref)
		parseJSON = false

	default:
		return nil, false, fmt.Errorf("unsupported eusocia action %q", action)
	}

	return args, parseJSON, nil
}

func formatEusociaParamFlags(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var pairs map[string]string
	switch m := raw.(type) {
	case map[string]string:
		pairs = make(map[string]string, len(m))
		for k, v := range m {
			pairs[k] = v
		}
	case map[string]any:
		pairs = make(map[string]string, len(m))
		for k, v := range m {
			switch tv := v.(type) {
			case string:
				pairs[k] = tv
			case bool:
				pairs[k] = strconv.FormatBool(tv)
			case int:
				pairs[k] = strconv.Itoa(tv)
			case int64:
				pairs[k] = strconv.FormatInt(tv, 10)
			case float64:
				pairs[k] = strconv.FormatFloat(tv, 'f', -1, 64)
			default:
				return nil, fmt.Errorf("params[%q] must be a string, number, or boolean", k)
			}
		}
	default:
		return nil, fmt.Errorf("params must be an object map of key/value pairs")
	}

	keys := make([]string, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		cleanKey := strings.TrimSpace(k)
		if cleanKey == "" || strings.ContainsAny(cleanKey, "=\x00") {
			return nil, fmt.Errorf("invalid parameter key %q", k)
		}
		val := pairs[k]
		if strings.ContainsRune(val, 0) {
			return nil, fmt.Errorf("params[%q] cannot contain NUL", k)
		}
		out = append(out, fmt.Sprintf("--param=%s=%s", cleanKey, val))
	}
	return out, nil
}

func parseEusociaCompileParams(raw any) (map[string]eusocia.Value, error) {
	if raw == nil {
		return nil, nil
	}
	out := make(map[string]eusocia.Value)
	convert := func(k string, v any) (eusocia.Value, error) {
		switch tv := v.(type) {
		case string:
			return eusocia.Value{Kind: eusocia.ValueString, String: tv}, nil
		case bool:
			return eusocia.Value{Kind: eusocia.ValueBool, Bool: tv}, nil
		case int:
			return eusocia.Value{Kind: eusocia.ValueInt, Int: int64(tv)}, nil
		case int64:
			return eusocia.Value{Kind: eusocia.ValueInt, Int: tv}, nil
		case float64:
			if float64(int64(tv)) == tv {
				return eusocia.Value{Kind: eusocia.ValueInt, Int: int64(tv)}, nil
			}
			return eusocia.Value{Kind: eusocia.ValueDecimal, Decimal: strconv.FormatFloat(tv, 'f', -1, 64)}, nil
		default:
			return eusocia.Value{}, fmt.Errorf("params[%q] must be a string, number, or boolean", k)
		}
	}
	switch m := raw.(type) {
	case map[string]string:
		for k, v := range m {
			cleanKey := strings.TrimSpace(k)
			if cleanKey == "" {
				return nil, fmt.Errorf("invalid empty parameter key")
			}
			out[cleanKey] = eusocia.Value{Kind: eusocia.ValueString, String: v}
		}
	case map[string]any:
		for k, v := range m {
			cleanKey := strings.TrimSpace(k)
			if cleanKey == "" {
				return nil, fmt.Errorf("invalid empty parameter key")
			}
			ev, err := convert(cleanKey, v)
			if err != nil {
				return nil, err
			}
			out[cleanKey] = ev
		}
	default:
		return nil, fmt.Errorf("params must be an object map of key/value pairs")
	}
	return out, nil
}
