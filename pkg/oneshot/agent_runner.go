package oneshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/execmode"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/modelusage"
	"m31labs.dev/buckley/pkg/prompts"
	"m31labs.dev/buckley/pkg/reviewsandbox"
	"m31labs.dev/buckley/pkg/rlm"
	"m31labs.dev/buckley/pkg/runledger"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
	"m31labs.dev/buckley/pkg/tool/execprogram"
	"m31labs.dev/buckley/pkg/transparency"
)

// AgentRunner executes oneshot tasks with one multi-turn tool-using agent.
// It deliberately does not claim RLM semantics: the coordinator, parallel
// subagents, shared scratchpad, and confidence loop live in pkg/rlm.Runtime.
type AgentRunner struct {
	models    *model.Manager
	registry  *tool.Registry
	ledger    *transparency.CostLedger
	modelID   string
	reasoning string
	runLedger runledger.Store
	evidence  evidence.Store
}

// AgentRunnerConfig configures the tool agent runner.
type AgentRunnerConfig struct {
	Models          *model.Manager
	Registry        *tool.Registry
	Ledger          *transparency.CostLedger
	ModelID         string
	ReasoningEffort string
	// ReviewRunLedger and ReviewEvidence enable audited exec_program on
	// immutable API review snapshots. Both are required; when either is absent
	// the review retains the ordinary bounded read/search tool set.
	ReviewRunLedger runledger.Store
	ReviewEvidence  evidence.Store
}

// NewAgentRunner creates a tool agent runner.
func NewAgentRunner(cfg AgentRunnerConfig) *AgentRunner {
	return &AgentRunner{
		models:    cfg.Models,
		registry:  cfg.Registry,
		ledger:    cfg.Ledger,
		modelID:   cfg.ModelID,
		reasoning: normalizeAgentReasoningEffort(cfg.ReasoningEffort),
		runLedger: cfg.ReviewRunLedger,
		evidence:  cfg.ReviewEvidence,
	}
}

// AgentResult contains the result of one tool agent execution.
type AgentResult struct {
	// Response is the final text response
	Response string

	// Incomplete reports that execution ended before a final model response.
	Incomplete bool

	// FinishReason records why the provider stopped the final model turn.
	FinishReason string

	// ToolCalls lists all tools that were called
	ToolCalls []AgentToolCall

	// TokensUsed is the total token consumption
	TokensUsed int

	// InputTokens and OutputTokens preserve the provider-reported split used
	// for trace and cost attribution.
	InputTokens  int
	OutputTokens int

	// Usage preserves rich provider usage evidence when available. Scalar token
	// fields remain populated for older callers.
	Usage transparency.TokenUsage

	// Duration is how long execution took
	Duration time.Duration

	// Trace contains transparency data
	Trace *transparency.Trace

	// ProviderID identifies whether verification came from a native Codex
	// workspace or an API model using explicit snapshot tools.
	ProviderID string

	// ExecutionEvidence contains native provider command events. API providers
	// instead contribute explicit ToolCalls from the constrained verification
	// tool.
	ExecutionEvidence []model.CommandExecutionEvidence

	// ModelExecutions records observed model-response identities in call order.
	// Empty identity fields mean the provider did not supply them.
	ModelExecutions []model.ExecutionIdentity
}

// AgentToolCall is the provider-neutral record of one tool invocation.
// The oneshot API owns this shape so callers do not depend on pkg/rlm merely
// because AgentRunner reuses that runtime's subagent implementation.
type AgentToolCall struct {
	ID        string
	Name      string
	Arguments string
	Result    string
	Error     string
	Stderr    string
	Data      map[string]any
	Success   bool
	Duration  time.Duration
}

