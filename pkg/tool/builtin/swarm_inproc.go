package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/encoding/toon"
	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/subagent"
	"m31labs.dev/buckley/pkg/toolargs"
)

const (
	executionModeAuto    = "auto"
	executionModeInProc  = "inproc"
	executionModeProcess = "process"
)

type inProcTool interface {
	Name() string
	Description() string
	Parameters() ParameterSchema
	Execute(params map[string]any) (*Result, error)
}

var inProcSupportedTools = map[string]bool{
	"read_file":              true,
	"write_file":             true,
	"edit_file":              true,
	"insert_text":            true,
	"delete_lines":           true,
	"apply_patch":            true,
	"search_replace":         true,
	"search_text":            true,
	"find_files":             true,
	"list_directory":         true,
	"file_exists":            true,
	"code_outline":           true,
	"find_symbol":            true,
	"code_callgraph":         true,
	"code_refs":              true,
	"code_impact":            true,
	"get_function_signature": true,
	"read_decl":              true,
	"edit_decl":              true,
	"edit_decls":             true,
	"scratch_put":            true,
	"scratch_query":          true,
	"repo_recall":            true,
	"request_scope":          true,
	"run_verification":       true,
}

var defaultInProcImplementerTools = []string{
	"read_file", "read_decl", "edit_file", "edit_decl", "edit_decls", "write_file", "apply_patch",
	"search_text", "find_files", "list_directory", "code_outline", "find_symbol",
	"run_verification", "scratch_put", "scratch_query", "repo_recall", "request_scope",
}

func normalizeExecutionMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "", executionModeAuto:
		return executionModeAuto, nil
	case executionModeInProc, executionModeProcess:
		return mode, nil
	default:
		return "", fmt.Errorf("execution_mode must be one of %q, %q, or %q", executionModeAuto, executionModeInProc, executionModeProcess)
	}
}

func shouldRunInProcess(mode string, request subagent.Request, customCommand string) bool {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	if normalized == executionModeProcess || strings.TrimSpace(customCommand) != "" {
		return false
	}
	if strings.TrimSpace(request.Agent) != "" || strings.TrimSpace(request.Persona) != "" || request.SourceScope != nil {
		return false
	}
	if request.AllowedTools == nil {
		return normalized == executionModeInProc
	}
	for _, name := range request.AllowedTools {
		if !inProcSupportedTools[strings.TrimSpace(name)] {
			return false
		}
	}
	return normalized == "" || normalized == executionModeAuto || normalized == executionModeInProc
}

func (r *buckleySubagentRunner) setModelManager(cfg *config.Config, mgr *model.Manager) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if cfg != nil {
		r.cfg = cfg
	}
	if mgr != nil {
		r.modelMgr = mgr
	}
}

