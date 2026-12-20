package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/telemetry"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
	"m31labs.dev/buckley/pkg/tooloutcome"
	"m31labs.dev/buckley/pkg/types"
)

type toolLoopState struct {
	intervention   *agentloop.ToolIntervention
	sessionID      string
	useTools       bool
	totalUsage     model.Usage
	progress       toolLoopProgress
	governor       *agentloop.Governor
	guardReason    string
	toolsOffered   bool
	contextScale   float64
	contextRetries int
	projection     conversation.ContextProjectionStats
	route          model.ModelRoute

	reasoningFloorReported bool

	// lastProviderFinishReason is the raw finish_reason string the provider
	// reported on the most recent model call (e.g. "stop", "length",
	// "tool_calls"), captured by newToolLoopController's CallModel hook.
	// agentloop.Controller.Result.FinishReason is a different, Controller-
	// owned abstraction (empty on a normal completion) that never surfaces
	// the provider's own value, so runToolLoop reads this field instead
	// once Controller reports a normal completion -- modelFinishReasonNotice
	// and readyStatusForFinishReason both key off the provider's reason.
	lastProviderFinishReason string

	// continuation and useContinuation carry this turn's provider
	// continuation decision (decision 0001), behind the
	// models.provider_continuation flag. continuation is nil unless the
	// session is eligible and the flag is on.
	continuation     *model.ContinuationCoordinator
	useContinuation  bool
	codeModeRecovery *tool.CodeModeRecoveryState

	// deferCompletionText keeps assistant text from being streamed as an
	// accepted-looking answer while the completion contract has outstanding
	// workspace/verification debt. Tool progress and reasoning still render
	// live; the buffered text remains available to Controller for repair or
	// incomplete-result reporting.
	deferCompletionText             bool
	completionRequiresObservableSet bool
	completionStateObservationBad   bool
}

// toolLoopResult keeps provider-owned completion metadata separate from a
// Buckley-owned harness stop. Conflating these two domains produced the
// misleading provider finish_reason="loop_guard" notice in the transcript.
type toolLoopResult struct {
	Text                 string
	Usage                *model.Usage
	ProviderFinishReason string
	HarnessStopReason    string
	Streamed             bool
	presentationTextID   uint64
	presentationReasonID uint64
}

type toolLoopProgress struct {
	started            bool
	reasoningOpen      bool
	reasoningID        uint64
	textID             uint64
	presentationFailed bool
	reasoning          strings.Builder

	// textOpen, textBuf, roundRendered, and roundRenderedText track this
	// round's live-streamed assistant text bubble. textOpen is true while a
	// seeded assistant message is open for StreamChunk appends; textBuf
	// mirrors the raw deltas sent so far. closeTextProgress sets
	// roundRendered once the bubble closes and roundRenderedText to
	// whatever text the transcript now shows for it -- textBuf's raw
	// stream, or the finalized message content if closeTextProgress had to
	// correct the bubble (inline tool-call-token models, where
	// FinalizeWithTokenParsing strips markup that already rendered live).
	// All four reset at the top of every callToolLoopModel call, so
	// finishToolLoopResponse can tell whether the message it is about to
	// persist already matches what's on screen (no double-render) or still
	// needs a discrete AddMessage (continuation turns, empty responses, and
	// the reasoning-channel fallback never stream).
	textOpen          bool
	textBuf           strings.Builder
	roundRendered     bool
	roundRenderedText string
}

// runToolLoopWithIntent drives one interactive assistant turn through the shared turn
// engine (pkg/agentloop.Controller): it owns the round loop, the round
// ceiling, tool-call ID backfill, and Governor consultation that this
// package used to hand-roll, while the TUI-specific pieces --
// projection/continuation (buildToolLoopRequestWithStateForRoute), the streaming
// model call (callToolLoopTurn), tool execution and progress rendering
// (toolLoopExecuteOne), and conversation persistence (recordToolLoopCalls,
// AddToolResponseMessage) -- stay exactly as they were, wired in as
// Controller hooks. See newToolLoopController.

func (c *Controller) runToolLoopWithIntent(ctx context.Context, sess *SessionState, modelID string, taskIntent agentloop.TaskIntent) (out toolLoopResult, runErr error) {
	if err := c.validateToolLoopInputs(sess); err != nil {
		return toolLoopResult{}, err
	}

	state := c.newToolLoopState(sess, modelID, taskIntent)
	defer func() {
		out.presentationTextID = state.progress.textID
		out.presentationReasonID = state.progress.reasoningID
	}()
	ctrl, err := c.newToolLoopController(sess, modelID, &state, taskIntent)
	if err != nil {
		return toolLoopResult{}, err
	}

	// latestUsage is the Controller's cumulative usage snapshot for this
	// controller instance. A retry after a recoverable model error calls
	// Controller.Run again on the same controller, whose next Result already
	// starts from prior totals; adding snapshots would double-count completed
	// rounds.
	var latestUsage model.Usage
	for {
		if ctx.Err() != nil {
			return toolLoopResult{}, ctx.Err()
		}
		result, err := ctrl.Run(ctx)
		if result != nil {
			latestUsage = result.Usage
		}
		if err != nil {
			if partial, ok := retainedPartialToolLoopResult(result, &state); ok {
				c.markIncompleteToolLoopCompletion(&state, result.Termination.Reason)
				return partial, err
			}
			// The context/tools-unsupported fallbacks mutate state
			// (contextScale/contextRetries, useTools) and ask for a retry by
			// returning nil; Controller.Run is safe to call again on the
			// same instance since its per-round state lives in state and
			// state.governor, not in the Controller value itself. This
			// mirrors the pre-engine outer loop, where a recoverable error
			// simply continued to the next iteration on the same governor.
			if retryErr := c.handleToolLoopModelError(err, &state); retryErr == nil {
				continue
			}
			var incomplete *agentloop.IncompleteTurnError
			if result != nil && errors.As(err, &incomplete) {
				c.markIncompleteToolLoopCompletion(&state, result.Termination.Reason)
				usage := latestUsage
				return toolLoopResult{
					Text:              result.Content,
					Usage:             &usage,
					HarnessStopReason: result.Termination.Reason,
				}, err
			}
			return toolLoopResult{}, err
		}
		if completionErr := result.RequireConclusive(); completionErr != nil {
			c.markIncompleteToolLoopCompletion(&state, result.Termination.Reason)
			usage := latestUsage
			return toolLoopResult{Text: result.Content, Usage: &usage, HarnessStopReason: result.Termination.Reason}, completionErr
		}

		switch result.FinishReason {
		case agentloop.FinishReasonLoopGuard:
			finished, finishErr := c.finishToolLoopResponse(sess, result.Message, latestUsage, "", &state)
			finished.HarnessStopReason = result.Termination.Reason
			return finished, finishErr
		case agentloop.FinishReasonEmptyChoices:
			// callToolLoopModel already turns an empty stream response into
			// a hard error (model.NoResponseChoicesError) before it ever
			// reaches Controller, matching the pre-engine behavior where an
			// empty response failed the turn; this branch is defensive.
			return toolLoopResult{}, fmt.Errorf("model returned no response choices")
		}
		// result.FinishReason == "" here (Controller's own abstraction for a
		// normal completion); the provider's raw finish_reason -- what
		// modelFinishReasonNotice and readyStatusForFinishReason key off --
		// is state.lastProviderFinishReason, captured by the CallModel hook.
		return c.finishToolLoopResponse(sess, result.Message, latestUsage, state.lastProviderFinishReason, &state)
	}
}

func (c *Controller) validateToolLoopInputs(sess *SessionState) error {
	if c.modelMgr == nil {
		return fmt.Errorf("model manager unavailable")
	}
	if sess == nil || sess.Conversation == nil {
		return fmt.Errorf("session unavailable")
	}
	return nil
}