// Run executes a task with multi-turn tool access.
// The systemPrompt sets the agent's role/behavior.
// The task is the user's request to execute.
// allowedTools can restrict which tools are available (nil = all tools).
func (r *AgentRunner) Run(ctx context.Context, systemPrompt, task string, allowedTools []string, opts AgentExecutionOpts) (*AgentResult, error) {
	if r.models == nil {
		return nil, fmt.Errorf("model manager required")
	}
	if r.modelID == "" && strings.TrimSpace(opts.ModelID) == "" {
		return nil, fmt.Errorf("model ID required")
	}

	start := time.Now()
	traceID := fmt.Sprintf("agent-%d", time.Now().UnixNano())

	// Determine model for sub-agent
	modelToUse := strings.TrimSpace(opts.ModelID)
	if modelToUse == "" {
		modelToUse = r.modelID
	}
	providerID := r.models.ProviderIDForModel(modelToUse)
	agentRegistry := r.registry
	snapshotWorkDir := ""
	closeAgentRegistry := false
	reviewCodeModeRunID := ""
	reviewCodeModeStatus := "failed"
	requestedOutputTokens := opts.MaxOutputTokens
	if requestedOutputTokens <= 0 {
		requestedOutputTokens = reviewAgentOutputTokenLimit(opts.ReasoningMaxTokens)
	}
	maxOutputTokens := effectiveAgentOutputTokenLimit(r.models, modelToUse, requestedOutputTokens)
	lastRequestOnly := opts.MaxIterations == 1 || (opts.RequestBudget != nil && opts.RequestBudget.Remaining() <= 1) || opts.TokenBudget.ShouldSynthesize(maxOutputTokens)
	if opts.ReviewSnapshot != nil {
		if isNativeCLIReviewProvider(providerID, modelToUse) {
			// Native CLI providers (Codex, agy) use their native shell in a
			// separately materialized workspace; never expose the live
			// API-tool registry alongside it.
			agentRegistry = tool.NewEmptyRegistry()
		} else if lastRequestOnly {
			// A single turn is final synthesis: no API tools can run.
			agentRegistry = tool.NewEmptyRegistry()
		} else {
			var cleanupSnapshot func()
			var err error
			snapshotWorkDir, cleanupSnapshot, err = model.PrepareReviewWorkspace(ctx, opts.ReviewSnapshot)
			if err != nil {
				return nil, fmt.Errorf("materialize API review snapshot: %w", err)
			}
			defer cleanupSnapshot()
			snapshotRoot, rootErr := model.ReviewWorkspaceRepositoryRoot(ctx, snapshotWorkDir)
			if rootErr != nil {
				return nil, fmt.Errorf("resolve API review snapshot root: %w", rootErr)
			}
			defer reviewsandbox.CleanupSnapshot(opts.VerificationCleanup, snapshotRoot)
			agentRegistry, err = newReviewSnapshotRegistryWithLimits(
				snapshotRoot,
				opts.ReviewSnapshot.RepositoryRoot(),
				allowedTools,
				opts.VerificationTimeout,
				opts.VerificationWrapper,
				r.models.ReviewSandboxCommand(),
			)
			if err != nil {
				return nil, err
			}
			if reviewToolAllowed(allowedTools, "exec_program") && r.runLedger != nil && r.evidence != nil && execmode.DetectIsolation() == execmode.IsolationBwrap && execmode.CompilerAvailable() {
				reviewCodeModeRunID, err = registerReviewCodeModeTool(ctx, agentRegistry, snapshotRoot, r.runLedger, r.evidence, traceID, modelToUse, providerID)
				if err != nil {
					_ = agentRegistry.Close()
					return nil, fmt.Errorf("enable review code mode: %w", err)
				}
			}
			closeAgentRegistry = true
		}
	}
	if reviewCodeModeRunID != "" {
		defer func() {
			_ = r.runLedger.EndRun(context.Background(), reviewCodeModeRunID, reviewCodeModeStatus, time.Now().UTC(), map[string]any{
				"surface": "review-code-mode",
			})
		}()
	}
	if closeAgentRegistry {
		defer func() { _ = agentRegistry.Close() }()
	}
	if _, codeModeEnabled := agentRegistry.Get("exec_program"); codeModeEnabled {
		systemPrompt = strings.TrimSpace(systemPrompt) + "\n\n" + prompts.CodeModeSystemPrompt
		if opts.ReviewSnapshot != nil {
			systemPrompt += "\nFor this snapshot review, use exec_program for all file reads, listings, and searches mentioned above; those standalone inspection tools are not advertised."
		}
	}

	// Create sub-agent configuration
	reasoningEffort := r.reasoning
	if override := normalizeAgentReasoningEffort(opts.ReasoningEffort); override != "" {
		reasoningEffort = override
	}
	maxCostUSD := effectiveAgentMaxCostUSD(providerID, opts.MaxCostUSD)
	if opts.TokenBudget != nil && providerID == "openrouter" && (reasoningEffort == "minimal" || reasoningEffort == "low") {
		// OpenRouter accepts effort or a reasoning-token hint. Honor the
		// selected effort while the budget caps total completion tokens.
		opts.ReasoningMaxTokens = 0
	}
	agentCfg := rlm.SubAgentConfig{
		ID:                   fmt.Sprintf("oneshot-%d", time.Now().UnixNano()),
		SessionID:            traceID,
		Model:                modelToUse,
		Reasoning:            reasoningEffort,
		ReasoningMaxTokens:   opts.ReasoningMaxTokens,
		MaxOutputTokens:      maxOutputTokens,
		SystemPrompt:         systemPrompt,
		MaxIterations:        opts.MaxIterations,
		MaxToolCalls:         opts.MaxToolCalls,
		MaxVerificationCalls: opts.MaxVerificationCalls,
		MaxCostUSD:           maxCostUSD,
		RequestBudget:        opts.RequestBudget,
		TokenBudget:          opts.TokenBudget,
		Adaptive:             opts.MaxIterations <= 0 || opts.SynthesisLead > 0,
		ExplorationTimeout:   opts.ExplorationTimeout,
		SynthesisLead:        opts.SynthesisLead,
		AllowedTools:         allowedTools,
		ReviewSnapshot:       opts.ReviewSnapshot,
		OmitRawResult:        true,
		InputImages:          opts.ImageParts,
	}

	// Create sub-agent with full tool access
	agent, err := rlm.NewSubAgent(agentCfg, rlm.SubAgentDeps{
		Models:   r.models,
		Registry: agentRegistry,
	})
	if err != nil {
		return nil, fmt.Errorf("create agent: %w", err)
	}

	// Execute task
	agentResult, executionErr := agent.Execute(ctx, task)
	var verifyErr error
	if opts.ReviewSnapshot != nil && snapshotWorkDir != "" {
		verifyCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		verifyErr = model.VerifyReviewWorkspace(verifyCtx, snapshotWorkDir, opts.ReviewSnapshot)
		cancel()
	}
	resultErr := agentRunnerRetainedResultError(executionErr, verifyErr)
	if agentResult == nil {
		if resultErr != nil {
			return nil, resultErr
		}
		return nil, fmt.Errorf("execute task returned no result")
	}
	if resultErr == nil {
		reviewCodeModeStatus = "completed"
	}

	duration := time.Since(start)
	response := agentResult.Summary
	if resultErr != nil {
		response = formatIncompleteAgentResponse(agentResult, resultErr)
	}

	// Build result
	result := &AgentResult{
		Response:          response,
		Incomplete:        resultErr != nil,
		FinishReason:      agentResult.FinishReason,
		ToolCalls:         convertAgentToolCalls(agentResult.ToolCalls),
		TokensUsed:        agentResult.TokensUsed,
		InputTokens:       agentResult.InputTokens,
		OutputTokens:      agentResult.OutputTokens,
		Usage:             transparency.CloneTokenUsage(agentResult.Usage),
		Duration:          duration,
		ProviderID:        providerID,
		ExecutionEvidence: append([]model.CommandExecutionEvidence(nil), agentResult.ExecutionEvidence...),
		ModelExecutions:   cloneAgentModelExecutions(agentResult.ModelExecutions),
	}

	// Build trace for transparency
	if providerID == "" {
		providerID = "unknown"
		result.ProviderID = providerID
	}
	builder := transparency.NewTraceBuilder(traceID, modelToUse, providerID)
	tokens := agentResultTokenUsage(result)

	// Extract tool names for trace
	var toolNames []string
	for _, tc := range agentResult.ToolCalls {
		toolNames = append(toolNames, tc.Name)
	}
	builder.WithRequest(&transparency.RequestTrace{
		Tools:              toolNames,
		MaxTokens:          maxOutputTokens,
		ReasoningMaxTokens: opts.ReasoningMaxTokens,
	})

	builder.WithContent(response)
	builder.WithResponse(&transparency.ResponseTrace{
		FinishReason: agentResult.FinishReason,
	})
	builder.WithModelExecutions(agentModelExecutionsForTrace(result.ModelExecutions))
	builder.WithModelRequests(agentResult.ModelRequests)
	if resultErr != nil {
		builder.WithError(resultErr)
	}

	// Calculate API cost only when the provider publishes token pricing.
	// Native Codex runs through the user's CLI subscription.
	cost, costUnknown, costEstimated := agentRunnerInvocationCostDetail(r.models, providerID, modelToUse, tokens)

	result.Trace = builder.Complete(tokens, cost)
	result.Trace.CostUnknown = costUnknown
	result.Trace.CostEstimated = costEstimated
	result.Trace.Duration = duration

	// Record in ledger
	if r.ledger != nil {
		r.ledger.Record(transparency.CostEntry{
			Model:         modelToUse,
			Tokens:        tokens,
			Cost:          cost,
			CostUnknown:   costUnknown,
			CostEstimated: costEstimated,
			Latency:       duration,
			InvocationID:  traceID,
		})
	}

	if resultErr != nil {
		return result, resultErr
	}
	return result, nil
}