func (r *buckleySubagentRunner) getExecutionMode() string {
	if r == nil {
		return executionModeAuto
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.executionMode == "" {
		return executionModeAuto
	}
	return r.executionMode
}

func (r *buckleySubagentRunner) ensureModelManager() (*config.Config, *model.Manager, error) {
	if r == nil {
		return nil, nil, fmt.Errorf("subagent runner unavailable")
	}
	r.mu.Lock()
	cfg := r.cfg
	mgr := r.modelMgr
	r.mu.Unlock()
	if mgr != nil {
		return cfg, mgr, nil
	}

	r.initModelMu.Lock()
	defer r.initModelMu.Unlock()

	r.mu.Lock()
	cfg = r.cfg
	mgr = r.modelMgr
	r.mu.Unlock()
	if mgr != nil {
		return cfg, mgr, nil
	}

	if cfg == nil {
		loaded, err := config.Load()
		if err != nil {
			return nil, nil, fmt.Errorf("load config for in-process worker: %w", err)
		}
		cfg = loaded
	}
	created, err := model.NewManager(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("create model manager for in-process worker: %w", err)
	}
	if err := created.Initialize(); err != nil {
		return nil, nil, fmt.Errorf("initialize model manager for in-process worker: %w", err)
	}

	r.mu.Lock()
	if r.cfg == nil {
		r.cfg = cfg
	} else {
		cfg = r.cfg
	}
	if r.modelMgr == nil {
		r.modelMgr = created
	} else {
		created = r.modelMgr
	}
	r.mu.Unlock()
	return cfg, created, nil
}

type inProcOverlayGuard struct {
	root   string
	worker *graft.Worker
	sess   *overlay.Session
}

func newInProcOverlayGuard(workDir string, worker, snapshotWorker *graft.Worker, sess *overlay.Session) EditGuard {
	active := worker
	if sess != nil && sess.Backend() == overlay.BackendSnapshotDir && snapshotWorker != nil {
		active = snapshotWorker
	}
	if active == nil {
		return nil
	}
	root := workDir
	if sess != nil && sess.Backend() == overlay.BackendSnapshotDir {
		root = sess.Root()
	}
	return &inProcOverlayGuard{root: root, worker: active, sess: sess}
}

func (g *inProcOverlayGuard) mapTarget(absPath string) (string, error) {
	if g == nil || g.worker == nil {
		return absPath, nil
	}
	if g.sess != nil && g.sess.Backend() != overlay.BackendSnapshotDir {
		if live, ok := g.sess.HostPathToLive(absPath); ok {
			return live, nil
		}
	}
	return absPath, nil
}

func (g *inProcOverlayGuard) LockEdit(absPath string) (func() error, error) {
	mapped, err := g.mapTarget(absPath)
	if err != nil {
		return nil, err
	}
	return g.worker.LockEdit(mapped)
}

func (g *inProcOverlayGuard) LockFiles(paths []string) (func() error, error) {
	if g == nil || g.worker == nil {
		return func() error { return nil }, nil
	}
	mapped := make([]string, 0, len(paths))
	for _, p := range paths {
		m, err := g.mapTarget(p)
		if err != nil {
			return nil, err
		}
		mapped = append(mapped, m)
	}
	return g.worker.LockFiles(mapped)
}

func (g *inProcOverlayGuard) ValidateEdit(absPath, before, after string) error {
	mapped, err := g.mapTarget(absPath)
	if err != nil {
		return err
	}
	return g.worker.ValidateEdit(mapped, before, after)
}

func buildInProcTools(
	workDir string,
	sess *overlay.Session,
	guard EditGuard,
	request subagent.Request,
	batch *swarmOverlayBatch,
	workerEnv map[string]string,
) (map[string]inProcTool, []map[string]any, func(), error) {
	cleanupFns := make([]func(), 0, 2)
	runCleanup := func() {
		for i := len(cleanupFns) - 1; i >= 0; i-- {
			cleanupFns[i]()
		}
	}

	names := request.AllowedTools
	if names == nil {
		names = defaultInProcImplementerTools
	}
	if strings.TrimSpace(request.VerificationCommand) != "" && !slices.Contains(names, "run_verification") {
		names = append(append([]string(nil), names...), "run_verification")
	}

	seen := make(map[string]bool, len(names))
	sortedNames := make([]string, 0, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		sortedNames = append(sortedNames, name)
	}
	sort.Strings(sortedNames)

	workerID := strings.TrimSpace(workerEnv["BUCKLEY_WORKER_ID"])
	if workerID == "" {
		workerID = strings.TrimSpace(request.TaskID)
	}
	swarmID := strings.TrimSpace(workerEnv["BUCKLEY_SWARM_ID"])
	if swarmID == "" && batch != nil {
		swarmID = batch.swarmID
	}

	var goTmpDir string
	var verifyEnv map[string]string
	tools := make(map[string]inProcTool, len(sortedNames))
	defs := make([]map[string]any, 0, len(sortedNames))

	for _, name := range sortedNames {
		t := instantiateInProcTool(name)
		if t == nil {
			runCleanup()
			return nil, nil, nil, fmt.Errorf("inproc tool %q is unsupported", name)
		}
		if w, ok := t.(interface{ SetWorkDir(string) }); ok {
			w.SetWorkDir(workDir)
		}
		if sess != nil {
			if osAware, ok := t.(interface{ SetOverlaySession(*overlay.Session) }); ok {
				osAware.SetOverlaySession(sess)
			}
		}
		if guard != nil {
			if egAware, ok := t.(interface{ SetEditGuard(EditGuard) }); ok {
				egAware.SetEditGuard(guard)
			}
			switch concrete := t.(type) {
			case *EditFileTool:
				concrete.Guard = guard
			case *EditDeclTool:
				concrete.Guard = guard
			case *BatchEditDeclsTool:
				concrete.Guard = guard
			}
		}
		switch concrete := t.(type) {
		case *ScratchPutTool:
			if batch != nil && batch.scratchStore != nil {
				concrete.DirectStore = batch.scratchStore
				concrete.DirectSwarmID = swarmID
				concrete.DirectWorkerID = workerID
			}
		case *ScratchQueryTool:
			if batch != nil && batch.scratchStore != nil {
				concrete.DirectStore = batch.scratchStore
				concrete.DirectSwarmID = swarmID
			}
		case *RequestScopeTool:
			concrete.DirectWorkerID = workerID
			if batch != nil && batch.signalFn != nil {
				concrete.DirectSignalFn = batch.signalFn
			}
		case *WorkspaceVerificationTool:
			if strings.TrimSpace(request.VerificationCommand) != "" {
				concrete.SetDeclaredCommand(request.VerificationCommand)
			}
			if batch != nil && strings.TrimSpace(batch.verificationWrapper) != "" {
				_ = concrete.SetWrapper(batch.verificationWrapper)
			}
			if sess != nil {
				concrete.SetCommandWrapper(sess.WrapCommand)
				if goTmpDir == "" {
					dir, err := os.MkdirTemp("", "buckley-inproc-gotmp-")
					if err != nil {
						runCleanup()
						return nil, nil, nil, fmt.Errorf("create inproc GOTMPDIR: %w", err)
					}
					goTmpDir = dir
					cleanupFns = append(cleanupFns, func() { _ = os.RemoveAll(dir) })
				}
				if verifyEnv == nil {
					verifyEnv = maps.Clone(workerEnv)
					if verifyEnv == nil {
						verifyEnv = make(map[string]string, 1)
					}
					verifyEnv["GOTMPDIR"] = goTmpDir
				}
				concrete.SetEnv(verifyEnv)
			} else if len(workerEnv) > 0 {
				concrete.SetEnv(workerEnv)
			}
		}
		tools[name] = t
		defs = append(defs, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.Name(),
				"description": t.Description(),
				"parameters":  t.Parameters(),
			},
		})
	}

	return tools, defs, runCleanup, nil
}