func (c *Controller) newToolLoopState(sess *SessionState, modelID string, taskIntents ...agentloop.TaskIntent) toolLoopState {
	taskIntent := agentloop.UnknownIntent
	if len(taskIntents) > 0 {
		taskIntent = taskIntents[0]
	}
	route := model.ModelRoute{RequestedModel: modelID, SelectedModel: modelID}
	if c != nil && c.modelMgr != nil {
		if resolved, err := c.modelMgr.ResolveModelRoute(modelID); err == nil {
			route = resolved
		}
	}
	return toolLoopState{
		sessionID: sess.ID,
		useTools: !c.consumeDisableToolsNextTurn(sess) &&
			sess.ToolRegistry != nil &&
			c.modelMgr.OfferToolsForRoute(route),
		governor:                        newInteractiveToolLoopGovernor(c.cfg),
		contextScale:                    1,
		route:                           route,
		codeModeRecovery:                &tool.CodeModeRecoveryState{},
		deferCompletionText:             taskIntent == agentloop.MutationIntent,
		completionRequiresObservableSet: taskIntent == agentloop.MutationIntent,
	}
}

// continuationCoordinatorForSession lazily creates and caches this session's
// ContinuationCursor coordinator (decision 0001), restoring persisted state
// for the resolved provider/model on first use. It returns nil when the
// coordinator is unavailable (no model manager).
func (c *Controller) continuationCoordinatorForSession(sess *SessionState) *model.ContinuationCoordinator {
	if c == nil || sess == nil || c.modelMgr == nil {
		return nil
	}
	if sess.continuation == nil {
		var store model.ContinuationStore
		if c.store != nil {
			store = c.store
		}
		sess.continuation = model.NewContinuationCoordinator(c.modelMgr, store, sess.ID)
		if sess.Conversation.HasPartialHistory() {
			sess.continuation.Reset()
		}
	}
	return sess.continuation
}

// continuationEligibleForRoute reports whether this turn should attempt
// provider continuation for route: the opt-in flag is on and the resolved
// provider advertises continuation support for the route.

func (c *Controller) continuationEligibleForRoute(route model.ModelRoute) bool {
	if c == nil || c.cfg == nil || !c.cfg.Models.ProviderContinuation || c.modelMgr == nil {
		return false
	}
	return c.modelMgr.SupportsContinuationForRoute(route)
}

// newToolLoopController wires the shared turn engine (pkg/agentloop) for
// one interactive turn. Every hook delegates to the same TUI-specific logic
// this package always used, so the migration changes only who drives the
// round loop:
//
//   - BuildRequest re-derives and re-projects the request every round via
//     buildToolLoopRequestWithStateForRoute (continuation pinning, the epoch rule,
//     and the context-scale retry all stay exactly as they were); it also
//     records the 1-based round number Controller assigns so CallModel can
//     reproduce the old 0-based "iteration" the status line expects.
//   - CallModel is callToolLoopTurn: the continuation-aware call for an
//     eligible round, or the streaming call otherwise. Repaired tool-call
//     names (normalizeToolLoopCalls) are applied here, before Controller
//     ever sees the response, so the corrected name is what gets persisted
//     to history and dispatched -- matching the pre-engine order exactly.
//   - DispatchTools executes each call via toolLoopExecuteOne, the
//     execution/progress/formatting core.
//   - History persists exactly what recordToolLoopCalls and
//     AddToolResponseMessage always did; Controller calls it once per
//     assistant tool-call message and once per tool result, never for the
//     turn's final answer (finishToolLoopResponse still owns that, so nothing
//     double-appends).
//   - Governor is state.governor directly, so Controller's round ceiling and
//     per-call Observe() consultation share the one instance this turn's
//     other guard-adjacent code (contextScale retries) already references.
func (c *Controller) newToolLoopController(sess *SessionState, modelID string, state *toolLoopState, taskIntent agentloop.TaskIntent) (*agentloop.Controller, error) {
	currentRound := 0
	var allowedTools []string

	buildRequest := func(ctx context.Context, round int) (model.ChatRequest, error) {
		c.mu.Lock()
		c.flushConsultationsLocked(sess)
		if sess.persistenceErr == nil {
			sess.persistenceErr = c.boundSessionWorkingSetLocked(sess)
		}
		persistErr := sess.persistenceErr
		c.mu.Unlock()
		if persistErr != nil {
			return model.ChatRequest{}, persistErr
		}
		if err := c.checkStorageBudget(ctx); err != nil {
			return model.ChatRequest{}, err
		}
		currentRound = round
		route, err := c.modelMgr.ResolveModelRoute(modelID)
		if err != nil {
			return model.ChatRequest{}, err
		}
		allowedTools = toolLoopAllowedTools(sess)
		req, nextUseTools := c.buildToolLoopRequestWithStateForRoute(sess, route, state.useTools, allowedTools, state)
		state.useTools = nextUseTools
		return req, nil
	}

	// useContinuation (Controller's parameter) is ignored: state.useContinuation,
	// set by buildToolLoopRequestWithStateForRoute just above, already carries this
	// round's continuation decision, and callToolLoopTurn reads it directly.
	callModel := agentloop.ModelCallerFunc(func(ctx context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
		iteration := currentRound - 1
		if iteration < 0 {
			iteration = 0
		}
		resp, err := c.callToolLoopTurn(ctx, sess, modelID, iteration, req, state)
		if resp != nil && len(resp.Choices) > 0 {
			resp.Choices[0].Message.ToolCalls = normalizeToolLoopCalls(sess.ToolRegistry, resp.Choices[0].Message.ToolCalls, allowedTools)
			state.lastProviderFinishReason = resp.Choices[0].FinishReason
		}
		if err != nil {
			return resp, err
		}
		return resp, nil
	})

	dispatch := agentloop.ToolDispatcherFunc(func(ctx context.Context, calls []model.ToolCall) ([]agentloop.ToolOutcome, error) {
		return c.dispatchToolLoopCalls(ctx, sess, allowedTools, state, calls)
	})

	history := agentloop.HistorySinkFunc(func(msg model.Message) {
		switch {
		case msg.Role == "assistant" && len(msg.ToolCalls) > 0:
			c.recordToolLoopCalls(sess, msg.ToolCalls, msg, state)
		case msg.Role == "tool":
			c.mu.Lock()
			sess.Conversation.AddToolResponseMessage(msg.ToolCallID, msg.Name, model.ExtractTextContentOrEmpty(msg.Content))
			c.saveLatestConversationMessage(sess)
			c.mu.Unlock()
		case msg.Role == "user":
			if c.app != nil {
				c.app.SetStatus("Checking changes")
			}
			c.mu.Lock()
			sess.Conversation.AddUserMessage(model.ExtractTextContentOrEmpty(msg.Content))
			c.saveLatestConversationMessage(sess)
			c.mu.Unlock()
		}
	})

	if os.Getenv("BUCKLEY_INTERVENTIONS") == "1" && c.evaluator != nil {
		state.intervention = &agentloop.ToolIntervention{Rules: c.evaluator}
	}
	return agentloop.NewController(agentloop.ControllerConfig{
		Intervention:                  state.intervention,
		Advisor:                       c.turnAdvisor(sess),
		Governor:                      state.governor,
		Progress:                      newInteractiveProgressController(c.cfg),
		FinalizeOnStop:                true,
		AllowParallelToolBatch:        true,
		CompletionContract:            toolLoopCompletionContract(taskIntent),
		StopOnUnavailableVerification: true,
		LifecycleObserver:             telemetry.NewAgentLoopObserver(c.telemetry),
		BuildRequest:                  buildRequest,
		CallModel:                     callModel,
		DispatchTools:                 dispatch,
		History:                       history,
		OnModelRetry:                  func(notice string) { c.persistAndRenderIncompleteNotice(sess, notice) },
		ContextWindow: func(mid string) int {
			if c.modelMgr == nil {
				return 0
			}
			window, _ := c.modelMgr.GetContextLength(mid)
			return window
		},
	})
}

func toolLoopResultError(result *builtin.Result, err error) string {
	if err != nil {
		return err.Error()
	}
	if result == nil {
		return "tool returned no result"
	}
	return result.Error
}