func agentRunnerRetainedResultError(executionErr, verifyErr error) error {
	var resultErrs []error
	if executionErr != nil {
		resultErrs = append(resultErrs, fmt.Errorf("execute task: %w", executionErr))
	}
	if verifyErr != nil {
		resultErrs = append(resultErrs, fmt.Errorf("API review changed the captured source snapshot: %w", verifyErr))
	}
	return errors.Join(resultErrs...)
}

func cloneAgentModelExecutions(input []model.ExecutionIdentity) []model.ExecutionIdentity {
	if input == nil {
		return nil
	}
	out := make([]model.ExecutionIdentity, len(input))
	copy(out, input)
	return out
}

func agentModelExecutionsForTrace(input []model.ExecutionIdentity) []transparency.ExecutionIdentityTrace {
	if input == nil {
		return nil
	}
	out := make([]transparency.ExecutionIdentityTrace, len(input))
	for i, identity := range input {
		out[i] = transparency.ExecutionIdentityTrace{
			RequestedModel: identity.RequestedModel,
			SelectedModel:  identity.SelectedModel,
			ProviderID:     identity.ProviderID,
			ResponseModel:  identity.ResponseModel,
			ResponseID:     identity.ResponseID,
			Conflicted:     identity.Conflicted,
		}
	}
	return out
}