func instantiateInProcTool(name string) inProcTool {
	switch name {
	case "read_file":
		return &ReadFileTool{}
	case "write_file":
		return &WriteFileTool{}
	case "edit_file":
		return &EditFileTool{}
	case "insert_text":
		return &InsertTextTool{}
	case "delete_lines":
		return &DeleteLinesTool{}
	case "apply_patch":
		return &PatchFileTool{}
	case "search_replace":
		return &SearchReplaceTool{}
	case "search_text":
		return &SearchTextTool{}
	case "find_files":
		return &FindFilesTool{}
	case "list_directory":
		return &ListDirectoryTool{}
	case "file_exists":
		return &FileExistsTool{}
	case "code_outline":
		return &CodeOutlineTool{}
	case "find_symbol":
		return &FindSymbolTool{}
	case "code_callgraph":
		return &CodeCallgraphTool{}
	case "code_refs":
		return &CodeRefsTool{}
	case "code_impact":
		return &CodeImpactTool{}
	case "get_function_signature":
		return &GetFunctionSignatureTool{}
	case "read_decl":
		return &ReadDeclTool{}
	case "edit_decl":
		return &EditDeclTool{}
	case "edit_decls":
		return &BatchEditDeclsTool{}
	case "scratch_put":
		return NewScratchPutTool()
	case "scratch_query":
		return NewScratchQueryTool()
	case "repo_recall":
		return NewRepoRecallTool()
	case "request_scope":
		return NewRequestScopeTool()
	case "run_verification":
		return NewWorkspaceVerificationTool(&ShellCommandTool{})
	default:
		return nil
	}
}

type inProcConversationSink struct {
	conv *conversation.Conversation
}

func (s *inProcConversationSink) Append(msg model.Message) {
	if s == nil || s.conv == nil {
		return
	}
	switch msg.Role {
	case "assistant":
		if len(msg.ToolCalls) > 0 {
			s.conv.AddToolCallMessageWithContent(
				modelMessageText(msg.Content),
				msg.ToolCalls,
				msg.Reasoning,
				msg.ReasoningDetails,
			)
		} else if len(msg.ReasoningDetails) > 0 {
			s.conv.AddAssistantMessageWithReasoningDetails(modelMessageText(msg.Content), msg.Reasoning, msg.ReasoningDetails)
		} else if msg.Reasoning != "" {
			s.conv.AddAssistantMessageWithReasoning(modelMessageText(msg.Content), msg.Reasoning)
		} else {
			s.conv.AddAssistantMessage(modelMessageText(msg.Content))
		}
	case "tool":
		s.conv.AddToolResponseMessage(msg.ToolCallID, msg.Name, modelMessageText(msg.Content))
	case "user":
		s.conv.AddUserMessage(modelMessageText(msg.Content))
	}
}