func toolLoopResultString(result *builtin.Result, key string) string {
	if result == nil || result.Data == nil {
		return ""
	}
	value, _ := result.Data[key].(string)
	return value
}

func toolLoopCompletionContract(taskIntent agentloop.TaskIntent) *agentloop.CompletionContract {
	if !taskIntent.Valid() {
		taskIntent = agentloop.UnknownIntent
	}
	return &agentloop.CompletionContract{
		RequirePostChangeVerification: true,
		RequireObservableChange:       taskIntent == agentloop.MutationIntent,
		MaxRepairAttempts:             1,
		MaxVerificationUnavailable:    3,
		TaskIntent:                    taskIntent,
	}
}

func retainedPartialToolLoopResult(result *agentloop.Result, state *toolLoopState) (toolLoopResult, bool) {
	if result == nil || !result.Partial {
		return toolLoopResult{}, false
	}
	text := strings.TrimSpace(result.Content)
	if text == "" {
		text = strings.TrimSpace(model.ExtractTextContentOrEmpty(result.Message.Content))
	}
	usage := result.Usage
	out := toolLoopResult{
		Text:                 text,
		Usage:                &usage,
		HarnessStopReason:    result.Termination.Reason,
		ProviderFinishReason: "",
	}
	if state != nil {
		out.ProviderFinishReason = state.lastProviderFinishReason
	}
	return out, true
}

func (c *Controller) toolLoopMetadata(sess *SessionState, name string) tool.ToolMetadata {
	if sess == nil || sess.ToolRegistry == nil {
		return tool.DefaultMetadata()
	}
	registered, ok := sess.ToolRegistry.Get(name)
	if !ok {
		return tool.DefaultMetadata()
	}
	return tool.GetMetadata(registered)
}

func updateToolLoopCompletionDebt(state *toolLoopState, outcome agentloop.ToolOutcome) {
	if state == nil {
		return
	}
	if outcome.StateObservationFailed {
		state.completionStateObservationBad = true
		state.deferCompletionText = true
		return
	}
	if outcome.StateChanged {
		state.completionRequiresObservableSet = false
		state.deferCompletionText = true
		return
	}
	if outcome.VerificationObserved && !state.completionStateObservationBad {
		if state.completionRequiresObservableSet {
			state.deferCompletionText = true
			return
		}
		state.deferCompletionText = !outcome.VerificationPassed
	}
}

func (c *Controller) markIncompleteToolLoopCompletion(state *toolLoopState, reason string) {
	if c == nil || c.app == nil || state == nil || !state.progress.roundRendered {
		return
	}
	if strings.TrimSpace(state.progress.roundRenderedText) == "" {
		return
	}
	detail := strings.TrimSpace(reason)
	if detail == "" {
		detail = "the turn stopped before Buckley could accept a conclusive final answer"
	}
	diagnostic := "Buckley could not accept this streamed draft as final because " + strings.TrimSuffix(detail, ".") + "."
	if state.progress.textID != 0 {
		c.app.updatePresentation(state.progress.textID, diagnostic)
	} else {
		c.app.ReplaceLastMessage(diagnostic)
	}
	state.progress.roundRendered = false
	state.progress.roundRenderedText = ""
}

// callToolLoopTurn executes one model turn, using the continuation-aware
// non-streaming path when this turn is eligible (decision 0001) and falling
// back to the normal streaming path otherwise. req already carries the full
// projected message list either way, so a continuation error can retry
// through the normal streaming path with the same request: a broken
// continuation never fails the turn.
func (c *Controller) callToolLoopTurn(ctx context.Context, sess *SessionState, modelID string, iteration int, req model.ChatRequest, state *toolLoopState) (*model.ChatResponse, error) {
	if !state.useContinuation || state.continuation == nil {
		return c.callToolLoopModel(ctx, req, modelID, iteration, sess, state)
	}

	// Predict hit/reset for the in-flight status line from whether the
	// cursor currently holds a represented prefix to reuse; Call below
	// records the actual outcome once it is known.
	state.projection.ContinuationHit = state.continuation.Active()
	status := modelProcessStatus(modelID, iteration, len(req.Tools), req.Reasoning)
	if projection := contextProjectionStatus(state.projection); projection != "" {
		status += ", " + projection
	}
	c.app.StartProcessStatus(status)
	resp, err := state.continuation.CallForRoute(ctx, req, req.Route)
	c.app.StopProcessStatus()
	if err == nil {
		state.projection.ContinuationHit = state.continuation.Hit()
		return resp, nil
	}
	if resp != nil {
		// The shared Controller owns accounting, preservation and safe recovery
		// of a continuation that returned billable material with an error.
		return resp, err
	}

	// Continuation broke; reset and retry once through the normal streaming
	// path rather than failing the turn.
	state.continuation.Reset()
	if c.app != nil {
		c.app.SetStatus("Continuation unavailable; retrying without it")
	}
	return c.callToolLoopModel(ctx, req, modelID, iteration, sess, state)
}

func (c *Controller) handleToolLoopModelError(err error, state *toolLoopState) error {
	if c.handleToolLoopContextError(err, state) {
		return nil
	}
	if state != nil && state.useTools && model.IsToolUnsupportedError(err) {
		c.app.SetStatus("Retrying without tools")
		state.useTools = false
		return nil
	}
	return err
}

func toolLoopAllowedTools(sess *SessionState) []string {
	if sess == nil || sess.SkillState == nil {
		return nil
	}
	return sess.SkillState.ToolFilter()
}