func reviewToolAllowed(allowedTools []string, name string) bool {
	for _, candidate := range allowedTools {
		if strings.TrimSpace(candidate) == name {
			return true
		}
	}
	return false
}

func registerReviewCodeModeTool(ctx context.Context, registry *tool.Registry, root string, ledger runledger.Store, ev evidence.Store, sessionID, modelID, providerID string) (string, error) {
	run, err := ledger.StartRun(ctx, runledger.AgentRun{
		SessionID:  sessionID,
		AgentID:    "buckbot",
		ModelID:    modelID,
		ProviderID: providerID,
		Backend:    "review-code-mode",
	})
	if err != nil {
		return "", fmt.Errorf("start review code-mode run: %w", err)
	}
	program, err := execprogram.NewProgramTool(root, ledger, ev, run.RunID, sessionID, execmode.ReadOnlySet)
	if err != nil {
		_ = ledger.EndRun(context.Background(), run.RunID, "failed", time.Now().UTC(), map[string]any{"error": err.Error()})
		return "", err
	}
	registry.Register(program)
	registry.SetToolKind(program.Name(), "execute")
	for _, name := range []string{"read_file", "find_files", "search_text"} {
		registry.Remove(name)
	}
	return run.RunID, nil
}

// CollectAgentEvidence executes a host-owned evidence plan against the same
// immutable snapshot boundary used by the review agent. The model never has to
// remember to request these calls, and later validation repairs can reuse the
// results without rerunning them.
func (r *AgentRunner) CollectAgentEvidence(ctx context.Context, requests []AgentEvidenceRequest, opts AgentExecutionOpts) ([]AgentToolCall, error) {
	if len(requests) == 0 {
		return nil, nil
	}
	if opts.ReviewSnapshot == nil {
		return nil, fmt.Errorf("agent evidence collection requires an immutable review snapshot")
	}

	workDir, cleanup, err := model.PrepareReviewWorkspace(ctx, opts.ReviewSnapshot)
	if err != nil {
		return nil, fmt.Errorf("materialize agent evidence snapshot: %w", err)
	}
	defer cleanup()
	root, err := model.ReviewWorkspaceRepositoryRoot(ctx, workDir)
	if err != nil {
		return nil, fmt.Errorf("resolve agent evidence snapshot root: %w", err)
	}
	requests = deduplicateNodeSnapshotEvidence(root, requests)

	defer reviewsandbox.CleanupSnapshot(opts.VerificationCleanup, root)

	allowedTools := make([]string, 0, len(requests))
	seenTools := make(map[string]struct{}, len(requests))
	for _, request := range requests {
		name := strings.TrimSpace(request.Tool)
		if name == "" {
			return nil, fmt.Errorf("agent evidence request tool is required")
		}
		if _, seen := seenTools[name]; seen {
			continue
		}
		seenTools[name] = struct{}{}
		allowedTools = append(allowedTools, name)
	}

	codexCommand := ""
	if r != nil && r.models != nil {
		codexCommand = r.models.ReviewSandboxCommand()
	}
	registry, err := newReviewSnapshotRegistryWithLimits(root, opts.ReviewSnapshot.RepositoryRoot(), allowedTools, opts.VerificationTimeout, opts.VerificationWrapper, codexCommand)
	if err != nil {
		return nil, fmt.Errorf("create agent evidence registry: %w", err)
	}
	defer func() { _ = registry.Close() }()

	// A crowded host serializes far more than it parallelizes: capping
	// local/batch parallelism applies even without a configured wrapper
	// (see reviewsandbox.DefaultLocalParallelism).
	parallelism := effectiveVerificationParallelism(opts.VerificationParallelism)

	calls := make([]AgentToolCall, len(requests))
	remaining := make([]int, 0, len(requests))
	if len(opts.VerificationWrapper) > 0 {
		var batchable []int
		for index, request := range requests {
			if _, ok := batchableGoTestEvidenceRequest(request); ok {
				batchable = append(batchable, index)
				continue
			}
			remaining = append(remaining, index)
		}
		// Batch every eligible Go test request into as few remote `go test
		// -json` invocations as parallelism allows, in place of one
		// invocation per package.
		collectBatchedGoTestEvidence(ctx, root, opts.VerificationWrapper, opts.VerificationTimeout, parallelism, requests, batchable, calls)
	} else {
		for index := range requests {
			remaining = append(remaining, index)
		}
	}

	jobs := make(chan int)
	workers := min(len(remaining), parallelism)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for index := range jobs {
				calls[index] = collectAgentEvidenceRequest(ctx, registry, index, requests[index])
			}
		}()
	}
	for _, index := range remaining {
		jobs <- index
	}
	close(jobs)
	wg.Wait()

	verifyCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	verifyErr := model.VerifyReviewWorkspace(verifyCtx, workDir, opts.ReviewSnapshot)
	cancel()
	if verifyErr != nil {
		return nil, fmt.Errorf("agent evidence collection changed the captured source snapshot: %w", verifyErr)
	}
	return calls, nil
}