func modelMessageText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

type inProcModelCallerAdapter struct {
	mgr *model.Manager
}

func (a inProcModelCallerAdapter) Call(ctx context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
	return a.mgr.ChatCompletion(ctx, req)
}

type inProcToolDispatcherAdapter struct {
	tools map[string]inProcTool
}

func (d inProcToolDispatcherAdapter) Dispatch(ctx context.Context, calls []model.ToolCall) ([]agentloop.ToolOutcome, error) {
	outcomes := make([]agentloop.ToolOutcome, 0, len(calls))
	for _, tc := range calls {
		outcomes = append(outcomes, dispatchInProcToolCall(ctx, d.tools, tc))
	}
	return outcomes, nil
}

func (r *buckleySubagentRunner) runInProcess(
	ctx context.Context,
	request subagent.Request,
	resolved subagent.ChildContract,
	workDir string,
	sess *overlay.Session,
	worker *graft.Worker,
	snapshotWorker *graft.Worker,
	batch *swarmOverlayBatch,
	workerEnv map[string]string,
	started func(pid int),
	commands <-chan subagent.CommandDelivery,
) (subagent.CapturedOutput, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if started != nil {
		started(os.Getpid())
	}
	maxElapsed := resolved.Budget.MaxElapsedSecond
	if maxElapsed <= 0 {
		maxElapsed = request.TimeoutSeconds
	}
	if maxElapsed > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(maxElapsed)*time.Second)
		defer cancel()
	}

	r.mu.Lock()
	factory := r.modelCallerFactory
	ledger := r.ledger
	evStore := r.evidence
	r.mu.Unlock()

	var cfg *config.Config
	var mgr *model.Manager
	var caller agentloop.ModelCaller
	if factory != nil {
		caller = factory(request.Model)
	}
	if caller == nil {
		var err error
		cfg, mgr, err = r.ensureModelManager()
		if err != nil {
			return subagent.CapturedOutput{}, err
		}
		caller = inProcModelCallerAdapter{mgr: mgr}
	}

	guard := newInProcOverlayGuard(workDir, worker, snapshotWorker, sess)
	tools, toolDefs, cleanupTools, err := buildInProcTools(workDir, sess, guard, request, batch, workerEnv)
	if err != nil {
		return subagent.CapturedOutput{}, err
	}
	defer cleanupTools()

	roleLabel := strings.TrimSpace(workerEnv["BUCKLEY_WORKER_ROLE"])
	entityMode := allResourcesAreDecls(request.WorkspaceClaims)
	if roleLabel == "" && entityMode {
		roleLabel = "entity_editor"
	}
	staticPrompt := buildCompactWorkerSystemPrompt(roleLabel, entityMode)
	if sp := strings.TrimSpace(request.SystemPrompt); sp != "" {
		staticPrompt = sp + "\n\n" + staticPrompt
	}
	workerContext := ""
	if len(request.WorkspaceClaims) > 0 {
		workerContext = "Claimed resources: " + strings.Join(request.WorkspaceClaims, ", ")
	}
	if vc := strings.TrimSpace(request.VerificationCommand); vc != "" && tools["run_verification"] != nil {
		line := "Declared verification command: " + vc
		if workerContext != "" {
			workerContext += "\n" + line
		} else {
			workerContext = line
		}
	}

	conv := conversation.New("inproc-" + resolved.RunID)
	conv.AddSystemMessage(staticPrompt)
	conv.AddUserMessage(buildCacheAlignedWorkerPrompt("", workerContext, strings.TrimSpace(request.Task)))

	govCfg := agentloop.DefaultConfig()
	if resolved.Budget.MaxToolCalls > 0 {
		govCfg.MaxToolCalls = resolved.Budget.MaxToolCalls
	}
	governor := agentloop.New(govCfg)

	var completionContract *agentloop.CompletionContract
	if tools["run_verification"] != nil {
		cc := &agentloop.CompletionContract{
			RequirePostChangeVerification: true,
			AllowGraceVerification:        true,
			MaxRepairAttempts:             1,
			TaskIntent:                    agentloop.MutationIntent,
		}
		if vc := strings.TrimSpace(request.VerificationCommand); vc != "" {
			if argsJSON, mErr := json.Marshal(map[string]any{"command": vc}); mErr == nil {
				cc.AutoVerificationCall = &model.ToolCall{
					ID:       "auto-verify",
					Type:     "function",
					Function: model.FunctionCall{Name: "run_verification", Arguments: string(argsJSON)},
				}
			}
		}
		completionContract = cc
	}

	var reasoningCfg *model.ReasoningConfig
	if effort := strings.TrimSpace(request.Effort); effort != "" {
		reasoningCfg = &model.ReasoningConfig{Effort: effort}
	}

	drainCommands := func() {
		if commands == nil {
			return
		}
		for {
			select {
			case delivery, ok := <-commands:
				if !ok {
					commands = nil
					return
				}
				content := strings.TrimSpace(delivery.Message.Content)
				if content == "" {
					delivery.Acknowledge(nil)
					continue
				}
				prefix := "Update from swarm coordinator"
				if delivery.Message.Kind == "steer" {
					prefix = "Priority steer from swarm coordinator"
				}
				conv.AddUserMessage(prefix + ":\n" + content)
				delivery.Acknowledge(nil)
			default:
				return
			}
		}
	}

	ctrlCfg := agentloop.ControllerConfig{
		Governor:           governor,
		StepCap:            resolved.StepCap,
		FinalizeOnStop:     true,
		MaxCostUSD:         resolved.Budget.MaxCostUSD,
		MaxModelRequests:   resolved.Budget.MaxModelRequests,
		CompletionContract: completionContract,
		History:            &inProcConversationSink{conv: conv},
		RunLedger:          ledger,
		Evidence:           evStore,
		RunID:              resolved.RunID,
		SessionID:          resolved.ParentSessionID,
		TaskID:             request.TaskID,
		BuildRequest: func(_ context.Context, _ int) (model.ChatRequest, error) {
			drainCommands()
			req := model.ChatRequest{
				Model:     request.Model,
				Messages:  conv.ToModelMessages(),
				Tools:     toolDefs,
				Reasoning: reasoningCfg,
			}
			if mgr != nil {
				if route, rErr := mgr.ResolveModelRoute(request.Model); rErr == nil {
					req.Route = route
				}
			}
			if len(toolDefs) == 0 {
				req.ToolChoice = "none"
			}
			return req, nil
		},
		CallModel:     caller,
		DispatchTools: inProcToolDispatcherAdapter{tools: tools},
	}
	if mgr != nil {
		ctrlCfg.CostForUsage = func(usage model.Usage) (float64, error) {
			return mgr.CalculateCost(request.Model, usage)
		}
		ctrlCfg.ContextWindow = func(modelID string) int {
			if n, gerr := mgr.GetContextLength(modelID); gerr == nil && n > 0 {
				return n
			}
			return 0
		}
		ctrlCfg.ProviderID = mgr.ProviderIDForModel
	}

	ctrl, err := agentloop.NewController(ctrlCfg)
	if err != nil {
		return subagent.CapturedOutput{}, fmt.Errorf("create inproc controller: %w", err)
	}
	_ = cfg

	res, runErr := ctrl.Run(ctx)

	limit := r.outputSpoolLimit
	if limit <= 0 {
		limit = subagent.DefaultOutputSpoolLimit
	}
	spool, spoolErr := newBoundedSubagentSpool(limit)
	if spoolErr != nil {
		return subagent.CapturedOutput{}, spoolErr
	}

	answerText := ""
	if res != nil {
		answerText = strings.TrimSpace(modelMessageText(res.Message.Content))
		if answerText == "" {
			answerText = strings.TrimSpace(res.Content)
		}
		if answerText == "" && res.FinishReason != "" {
			answerText = fmt.Sprintf("[inproc stopped: %s]", res.FinishReason)
		}
	}
	if answerText != "" {
		_, _ = spool.Write([]byte(answerText + "\n"))
	}
	capture, capErr := spool.finish()
	if capErr != nil {
		_ = os.Remove(capture.SpoolPath)
		return subagent.CapturedOutput{}, capErr
	}
	if res != nil {
		capture.Usage = &agentcoord.WorkerUsage{
			InputTokens:   res.Usage.PromptTokens,
			OutputTokens:  res.Usage.CompletionTokens,
			ModelRequests: res.ModelRequests,
			ToolCalls:     res.ToolCalls,
			Estimated:     res.Usage.Estimated,
		}
	}
	capture.Preview = answerText
	capture.Answer = &answerText

	if runErr != nil {
		return capture, fmt.Errorf("inproc worker: %w", runErr)
	}
	if res != nil {
		if cErr := res.RequireConclusive(); cErr != nil {
			if errors.Is(cErr, context.Canceled) || errors.Is(cErr, context.DeadlineExceeded) {
				return capture, cErr
			}
			return capture, fmt.Errorf("inproc worker incomplete: %w", cErr)
		}
	}
	return capture, nil
}