func (c *Controller) buildToolLoopRequestWithStateForRoute(sess *SessionState, route model.ModelRoute, useTools bool, allowedTools []string, state *toolLoopState) (model.ChatRequest, bool) {
	useContinuation := state != nil && c.continuationEligibleForRoute(route)
	var coordinator *model.ContinuationCoordinator
	if useContinuation {
		coordinator = c.continuationCoordinatorForSession(sess)
		useContinuation = coordinator != nil
	}

	req := model.ChatRequest{
		Model:     route.RequestedModel,
		SessionID: sess.ID,
		Route:     route,
	}
	offerTools, unavailable := c.modelMgr.ToolAvailabilityForRoute(route)
	req.ToolsCatalogConfirmedUnavailable = unavailable
	// The raw transcript is compacted once, by the projection below, and only
	// when it exceeds the context budget. A sliding compaction window here
	// rewrote history every turn, so the prompt cache never got past it.
	req.Messages = c.buildContinuationMessagesForSession(sess)

	if useTools && sess.ToolRegistry != nil && (c.modelMgr == nil || offerTools) {
		if allowedTools != nil {
			sess.ToolRegistry.SetDiscoveredTools(allowedTools...)
		}
		tools := sess.ToolRegistry.ToOpenAIFunctionsGoverned(c.evaluator, "interactive", "coding", allowedTools, 0)
		if len(tools) > 0 {
			req.Tools = tools
			req.ToolChoice = "auto"
			if c.modelMgr != nil && c.modelMgr.SupportsParameterForRoute(route, "parallel_tool_calls") {
				parallel := true
				req.ParallelToolCalls = &parallel
			}
		} else {
			useTools = false
		}
	} else {
		useTools = false
		if sess.ToolRegistry.Count() > 0 {
			req.Messages = append(req.Messages, model.Message{
				Role:    "system",
				Content: "No local tools are available in this request. Do not claim to have inspected, changed, or verified external state unless it is already present in the conversation.",
			})
		}
	}

	c.mu.Lock()
	chatConfig := c.cfg
	if chatConfig != nil {
		snapshot := *chatConfig
		chatConfig = &snapshot
	}
	c.mu.Unlock()
	reasoningOff := chatConfig != nil && (strings.EqualFold(chatConfig.Models.Reasoning, "off") || strings.EqualFold(chatConfig.Models.Reasoning, "none"))
	upstreamModel := strings.TrimPrefix(route.SelectedModel, "openrouter/")
	if reasoningOff && route.ProviderID == "openrouter" &&
		(upstreamModel == "meta/muse-ember-1.1:free" || upstreamModel == "meta/muse-ember-1.1-20261208:free") {
		// OpenRouter rejects disabled reasoning on Ember. Keep its replay data
		// at the lowest supported effort instead.
		reasoningOff = false
		req.Reasoning = &model.ReasoningConfig{Effort: "minimal"}
		if state != nil && !state.reasoningFloorReported {
			state.reasoningFloorReported = true
			c.app.Post(AddMessageMsg{
				SessionID: sess.ID, Epoch: c.app.presentationEpoch.Load(), Source: "system",
				Content: "Muse Ember requires reasoning. Using minimal effort for this turn.",
			})
		}
	} else if c.modelMgr != nil && c.modelMgr.SupportsReasoningForRoute(route) {
		req.Reasoning = &model.ReasoningConfig{Exclude: &reasoningOff}
		if reasoningOff {
			enabled := false
			req.Reasoning.Enabled = &enabled
		} else if effort := model.ResolveReasoningEffort(chatConfig, tuiRouteReasoningChecker{manager: c.modelMgr, route: route}, c.rulesEngine, route.SelectedModel, "execution"); effort != "" {
			req.Reasoning.Effort = effort
		} else {
			enabled := true
			req.Reasoning.Enabled = &enabled
		}
	}
	if c.modelMgr != nil && c.modelMgr.SupportsParameterForRoute(route, "include_reasoning") {
		include := !reasoningOff
		req.IncludeReasoning = &include
	}
	contextWindow := 0
	if c.modelMgr != nil {
		contextWindow, _ = c.modelMgr.GetContextLengthForRoute(route)
	}
	scale := 1.0
	if state != nil && state.contextScale > 0 {
		scale = state.contextScale
	}

	pinnedFromIndex := 0
	if useContinuation {
		coordinator.Restore(route.ProviderID, route.SelectedModel, req.Messages)
		pinnedFromIndex = coordinator.PinnedFromIndex()
	}

	rawMessages := stripStaleTUIChatReasoning(req.Messages, route.ProviderID)
	projected, projection := conversation.ProjectModelMessagesForRequestPinned(rawMessages, req, contextWindow, scale, pinnedFromIndex)
	if pinnedFromIndex > 0 && projection.ProjectedTokens > projection.BudgetTokens {
		// Epoch rule (decision 0001): projection cannot fit the request
		// without compacting inside the region the cursor represents. Reset
		// the cursor deliberately -- one full recompiled request -- so this
		// is an intentional epoch boundary rather than a fingerprint
		// mismatch discovered mid-turn.
		coordinator.Reset()
		pinnedFromIndex = 0
		projected, projection = conversation.ProjectModelMessagesForRequestPinned(rawMessages, req, contextWindow, scale, 0)
	}
	req.Messages = projected
	if state != nil {
		state.projection = projection
		state.useContinuation = useContinuation
		state.continuation = coordinator
		state.route = route
		state.toolsOffered = len(req.Tools) > 0
	}
	return req, useTools
}

type tuiRouteReasoningChecker struct {
	manager *model.Manager
	route   model.ModelRoute
}

func (c tuiRouteReasoningChecker) SupportsReasoning(string) bool {
	return c.manager != nil && c.manager.SupportsReasoningForRoute(c.route)
}

func (c tuiRouteReasoningChecker) ResolveReasoningCapability(string) model.CapabilityResolution {
	if c.manager == nil {
		return model.CapabilityResolution{Model: c.route.SelectedModel, ProviderID: c.route.ProviderID, Capability: "reasoning", State: model.CapabilityUnknown, Source: "checker_unavailable"}
	}
	return c.manager.ResolveReasoningCapabilityForRoute(c.route)
}

func (c *Controller) callToolLoopModel(ctx context.Context, req model.ChatRequest, modelID string, iteration int, sess *SessionState, state *toolLoopState) (*model.ChatResponse, error) {
	status := modelProcessStatus(modelID, iteration, len(req.Tools), req.Reasoning)
	if estimate := model.EstimateRequestTokens(req); estimate.Total >= 1000 {
		status += fmt.Sprintf(", ~%.1fk input", float64(estimate.Total)/1000)
	}
	if state != nil {
		if projection := contextProjectionStatus(state.projection); projection != "" {
			status += ", " + projection
		}
	}
	c.app.StartProcessStatus(status)
	defer c.app.StopProcessStatus()

	chunks, errs := c.modelMgr.ChatCompletionStreamForRoute(ctx, req, req.Route)
	accumulator := model.AcquireStreamAccumulator()
	defer model.ReleaseStreamAccumulator(accumulator)
	if state != nil {
		c.mu.Lock()
		canRetire := sess.persistenceErr == nil
		c.mu.Unlock()
		if canRetire {
			c.app.retirePresentation(state.progress.textID)
			c.app.retirePresentation(state.progress.reasoningID)
		}
		state.progress.reasoningOpen = false
		state.progress.reasoningID = 0
		state.progress.textID = 0
		state.progress.presentationFailed = false
		state.progress.reasoning.Reset()
		state.progress.textOpen = false
		state.progress.textBuf.Reset()
		state.progress.roundRendered = false
		state.progress.roundRenderedText = ""
	}

	var responseID string
	var responseModel string
	var finishReason string
	receivedChoice := false
	partialResponse := func() *model.ChatResponse {
		message := accumulator.FinalizeWithTokenParsing()
		if message.Role == "" {
			message.Role = "assistant"
		}
		usage := model.Usage{}
		if streamedUsage := accumulator.Usage(); streamedUsage != nil {
			usage = *streamedUsage
		}
		return &model.ChatResponse{
			ID:                responseID,
			Model:             responseModel,
			ExecutionIdentity: accumulator.ExecutionIdentity(),
			Choices: []model.Choice{{
				Message:      message,
				FinishReason: finishReason,
			}},
			Usage: usage,
		}
	}
	partialResponseIfObserved := func(err error) (*model.ChatResponse, error) {
		resp := partialResponse()
		message := resp.Choices[0].Message
		if resp.Usage.TotalTokens > 0 || strings.TrimSpace(model.ExtractTextContentOrEmpty(message.Content)) != "" || strings.TrimSpace(message.Reasoning) != "" || len(message.ToolCalls) > 0 {
			return resp, err
		}
		return nil, err
	}
	processChunk := func(chunk model.StreamChunk) {
		if chunk.ID != "" {
			responseID = chunk.ID
		}
		if chunk.Model != "" {
			responseModel = chunk.Model
		}
		accumulator.Add(chunk)
		for _, choice := range chunk.Choices {
			receivedChoice = true
			if state != nil {
				state.intervention.Observe(choice.Delta.ToolCalls)
			}
			c.appendReasoningProgress(state, sess, choice.Delta)
			c.appendTextProgress(state, sess, choice.Delta.Content)
			if choice.FinishReason != nil {
				finishReason = *choice.FinishReason
			}
		}
	}
	drainReadyChunks := func() {
		if chunks == nil {
			return
		}
		ready := len(chunks)
		for i := 0; i < ready; i++ {
			chunk, ok := <-chunks
			if !ok {
				chunks = nil
				return
			}
			processChunk(chunk)
		}
	}
	for chunks != nil || errs != nil {
		select {
		case <-ctx.Done():
			drainReadyChunks()
			c.closeTextProgress(state, sess, "", false)
			return partialResponseIfObserved(ctx.Err())
		case chunk, ok := <-chunks:
			if !ok {
				chunks = nil
				continue
			}
			processChunk(chunk)
		case err, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			if err != nil {
				drainReadyChunks()
				c.closeTextProgress(state, sess, "", false)
				return partialResponseIfObserved(err)
			}
		}
	}

	message := accumulator.FinalizeWithTokenParsing()
	c.closeTextProgress(state, sess, model.ExtractTextContentOrEmpty(message.Content), true)
	if !receivedChoice {
		resp := partialResponse()
		return resp, model.NoResponseChoicesError(req, resp)
	}
	if message.Role == "" {
		message.Role = "assistant"
	}
	usage := model.Usage{}
	if streamedUsage := accumulator.Usage(); streamedUsage != nil {
		usage = *streamedUsage
	}
	return &model.ChatResponse{
		ID:                responseID,
		Model:             responseModel,
		ExecutionIdentity: accumulator.ExecutionIdentity(),
		Choices: []model.Choice{{
			Message:      message,
			FinishReason: finishReason,
		}},
		Usage: usage,
	}, nil
}