// The verifier promotes asset/script directories to their enclosing package.
// Execute identical package commands once, while retaining distinct nested
// packages, kinds, patterns and all other request parameters.
func deduplicateNodeSnapshotEvidence(root string, requests []AgentEvidenceRequest) []AgentEvidenceRequest {
	result := make([]AgentEvidenceRequest, 0, len(requests))
	seen := map[string]bool{}
	for _, request := range requests {
		language, _ := request.Parameters["language"].(string)
		path, _ := request.Parameters["path"].(string)
		if request.Tool != "run_verification" || language != "node" {
			result = append(result, request)
			continue
		}
		promoted, err := reviewsandbox.NodeVerificationPackagePath(root, path)
		if err != nil {
			result = append(result, request)
			continue
		}
		parameters := make(map[string]any, len(request.Parameters))
		for key, value := range request.Parameters {
			parameters[key] = value
		}
		parameters["path"] = promoted
		key, err := json.Marshal(parameters)
		if err != nil {
			result = append(result, request)
			continue
		}
		if seen[string(key)] {
			continue
		}
		seen[string(key)] = true
		request.Parameters = parameters
		result = append(result, request)
	}
	return result
}

func collectAgentEvidenceRequest(ctx context.Context, registry *tool.Registry, index int, request AgentEvidenceRequest) AgentToolCall {
	callID := fmt.Sprintf("host-evidence-%d", index+1)
	parameters := make(map[string]any, len(request.Parameters)+1)
	for key, value := range request.Parameters {
		parameters[key] = value
	}
	arguments, _ := json.Marshal(request.Parameters)
	parameters[tool.ToolCallIDParam] = callID

	started := time.Now()
	result, err := registry.ExecuteWithContext(ctx, strings.TrimSpace(request.Tool), parameters)
	call := AgentToolCall{
		ID:        callID,
		Name:      strings.TrimSpace(request.Tool),
		Arguments: string(arguments),
		Duration:  time.Since(started),
	}
	if err != nil {
		call.Result = fmt.Sprintf("execution error: %v", err)
		return call
	}
	if result == nil {
		call.Result = "execution returned no result"
		return call
	}
	call.Success = result.Success
	call.Data = make(map[string]any, len(result.Data))
	for key, value := range result.Data {
		call.Data[key] = value
	}
	encoded, encodeErr := tool.ToModelOutput(result)
	if encodeErr != nil {
		call.Result = fmt.Sprintf("encode evidence result: %v", encodeErr)
		return call
	}
	call.Result = encoded
	return call
}