func dispatchInProcToolCall(ctx context.Context, tools map[string]inProcTool, tc model.ToolCall) agentloop.ToolOutcome {
	t := tools[tc.Function.Name]
	if t == nil {
		msg := fmt.Sprintf("Error: tool %s is not available in this worker", tc.Function.Name)
		return agentloop.ToolOutcome{Content: msg, Error: msg, EffectClass: "control"}
	}
	normalized, err := toolargs.NormalizeObject(tc.Function.Arguments)
	if err != nil {
		msg := fmt.Sprintf("Error: invalid tool arguments: %v", err)
		return agentloop.ToolOutcome{Content: msg, Error: err.Error(), EffectClass: "control"}
	}
	var params map[string]any
	if err := json.Unmarshal(normalized, &params); err != nil {
		msg := fmt.Sprintf("Error: invalid tool arguments: %v", err)
		return agentloop.ToolOutcome{Content: msg, Error: err.Error(), EffectClass: "control"}
	}

	var res *Result
	var execErr error
	if ctxExec, ok := t.(interface {
		ExecuteWithContext(context.Context, map[string]any) (*Result, error)
	}); ok {
		res, execErr = ctxExec.ExecuteWithContext(ctx, params)
	} else {
		res, execErr = t.Execute(params)
	}

	content := formatInProcToolOutput(res, execErr)
	success := execErr == nil && res != nil && res.Success
	errText := ""
	if execErr != nil {
		errText = execErr.Error()
	} else if res != nil {
		errText = res.Error
	}

	outcome := agentloop.ToolOutcome{
		Content:     content,
		Success:     success,
		Error:       errText,
		EffectClass: inProcEffectClass(tc.Function.Name),
	}
	if res != nil && res.Data != nil {
		if stderr, ok := res.Data["stderr"].(string); ok {
			outcome.Stderr = stderr
		}
	}
	if tc.Function.Name == "run_verification" {
		if reason := VerificationUnavailableReason(res); reason != "" {
			outcome.VerificationUnavailable = true
			outcome.VerificationUnavailableReason = reason
		} else if execErr != nil {
			outcome.VerificationUnavailable = true
			outcome.VerificationUnavailableReason = execErr.Error()
		} else {
			outcome.VerificationObserved = true
			outcome.VerificationPassed = success
		}
	} else if isMutatingInProcTool(tc.Function.Name) {
		outcome.StateObserved = true
		outcome.StateChanged = success
	}
	return outcome
}