func (c *Controller) appendReasoningProgress(state *toolLoopState, sess *SessionState, delta model.MessageDelta) {
	if c == nil || c.app == nil || state == nil || sess == nil {
		return
	}
	text := delta.Reasoning
	if strings.TrimSpace(text) == "" {
		text = visibleReasoningDetails(delta.ReasoningDetails)
	}
	if text == "" {
		return
	}
	state.progress.reasoning.WriteString(text)
	display := "Thinking\n\n" + model.NormalizeReasoningText(state.progress.reasoning.String())
	if !state.progress.started {
		state.progress.started = true
	}
	if state.progress.reasoningID == 0 {
		state.progress.reasoningID = c.app.beginReasoningPresentation(sess.ID, state.progress.textID)
	}
	if state.progress.reasoningID != 0 {
		c.app.updatePresentation(state.progress.reasoningID, display)
	}
	state.progress.reasoningOpen = true
}

// appendTextProgress streams one assistant text delta into the transcript
// only when the current completion state has no outstanding verification
// debt. It always buffers text in state.progress.textBuf so the controller
// can still validate, repair, or report incomplete drafts without making a
// premature answer look accepted on screen.
func (c *Controller) appendTextProgress(state *toolLoopState, sess *SessionState, text string) {
	if c == nil || c.app == nil || state == nil || sess == nil || text == "" {
		return
	}
	if !state.progress.started {
		state.progress.started = true
	}
	if state.deferCompletionText {
		state.progress.textBuf.WriteString(text)
		return
	}
	// A new assistant bubble is about to become the last message; any
	// reasoning bubble that was open no longer is.
	state.progress.reasoningOpen = false
	if !state.progress.textOpen && !state.progress.presentationFailed {
		state.progress.textID = c.app.beginAssistantPresentation(sess.ID)
		state.progress.textOpen = state.progress.textID != 0
		state.progress.presentationFailed = !state.progress.textOpen
	}
	state.progress.textBuf.WriteString(text)
	if state.progress.textOpen {
		c.app.StreamChunk(sess.ID, text)
	}
}

// closeTextProgress finalizes this round's streamed assistant bubble, if
// one is open. finalText is the round's finalized message content (post
// token-parsing); when it differs from what was actually streamed -- the
// inline tool-call-token models, where FinalizeWithTokenParsing strips
// markup that already rendered live -- the bubble is corrected in place
// before it closes, so no double-render still yields a transcript that
// matches persisted history exactly.
func (c *Controller) closeTextProgress(state *toolLoopState, sess *SessionState, finalText string, finalized bool) {
	if c == nil || c.app == nil || state == nil || !state.progress.textOpen {
		return
	}
	rendered := state.progress.textBuf.String()
	corrected := finalized && finalText != rendered
	if corrected {
		rendered = finalText
	}
	delivered := false
	if sess != nil {
		c.app.finishStream(sess.ID, finalText, corrected)
		_, delivered = c.app.live.snapshot(state.progress.textID)
	}
	state.progress.textOpen = false
	state.progress.roundRendered = delivered
	state.progress.roundRenderedText = rendered
}

func visibleReasoningDetails(details []model.ReasoningDetail) string {
	var b strings.Builder
	for _, detail := range details {
		if detail.Text != "" {
			b.WriteString(detail.Text)
		} else if detail.Summary != "" {
			b.WriteString(detail.Summary)
		}
	}
	return b.String()
}

// finishToolLoopResponse persists the turn's final assistant message and
// reports whether it was already rendered live: state.progress reflects the
// most recent callToolLoopModel call, which streams and closes its bubble
// before returning, so a match here means the transcript already shows text
// identical to what's being persisted (no double-render needed). A
// continuation turn, an empty response, or the reasoning-channel fallback
// never streamed, so the caller still renders those with a discrete
// AddMessage.
func (c *Controller) finishToolLoopResponse(sess *SessionState, msg model.Message, totalUsage model.Usage, providerFinishReason string, state *toolLoopState) (toolLoopResult, error) {
	c.app.SetStatus("Finalizing response")
	text, err := model.ExtractTextContent(msg.Content)
	if err != nil {
		return toolLoopResult{}, err
	}
	if text == "" && strings.TrimSpace(msg.Reasoning) != "" {
		text = msg.Reasoning
	}
	c.mu.Lock()
	sess.Conversation.AddAssistantMessageWithReasoningDetails(text, msg.Reasoning, msg.ReasoningDetails)
	saveErr := c.saveLatestConversationMessage(sess)
	if state != nil {
		c.app.live.accept(state.progress.textID)
		c.app.live.accept(state.progress.reasoningID)
	}
	c.mu.Unlock()
	if saveErr == nil && state != nil {
		c.app.retirePresentation(state.progress.textID)
		c.app.retirePresentation(state.progress.reasoningID)
	}
	if saveErr != nil {
		return toolLoopResult{}, saveErr
	}
	streamed := state != nil && state.progress.roundRendered && text != "" && state.progress.roundRenderedText == text
	return toolLoopResult{
		Text:                 text,
		Usage:                &totalUsage,
		ProviderFinishReason: providerFinishReason,
		Streamed:             streamed,
	}, nil
}

func normalizeToolLoopCalls(registry *tool.Registry, calls []model.ToolCall, allowedTools []string) []model.ToolCall {
	for i := range calls {
		if calls[i].ID == "" {
			calls[i].ID = fmt.Sprintf("tool-%d", i+1)
		}
		if repairedName, ok := resolveToolCallName(registry, calls[i].Function.Name, allowedTools); ok {
			calls[i].Function.Name = repairedName
		}
		repairToolCallByArguments(registry, &calls[i], allowedTools)
	}
	return calls
}

func repairToolCallByArguments(registry *tool.Registry, call *model.ToolCall, allowedTools []string) {
	if registry == nil || call == nil || call.Function.Name != "run_tests" {
		return
	}
	params, err := tool.DecodeArguments(call.Function.Arguments)
	if err != nil {
		return
	}
	command, _ := params["command"].(string)
	if strings.TrimSpace(command) == "" || hasAnyToolParam(params, "path", "pattern", "coverage", "verbose") {
		return
	}
	if _, ok := registry.Get("run_shell"); ok && tool.IsToolAllowed("run_shell", allowedTools) {
		call.Function.Name = "run_shell"
	}
}

func hasAnyToolParam(params map[string]any, names ...string) bool {
	for _, name := range names {
		if _, ok := params[name]; ok {
			return true
		}
	}
	return false
}

// recordToolLoopCalls persists this round's tool-call turn, preserving any
// preamble text the model wrote before the calls (msg.Content) so it
// survives into wire history for subsequent requests -- see
// conversation.AddToolCallMessageWithContent.
func (c *Controller) recordToolLoopCalls(sess *SessionState, calls []model.ToolCall, msg model.Message, state *toolLoopState) {
	c.app.SetStatus(fmt.Sprintf("Model requested %d tool call(s)", len(calls)))
	preamble := model.ExtractTextContentOrEmpty(msg.Content)
	c.mu.Lock()
	sess.Conversation.AddToolCallMessageWithContent(preamble, calls, msg.Reasoning, msg.ReasoningDetails)
	saveErr := c.saveLatestConversationMessage(sess)
	if state != nil {
		c.app.live.accept(state.progress.textID)
		c.app.live.accept(state.progress.reasoningID)
	}
	c.mu.Unlock()
	if saveErr == nil && state != nil {
		c.app.retirePresentation(state.progress.textID)
		c.app.retirePresentation(state.progress.reasoningID)
	}
}