func convertAgentToolCalls(calls []rlm.SubAgentToolCall) []AgentToolCall {
	if len(calls) == 0 {
		return nil
	}
	converted := make([]AgentToolCall, len(calls))
	for i, call := range calls {
		converted[i] = AgentToolCall{
			ID:        call.ID,
			Name:      call.Name,
			Arguments: call.Arguments,
			Result:    call.Result,
			Error:     call.Error,
			Stderr:    call.Stderr,
			Data:      call.Data,
			Success:   call.Success,
			Duration:  call.Duration,
		}
	}
	return converted
}

func reviewAgentOutputTokenLimit(reasoningMaxTokens int) int {
	if reasoningMaxTokens <= 0 {
		return 0
	}
	// OpenRouter counts reasoning against the completion limit. Keep the
	// existing final-answer allowance in addition to the thinking budget.
	return reasoningMaxTokens + 4096
}

// effectiveAgentOutputTokenLimit applies an explicit task budget and then caps
// it with the provider's advertised completion ceiling when available. A
// missing catalog entry is deliberately non-fatal: providers that do not
// publish a limit retain the caller's requested budget.
func effectiveAgentOutputTokenLimit(models *model.Manager, modelID string, configured int) int {
	if configured <= 0 {
		return configured
	}
	if models == nil {
		return configured
	}
	info, err := models.GetModelInfo(modelID)
	if err != nil || info == nil || info.MaxCompletionTokens <= 0 {
		return configured
	}
	return clampAgentOutputTokenLimit(configured, info.MaxCompletionTokens)
}

func clampAgentOutputTokenLimit(configured, providerMax int) int {
	if configured <= 0 || providerMax <= 0 {
		return configured
	}
	return min(configured, providerMax)
}

// isNativeCLIReviewProvider reports whether the provider or model identifies
// a native CLI subscription provider (Codex or agy) that runs its own
// shell/workspace and has no per-token API price Buckley can enforce.
func isNativeCLIReviewProvider(providerID, modelID string) bool {
	providerID = strings.ToLower(strings.TrimSpace(providerID))
	modelID = strings.ToLower(strings.TrimSpace(modelID))
	return providerID == "codex" || providerID == "agy" || strings.HasPrefix(modelID, "codex/") || strings.HasPrefix(modelID, "agy/")
}

func effectiveAgentMaxCostUSD(providerID string, configured float64) float64 {
	if isNativeCLIReviewProvider(providerID, "") {
		// Native CLI execution has no per-token API price that Buckley can
		// enforce. Keep its turn, tool, and elapsed-time budgets authoritative.
		return 0
	}
	return configured
}

func effectiveAgentInvocationCost(providerID string, pricing transparency.ModelPricing, tokens transparency.TokenUsage) float64 {
	if isNativeCLIReviewProvider(providerID, "") {
		return 0
	}
	return pricing.Calculate(tokens)
}