func inProcEffectClass(name string) string {
	if isMutatingInProcTool(name) || name == "run_verification" {
		return "modifying"
	}
	return "readonly"
}

func isMutatingInProcTool(name string) bool {
	switch name {
	case "write_file", "edit_file", "insert_text", "delete_lines", "apply_patch", "search_replace", "edit_decl", "edit_decls":
		return true
	default:
		return false
	}
}

func formatInProcToolOutput(res *Result, execErr error) string {
	if execErr != nil {
		return fmt.Sprintf("Error: %v", execErr)
	}
	if res == nil {
		return "No result"
	}
	const maxBytes = 24 * 1024
	payload := map[string]any{"success": res.Success}
	if len(res.Data) > 0 {
		payload["data"] = res.Data
	}
	if res.Error != "" {
		payload["error"] = res.Error
	}
	raw, err := toon.New(false).Marshal(payload)
	if err != nil {
		raw, err = json.Marshal(payload)
		if err != nil {
			return fmt.Sprintf(`{"success":%t,"error":%q}`, res.Success, res.Error)
		}
	}
	if len(raw) <= maxBytes {
		return string(raw)
	}
	cut := maxBytes - 48
	if cut < 0 {
		cut = maxBytes
	}
	for cut > 0 && !utf8.Valid(raw[:cut]) {
		cut--
	}
	return string(raw[:cut]) + "\n... [output truncated]"
}