// toolLoopExecuteOne runs one tool call -- argument parsing, registry and
// active-skill allow checks, shell-output-streaming context, execution, the
// per-call transcript progress messages (appendToolCallProgress/
// appendToolResultProgress), and model-facing result formatting -- and
// reports the formatted content plus the raw result/error so a caller can
// derive success and apply its own guard/history handling. This is the core
// the agentloop.Controller-driven Dispatcher (newToolLoopController) calls;
// neither the loop guard nor conversation persistence happens here.
func (c *Controller) dispatchToolLoopCalls(ctx context.Context, sess *SessionState, allowedTools []string, state *toolLoopState, calls []model.ToolCall) ([]agentloop.ToolOutcome, error) {
	if state != nil && !state.toolsOffered {
		return c.rejectUnexpectedToolLoopCalls(ctx, state, calls), nil
	}
	outcomes := make([]agentloop.ToolOutcome, 0, len(calls))
	for i := 0; i < len(calls); {
		if ctx.Err() != nil {
			return outcomes, ctx.Err()
		}
		if c != nil && sess != nil {
			c.mu.Lock()
			persistErr := sess.persistenceErr
			c.mu.Unlock()
			if persistErr != nil {
				return outcomes, persistErr
			}
			if err := c.checkStorageBudget(ctx); err != nil {
				return outcomes, err
			}
		}
		if isTUIConcurrentReadTool(sess, calls[i].Function.Name) {
			j := i + 1
			for j < len(calls) && isTUIConcurrentReadTool(sess, calls[j].Function.Name) {
				j++
			}
			if j-i >= 2 {
				batchOutcomes := c.dispatchToolLoopReadBatch(ctx, sess, calls[i:j], allowedTools, state)
				outcomes = append(outcomes, batchOutcomes...)
				i = j
				continue
			}
		}
		tc := calls[i]
		metadata := c.toolLoopMetadata(sess, tc.Function.Name)
		observation := tooloutcome.BeginWithMetadata(ctx, c.workDir, metadata)
		modelResult, result, execErr := c.toolLoopExecuteOne(ctx, sess, tc, i+1, len(calls), allowedTools, state)
		outcome := finishToolLoopObservation(ctx, tc.Function.Name, metadata, observation, modelResult, result, execErr)
		updateToolLoopCompletionDebt(state, outcome)
		outcomes = append(outcomes, outcome)
		i++
	}
	return outcomes, nil
}

const maxTUIConcurrentReadTools = 8

func isTUIConcurrentReadTool(sess *SessionState, toolName string) bool {
	if sess == nil || sess.ToolRegistry == nil {
		return false
	}
	kind := sess.ToolRegistry.ToolKind(toolName)
	return kind == "read" || kind == "search"
}

func finishToolLoopObservation(ctx context.Context, toolName string, metadata tool.ToolMetadata, observation tooloutcome.Observation, modelResult string, result *builtin.Result, execErr error) agentloop.ToolOutcome {
	success := execErr == nil && result != nil && result.Success
	yield := tool.ResultYieldForTool(toolName, result, execErr)
	outcome := agentloop.ToolOutcome{
		Content:       modelResult,
		Success:       success,
		Error:         toolLoopResultError(result, execErr),
		Stderr:        toolLoopResultString(result, "stderr"),
		EffectClass:   string(metadata.Impact),
		YieldObserved: yield.Observed,
		YieldCount:    yield.Count,
		YieldUnit:     yield.Unit,
	}
	return observation.Finish(ctx, outcome, metadata, result, execErr)
}

func prepareToolLoopInvocation(sess *SessionState, tc model.ToolCall, allowedTools []string) (map[string]any, string, error) {
	params, err := parseToolParams(tc.Function.Arguments)
	if err != nil {
		guardErr := fmt.Errorf("invalid arguments: %w", err)
		return nil, fmt.Sprintf("Error: invalid tool arguments: %v", err), guardErr
	}
	if sess == nil || sess.ToolRegistry == nil {
		guardErr := fmt.Errorf("tool registry unavailable")
		return nil, "Error: tool registry unavailable", guardErr
	}
	if !tool.IsToolAllowed(tc.Function.Name, allowedTools) {
		notAllowedErr := fmt.Errorf("tool %s not allowed by active skills", tc.Function.Name)
		return nil, "Error: " + notAllowedErr.Error(), notAllowedErr
	}
	if params == nil {
		params = make(map[string]any)
	}
	if tc.ID != "" {
		params[tool.ToolCallIDParam] = tc.ID
	}
	return params, "", nil
}

func (c *Controller) formatToolLoopModelResult(sess *SessionState, allowedTools []string, toolName string, state *toolLoopState, result *builtin.Result, execErr error) string {
	modelResult := formatToolResultForModel(result, execErr)
	var eval types.RuleEvaluator
	var recoveryState *tool.CodeModeRecoveryState
	if c != nil {
		eval = c.evaluator
	}
	if state != nil {
		recoveryState = state.codeModeRecovery
	}
	if guidance := tool.CodeModeRecoveryGuidance(eval, sess.ToolRegistry, allowedTools, toolName, result, execErr, recoveryState); guidance != "" {
		if strings.TrimSpace(modelResult) == "" {
			modelResult = guidance
		} else {
			modelResult += "\n\n" + guidance
		}
		c.appendCodeModeRecoveryProgress(state, guidance)
	}
	return modelResult
}

func (c *Controller) dispatchToolLoopReadBatch(ctx context.Context, sess *SessionState, calls []model.ToolCall, allowedTools []string, state *toolLoopState) []agentloop.ToolOutcome {
	type readBatchSlot struct {
		tc          model.ToolCall
		metadata    tool.ToolMetadata
		observation tooloutcome.Observation
		params      map[string]any
		toolCtx     context.Context
		result      *builtin.Result
		execErr     error
		earlyMsg    string
		earlyErr    error
	}

	slots := make([]readBatchSlot, len(calls))
	runnable := 0
	for i, tc := range calls {
		c.appendToolCallProgress(state, tc)
		metadata := c.toolLoopMetadata(sess, tc.Function.Name)
		observation := tooloutcome.BeginWithMetadata(ctx, c.workDir, metadata)
		params, earlyMsg, earlyErr := prepareToolLoopInvocation(sess, tc, allowedTools)
		slots[i] = readBatchSlot{
			tc:          tc,
			metadata:    metadata,
			observation: observation,
			params:      params,
			earlyMsg:    earlyMsg,
			earlyErr:    earlyErr,
		}
		if earlyErr == nil {
			slots[i].toolCtx = c.withShellOutputStreaming(ctx, tc)
			runnable++
		}
	}

	if runnable > 0 {
		if c != nil && c.app != nil {
			c.app.StartProcessStatus(fmt.Sprintf("Running %d read tools in parallel · Ctrl+C to interrupt", runnable))
		}
		sem := make(chan struct{}, maxTUIConcurrentReadTools)
		var wg sync.WaitGroup
		for i := range slots {
			if slots[i].earlyErr != nil {
				continue
			}
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				res, err := sess.ToolRegistry.ExecuteWithContext(slots[idx].toolCtx, slots[idx].tc.Function.Name, slots[idx].params)
				slots[idx].result = res
				slots[idx].execErr = err
			}(i)
		}
		wg.Wait()
		if c != nil && c.app != nil {
			c.app.StopProcessStatus()
		}
	}

	outcomes := make([]agentloop.ToolOutcome, 0, len(slots))
	for i := range slots {
		slot := &slots[i]
		var modelResult string
		var res *builtin.Result
		var execErr error
		if slot.earlyErr != nil {
			c.appendToolResultProgress(state, slot.tc.Function.Name, nil, slot.earlyErr)
			modelResult = slot.earlyMsg
			execErr = slot.earlyErr
		} else {
			res = slot.result
			execErr = slot.execErr
			c.appendToolResultProgress(state, slot.tc.Function.Name, res, execErr)
			modelResult = c.formatToolLoopModelResult(sess, allowedTools, slot.tc.Function.Name, state, res, execErr)
		}
		outcome := finishToolLoopObservation(ctx, slot.tc.Function.Name, slot.metadata, slot.observation, modelResult, res, execErr)
		updateToolLoopCompletionDebt(state, outcome)
		outcomes = append(outcomes, outcome)
	}
	return outcomes
}