// agentRunnerInvocationCostDetail prices one agent invocation. The third result
// reports that the cost is an estimate from token counts and catalog prices,
// used when the provider reports no cost (for example a BYOK route) and the
// strict catalog price check cannot vouch for the price.
func agentRunnerInvocationCostDetail(models *model.Manager, providerID, modelID string, tokens transparency.TokenUsage) (float64, bool, bool) {
	if isNativeCLIReviewProvider(providerID, modelID) {
		return 0, false, false
	}
	if tokens.ProviderCostKnown && tokens.UsageEvidenceMissing {
		return tokens.ProviderCostUSD, true, false
	}
	// A BYOK response that reports $0 has not reported the upstream charge, so
	// only a positive provider figure counts as reported; zero falls through to
	// the catalog estimate.
	if tokens.ProviderCostKnown && tokens.ProviderCostIsBYOK && tokens.ProviderCostUSD > 0 {
		return tokens.ProviderCostUSD, false, false
	}
	if models == nil {
		return 0, true, false
	}
	info, err := models.GetModelInfo(modelID)
	if err != nil || info == nil {
		return 0, true, false
	}
	if info.PricingKnown {
		pricing := transparency.ModelPricing{
			InputPerMillion:  info.Pricing.Prompt,
			OutputPerMillion: info.Pricing.Completion,
		}
		if !transparency.CostUnknownForUsage(tokens, pricing) {
			return effectiveAgentInvocationCost(providerID, pricing, tokens), false, false
		}
	}
	if cost, ok := estimateAgentInvocationCost(*info, tokens); ok {
		return cost, false, true
	}
	return 0, true, false
}

// estimateAgentInvocationCost prices tokens from catalog rates. It refuses
// usage records whose counts are themselves unreliable.
func estimateAgentInvocationCost(info model.ModelInfo, tokens transparency.TokenUsage) (float64, bool) {
	if tokens.Estimated || tokens.Unclassified > 0 || tokens.ReportedUsageInconsistent || tokens.UsageEvidenceMissing {
		return 0, false
	}
	if tokens.Input < 0 || tokens.Output < 0 || tokens.Reasoning < 0 || tokens.CachedInput < 0 || tokens.ReportedCacheWrite < 0 {
		return 0, false
	}
	rates, ok := info.EstimateRates(tokens.Input)
	if !ok {
		return 0, false
	}
	cached := tokens.CachedInput
	if tokens.ReportedCachedInput != nil {
		cached = *tokens.ReportedCachedInput
	}
	if cached < 0 || cached > tokens.Input {
		return 0, false
	}
	write := tokens.ReportedCacheWrite
	if cached+write > tokens.Input {
		write = tokens.Input - cached
	}
	cacheReadRate, cacheWriteRate := rates.CacheRead, rates.CacheWrite
	if cacheReadRate == 0 {
		cacheReadRate = rates.Prompt
	}
	if cacheWriteRate == 0 {
		cacheWriteRate = rates.Prompt
	}
	fresh := tokens.Input - cached - write
	total := float64(fresh)*rates.Prompt + float64(cached)*cacheReadRate + float64(write)*cacheWriteRate +
		float64(tokens.Output+tokens.Reasoning)*rates.Completion
	return total / 1_000_000, true
}

func agentResultTokenUsage(result *AgentResult) transparency.TokenUsage {
	if result == nil {
		return transparency.TokenUsage{}
	}
	if modelusage.HasEvidence(result.Usage) {
		return transparency.CloneTokenUsage(result.Usage)
	}
	return legacyAgentRunnerTokenUsage(result.TokensUsed, result.InputTokens, result.OutputTokens)
}

func legacyAgentRunnerTokenUsage(total, input, output int) transparency.TokenUsage {
	tokens := transparency.TokenUsage{Input: input, Output: output}
	if input == 0 && output == 0 && total > 0 {
		tokens.Unclassified = total
	} else if extra := total - input - output; extra > 0 {
		tokens.Unclassified = extra
	}
	return tokens
}

func legacyFrameworkAgentTokenUsage(total, input, output int) transparency.TokenUsage {
	tokens := transparency.TokenUsage{Input: input, Output: output}
	if input == 0 && output == 0 && total > 0 {
		tokens.Unclassified = total
	}
	return tokens
}