func hasOpaqueTUIReasoningDetails(details []model.ReasoningDetail) bool {
	for _, d := range details {
		if strings.EqualFold(strings.TrimSpace(d.Format), "openai-responses-v1") {
			return true
		}
		if strings.Contains(strings.ToLower(strings.TrimSpace(d.Type)), "encrypted") {
			return true
		}
		if d.Signature != nil && strings.TrimSpace(*d.Signature) != "" {
			return true
		}
	}
	return false
}

// stripStaleTUIChatReasoning drops reasoning payloads from assistant messages
// prior to the latest assistant turn when replaying interactive chat history.
// Anthropic, Google, and direct OpenAI Responses providers (plus any message
// carrying opaque/encrypted reasoning details) are left untouched because
// stripping them breaks replay requirements or destroys prompt KV-cache hits.
func stripStaleTUIChatReasoning(msgs []model.Message, providerID string) []model.Message {
	pid := strings.ToLower(strings.TrimSpace(providerID))
	if strings.Contains(pid, "anthropic") ||
		strings.Contains(pid, "google") ||
		strings.Contains(pid, "gemini") ||
		pid == "openai" ||
		strings.HasPrefix(pid, "openai/") {
		return msgs
	}
	lastAssistant := -1
	for i := range msgs {
		if msgs[i].Role == "assistant" {
			lastAssistant = i
		}
	}
	if lastAssistant <= 0 {
		return msgs
	}
	var out []model.Message
	for i := range msgs {
		if i == lastAssistant || msgs[i].Role != "assistant" {
			continue
		}
		if len(msgs[i].ToolCalls) == 0 && strings.TrimSpace(model.ExtractTextContentOrEmpty(msgs[i].Content)) == "" {
			continue
		}
		if msgs[i].Reasoning == "" && !msgs[i].ReasoningContent && len(msgs[i].ReasoningDetails) == 0 {
			continue
		}
		if hasOpaqueTUIReasoningDetails(msgs[i].ReasoningDetails) {
			continue
		}
		if out == nil {
			out = make([]model.Message, len(msgs))
			copy(out, msgs)
		}
		out[i].Reasoning = ""
		out[i].ReasoningContent = false
		out[i].ReasoningDetails = nil
	}
	if out == nil {
		return msgs
	}
	return out
}

func (c *Controller) toolLoopExecuteOne(ctx context.Context, sess *SessionState, tc model.ToolCall, index, total int, allowedTools []string, state *toolLoopState) (string, *builtin.Result, error) {
	c.appendToolCallProgress(state, tc)
	params, earlyMsg, earlyErr := prepareToolLoopInvocation(sess, tc, allowedTools)
	if earlyErr != nil {
		c.appendToolResultProgress(state, tc.Function.Name, nil, earlyErr)
		return earlyMsg, nil, earlyErr
	}

	toolCtx := c.withShellOutputStreaming(ctx, tc)

	if c != nil && c.app != nil {
		c.app.StartProcessStatus(fmt.Sprintf("Running %s (%d/%d) · Ctrl+C to interrupt", compactStatusText(tc.Function.Name, 36), index, total))
	}
	result, execErr := sess.ToolRegistry.ExecuteWithContext(toolCtx, tc.Function.Name, params)
	if c != nil && c.app != nil {
		c.app.StopProcessStatus()
	}
	c.appendToolResultProgress(state, tc.Function.Name, result, execErr)
	modelResult := c.formatToolLoopModelResult(sess, allowedTools, tc.Function.Name, state, result, execErr)
	return modelResult, result, execErr
}

func (c *Controller) rejectUnexpectedToolLoopCalls(ctx context.Context, state *toolLoopState, calls []model.ToolCall) []agentloop.ToolOutcome {
	outcomes := make([]agentloop.ToolOutcome, 0, len(calls))
	for _, tc := range calls {
		err := fmt.Errorf("tool schemas were not offered for this model request")
		if c != nil {
			c.appendToolCallProgress(state, tc)
			c.appendToolResultProgress(state, tc.Function.Name, nil, err)
		}
		outcomes = append(outcomes, agentloop.ToolOutcome{
			Content:     unexpectedToolLoopCallMessage(tc.Function.Name),
			Success:     false,
			EffectClass: "control",
		})
		if ctx.Err() != nil {
			return outcomes
		}
	}
	return outcomes
}

func unexpectedToolLoopCallMessage(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "tool"
	}
	return "Tool execution rejected: Buckley did not offer tool schemas for this model request, so no local tool was run for " + name + "."
}

// withShellOutputStreaming attaches a shell output sink for run_shell calls
// so a long-running command's stdout/stderr streams live into the
// inspector's activity Detail instead of only appearing once the command
// exits. The transcript keeps its compact single-line progress summary;
// only the inspector receives the incremental output. Non-shell tools get
// ctx unchanged.
func (c *Controller) withShellOutputStreaming(ctx context.Context, tc model.ToolCall) context.Context {
	if c == nil || c.telemetryBridge == nil || tc.Function.Name != "run_shell" || tc.ID == "" {
		return ctx
	}
	taskID := tc.ID
	return builtin.WithShellOutputSink(ctx, func(_ string, text string) {
		c.telemetryBridge.AppendActivityOutput(taskID, text)
	})
}

func (c *Controller) appendToolCallProgress(state *toolLoopState, tc model.ToolCall) {
	if c == nil || c.app == nil || state == nil {
		return
	}
	if !state.progress.started {
		state.progress.started = true
	}
	state.progress.reasoningOpen = false
	c.addToolProgress(state, toolCallProgressBlock(tc))
}

func (c *Controller) appendToolResultProgress(state *toolLoopState, name string, result *builtin.Result, execErr error) {
	if c == nil || c.app == nil || state == nil {
		return
	}
	if !state.progress.started {
		state.progress.started = true
	}
	c.addToolProgress(state, toolResultProgressSummary(name, result, execErr))
}

// appendCodeModeRecoveryProgress makes the governed recovery decision visible
// at the exact failed/low-yield operation, rather than hiding it only in the
// model-facing tool response. The same text is persisted to tool history by
// toolLoopExecuteOne for replay and resumed-session rendering.
func (c *Controller) appendCodeModeRecoveryProgress(state *toolLoopState, guidance string) {
	if c == nil || c.app == nil || state == nil {
		return
	}
	c.addToolProgress(state, codeModeRecoveryProgress(guidance))
}

func (c *Controller) addToolProgress(state *toolLoopState, content string) {
	if state.sessionID == "" {
		c.app.AddMessage(content, "tool")
		return
	}
	c.app.Post(AddMessageMsg{SessionID: state.sessionID, Epoch: c.app.presentationEpoch.Load(), Content: content, Source: "tool"})
}

func codeModeRecoveryProgress(guidance string) string {
	guidance = strings.TrimSpace(guidance)
	guidance = strings.TrimSpace(strings.TrimPrefix(guidance, "CODE MODE RECOVERY:"))
	if guidance == "" {
		return "⚡ Code mode recommended"
	}
	return "⚡ Code mode recommended\n\n" + compactMultilineText(guidance, 640)
}

func toolCallProgressBlock(tc model.ToolCall) string {
	return "→ " + toolCallProgressSummary(tc)
}

func toolCallProgressSummary(tc model.ToolCall) string {
	name := strings.TrimSpace(tc.Function.Name)
	if name == "" {
		name = "tool"
	}
	arguments := compactToolArguments(tc.Function.Arguments, 180)
	if arguments == "" || arguments == "{}" {
		return name
	}
	return name + " — " + arguments
}

func compactToolArguments(raw string, maxLen int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var params map[string]any
	if json.Unmarshal([]byte(raw), &params) == nil && len(params) > 0 {
		keys := make([]string, 0, len(params))
		for key := range params {
			if key != tool.ToolCallIDParam {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, "- "+key+": "+compactToolArgumentValue(params[key]))
		}
		raw = strings.Join(parts, "\n")
	}
	return compactMultilineText(raw, maxLen)
}

func compactToolArgumentValue(value any) string {
	if text, ok := value.(string); ok {
		text = strings.TrimSpace(text)
		text = strings.ReplaceAll(text, "\r\n", " ↵ ")
		text = strings.ReplaceAll(text, "\n", " ↵ ")
		return strings.Join(strings.Fields(text), " ")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "<unavailable>"
	}
	return string(encoded)
}

func compactMultilineText(text string, maxLen int) string {
	text = strings.TrimSpace(text)
	if maxLen <= 0 || len(text) <= maxLen {
		return text
	}
	if maxLen <= 3 {
		return text[:maxLen]
	}
	return strings.TrimSpace(text[:maxLen-3]) + "..."
}

func toolResultProgressSummary(name string, result *builtin.Result, execErr error) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "tool"
	}
	if execErr != nil {
		return "✗ " + name + " — " + compactStatusText(execErr.Error(), 200)
	}
	if result == nil {
		return "✗ " + name + " — no result returned"
	}
	if !result.Success {
		detail := strings.TrimSpace(result.Error)
		if stderr, ok := result.Data["stderr"].(string); ok && strings.TrimSpace(stderr) != "" {
			detail = strings.TrimSpace(detail + ": " + strings.TrimSpace(stderr))
		}
		if detail == "" {
			detail = "failed"
		}
		if parked, _ := result.Data["parked"].(bool); parked {
			return "⏸ " + name + " — " + compactStatusText(detail, 200)
		}
		return "✗ " + name + " — " + compactStatusText(detail, 200)
	}
	if display := strings.TrimSpace(toolDisplayMessage(name, result, nil)); display != "" {
		return "✓ " + name + " — " + compactStatusText(display, 200)
	}
	if yield := tool.ResultYieldForTool(name, result, nil); yield.Observed {
		return "✓ " + name + " — " + yield.Summary()
	}
	return "✓ " + name + " — completed"
}

func modelProcessStatus(modelID string, iteration, toolCount int, reasoning *model.ReasoningConfig) string {
	phase := "Thinking with " + compactStatusText(modelID, 44)
	if iteration > 0 {
		phase = "Thinking after tools with " + compactStatusText(modelID, 34)
	}
	var details []string
	details = append(details, fmt.Sprintf("round %d", iteration+1))
	if toolCount > 0 {
		details = append(details, fmt.Sprintf("%d tools", toolCount))
	}
	if reasoning != nil && strings.TrimSpace(reasoning.Effort) != "" {
		details = append(details, "reasoning "+strings.TrimSpace(reasoning.Effort))
	}
	details = append(details, "type to steer")
	if len(details) > 0 {
		phase += " - " + strings.Join(details, ", ")
	}
	return phase
}

func modelFinishReasonNotice(reason string) string {
	trimmed := strings.TrimSpace(reason)
	switch strings.ToLower(trimmed) {
	case "", "stop", "tool_calls":
		return ""
	case "length", "max_tokens", "max_output_tokens", "token_limit":
		return "Response stopped because the provider reported finish_reason=" + trimmed + ", which usually means the output token limit was reached. Ask Buckley to continue, reduce context, or raise the chat max_tokens setting."
	case "content_filter", "safety":
		return "Response stopped because the provider reported finish_reason=" + trimmed + "."
	case "loop_guard":
		return "Buckley's harness stopped further tool execution. This was not a provider finish reason."
	default:
		return fmt.Sprintf("Response stopped with provider finish_reason=%q.", trimmed)
	}
}

func readyStatusForFinishReason(reason string) string {
	if isTokenLimitFinishReason(reason) {
		return "Ready - output token limit reached"
	}
	return "Ready"
}

func shouldDisableToolsForPrompt(prompt string) bool {
	lower := strings.ToLower(strings.TrimSpace(prompt))
	if lower == "" {
		return false
	}
	normalized := strings.Trim(lower, " \t\r\n.!?")
	switch normalized {
	case "no tools", "without tools", "with no tools", "tools off", "tool-free":
		return true
	}
	if strings.Contains(lower, "tools off") {
		return true
	}

	toolFreePhrases := []string{
		"without tools",
		"with no tools",
		"no tools",
		"tool-free",
	}
	for _, phrase := range toolFreePhrases {
		if strings.Contains(lower, phrase) && containsToolFreeDirective(lower) {
			return true
		}
	}
	return false
}

func containsToolFreeDirective(prompt string) bool {
	directives := []string{
		"continue",
		"proceed",
		"answer",
		"respond",
		"synthesize",
		"summarize",
		"finish",
		"follow-up",
		"follow up",
		"this one",
	}
	for _, directive := range directives {
		if strings.Contains(prompt, directive) {
			return true
		}
	}
	return false
}

func (c *Controller) consumeDisableToolsNextTurn(sess *SessionState) bool {
	if c == nil || sess == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	disable := sess.DisableToolsNextTurn
	sess.DisableToolsNextTurn = false
	return disable
}

func isTokenLimitFinishReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "length", "max_tokens", "max_output_tokens", "token_limit":
		return true
	default:
		return false
	}
}

func compactStatusText(text string, maxLen int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return "model"
	}
	if maxLen <= 0 || len(text) <= maxLen {
		return text
	}
	if maxLen <= 3 {
		return text[:maxLen]
	}
	return text[:maxLen-3] + "..."
}

func parseToolParams(raw string) (map[string]any, error) {
	return tool.DecodeArguments(raw)
}

func formatToolResultForModel(result *builtin.Result, execErr error) string {
	if execErr != nil {
		return fmt.Sprintf("Error: %v", execErr)
	}
	if result == nil {
		return "No result"
	}
	encoded, err := tool.ToModelOutput(result)
	if err != nil {
		return fmt.Sprintf("{\"success\":%t}", result.Success)
	}
	return truncateModelToolOutput(encoded, defaultTUIToolModelMaxBytes)
}

func truncateModelToolOutput(content string, maxBytes int) string {
	if maxBytes <= 0 || len(content) <= maxBytes {
		return content
	}
	marker := fmt.Sprintf("\n\n... tool output truncated for chat context (%d bytes omitted). Ask for a narrower query/path or inspect a specific file range. ...\n\n", len(content)-maxBytes)
	if len(marker) >= maxBytes {
		return takePrefixBytes(marker, maxBytes)
	}
	available := maxBytes - len(marker)
	headBytes := available * 2 / 3
	tailBytes := available - headBytes
	return takePrefixBytes(content, headBytes) + marker + takeSuffixBytes(content, tailBytes)
}

func toolDisplayMessage(name string, result *builtin.Result, execErr error) string {
	if execErr != nil {
		return fmt.Sprintf("Error running %s: %v", name, execErr)
	}
	if result == nil {
		return ""
	}
	if !result.Success {
		if result.Error != "" {
			return fmt.Sprintf("Error: %s", result.Error)
		}
		return "Error"
	}
	if name == "activate_skill" {
		if msg, ok := result.Data["message"].(string); ok && msg != "" {
			return msg
		}
	}
	if msg, ok := result.DisplayData["message"].(string); ok && msg != "" {
		return msg
	}
	if summary, ok := result.DisplayData["summary"].(string); ok && summary != "" {
		return summary
	}
	return ""
}

func resolveToolCallName(registry *tool.Registry, name string, allowed []string) (string, bool) {
	name = strings.TrimSpace(name)
	if registry == nil || name == "" {
		return name, false
	}
	if _, ok := registry.Get(name); ok && tool.IsToolAllowed(name, allowed) {
		return name, true
	}
	for _, candidate := range registry.List() {
		if candidate == nil {
			continue
		}
		candidateName := candidate.Name()
		if strings.EqualFold(candidateName, name) && tool.IsToolAllowed(candidateName, allowed) {
			return candidateName, true
		}
	}
	return name, false
}