func formatIncompleteAgentResponse(result *rlm.SubAgentResult, cause error) string {
	var b strings.Builder
	b.WriteString("> [!WARNING]\n")
	b.WriteString("> **Incomplete agent result — salvaged from completed work.**\n")
	b.WriteString("> The run ended before validation completed. This artifact is not a completed or validated result.\n\n")
	b.WriteString("## Interruption\n\n")
	b.WriteString(salvageText(cause.Error(), 2000))
	b.WriteString("\n")

	if summary := strings.TrimSpace(result.Summary); summary != "" {
		b.WriteString("\n## Partial Model Output\n\n")
		b.WriteString(salvageText(summary, 8000))
		b.WriteString("\n")
	}

	if len(result.ToolCalls) > 0 {
		b.WriteString("\n## Completed Evidence\n")
		start := max(0, len(result.ToolCalls)-12)
		for _, call := range result.ToolCalls[start:] {
			status := "failed"
			if call.Success {
				status = "completed"
			}
			b.WriteString("\n- `")
			b.WriteString(salvageText(call.Name, 200))
			b.WriteString("` — ")
			b.WriteString(status)
			if arguments := strings.TrimSpace(call.Arguments); arguments != "" {
				b.WriteString("\n  - Arguments: `")
				b.WriteString(salvageText(arguments, 800))
				b.WriteString("`")
			}
			if output := strings.TrimSpace(call.Result); output != "" {
				b.WriteString("\n  - Result:\n\n    ```text\n    ")
				output = strings.ReplaceAll(salvageText(output, 4000), "\n", "\n    ")
				b.WriteString(output)
				b.WriteString("\n    ```\n")
			}
		}
	}

	b.WriteString("\n## Accounting\n\n")
	fmt.Fprintf(&b, "- Completed model tokens: %d input, %d output, %d total\n", result.InputTokens, result.OutputTokens, result.TokensUsed)
	fmt.Fprintf(&b, "- Completed tool calls retained: %d\n", len(result.ToolCalls))
	return strings.TrimSpace(b.String()) + "\n"
}

func salvageText(value string, limit int) string {
	value = strings.TrimSpace(value)
	value = strings.ReplaceAll(value, "```", "` ` `")
	runes := []rune(value)
	if limit > 0 && len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return value
}

func newReviewSnapshotRegistry(root string, allowedTools []string, codexCommand ...string) (*tool.Registry, error) {
	return newReviewSnapshotRegistryWithLimits(root, "", allowedTools, 0, nil, codexCommand...)
}

// newReviewSnapshotRegistryWithLimits builds the snapshot-bound registry
// shared by the live review agent (Run) and the harness's deterministic
// evidence collector (CollectAgentEvidence). wrapper, when non-empty,
// configures the review verification tool to run each command through a
// remote wrapper (see reviewsandbox.Executor.SetWrapper) instead of the
// local sandbox.
func newReviewSnapshotRegistryWithLimits(root, sourceRoot string, allowedTools []string, verificationTimeout time.Duration, wrapper []string, codexCommand ...string) (*tool.Registry, error) {
	allowed := make(map[string]struct{}, len(allowedTools))
	for _, name := range allowedTools {
		name = strings.TrimSpace(name)
		switch name {
		case "read_file", "find_files", "search_text", "run_verification", "exec_program":
			allowed[name] = struct{}{}
		case "":
			continue
		default:
			return nil, fmt.Errorf("review snapshot tool %q is not in the exact snapshot review tool set", name)
		}
	}
	if len(allowed) == 0 {
		return nil, fmt.Errorf("review snapshot execution requires an explicit snapshot review tool set")
	}
	registry := tool.NewRegistry(tool.WithBuiltinFilter(func(candidate tool.Tool) bool {
		_, ok := allowed[candidate.Name()]
		return ok
	}))
	if _, enabled := allowed["run_verification"]; enabled {
		verification, err := builtin.NewRunVerificationToolWithSource(root, sourceRoot, codexCommand...)
		if err != nil {
			return nil, fmt.Errorf("create sealed review verification tool: %w", err)
		}
		if verificationTimeout > 0 {
			verification.SetTimeoutLimit(verificationTimeout)
		}
		verification.SetWrapper(wrapper)
		registry.Register(verification)
		registry.SetToolKind(verification.Name(), "execute")
	}
	registry.SetWorkDir(root)
	return registry, nil
}

func normalizeAgentReasoningEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "minimal", "low", "medium", "high", "xhigh", "max":
		return strings.ToLower(strings.TrimSpace(effort))
	default:
		return ""
	}
}

// RunWithAudit executes a task and includes context audit in the trace.
func (r *AgentRunner) RunWithAudit(ctx context.Context, systemPrompt, task string, allowedTools []string, audit *transparency.ContextAudit) (*AgentResult, error) {
	result, err := r.Run(ctx, systemPrompt, task, allowedTools, AgentExecutionOpts{})
	if result != nil && result.Trace != nil && audit != nil {
		result.Trace.Context = audit
	}
	return result, err
}
