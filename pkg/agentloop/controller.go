package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"net"
	"reflect"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/agentloop/lifecycle"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/durability/modelstep"
	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/runledger"
	"m31labs.dev/buckley/pkg/types"
)

// Lifecycle aliases keep the controller API ergonomic while the contract
// itself lives in a neutral subpackage so telemetry can consume it without an
// import cycle through pkg/model.
type LifecycleEvent = lifecycle.Event
type LifecycleEventType = lifecycle.EventType
type LifecycleObserver = lifecycle.Observer

const (
	LifecycleTurnStart     = lifecycle.TurnStart
	LifecycleAttemptStart  = lifecycle.AttemptStart
	LifecycleAttemptEnd    = lifecycle.AttemptEnd
	LifecycleStepStart     = lifecycle.StepStart
	LifecycleModelRequest  = lifecycle.ModelRequest
	LifecycleModelResponse = lifecycle.ModelResponse
	LifecycleModelError    = lifecycle.ModelError
	LifecycleToolCall      = lifecycle.ToolCall
	LifecycleToolStart     = lifecycle.ToolStart
	LifecycleToolResult    = lifecycle.ToolResult
	LifecycleToolError     = lifecycle.ToolError
	LifecycleTurnStopping  = lifecycle.TurnStopping
	LifecycleTurnEnd       = lifecycle.TurnEnd
)

// Controller is the shared turn engine (G6): one type that owns a full
// model-and-tool turn loop so callers stop hand-rolling the same seven
// responsibilities (build request, project, call model, backfill tool-call
// IDs, dispatch tools, append history, accumulate usage) with a guard on
// top. It is a thin orchestration layer over pieces callers already own
// (their conversation store, their tool registry, their model client); it
// does not replace pkg/agentloop's Governor, it consults one every round.
//
// Two steps are Controller-owned and identical for every caller: request
// projection (ProjectForContinuation) and tool-call ID backfill
// (BackfillToolCallIDs). Three steps are pluggable hooks because callers
// genuinely differ in how they store history and dispatch tools:
// RequestBuilder, ToolDispatcher, HistorySink.
type Controller struct {
	interventionRetried bool
	advised             bool
	failedBatches       int
	cfg                 ControllerConfig
	runMu               sync.Mutex
	totals              controllerTotals
	// interruptedToolRoundErr latches a tool-round interruption after at least
	// one model-requested tool outcome may be incomplete or observer handling
	// failed. It prevents a same-controller continuation from asking the model
	// for a new answer while unresolved effects still require reconciliation.
	interruptedToolRoundErr error
	interruptedToolRound    Termination
	// lifecycleSeq is protected by runMu because Controller serializes all
	// Run continuations. It gives live consumers a stable order even when a
	// surface calls Run again for a nudge or capability retry.
	lifecycleSeq uint64
	// lifecycleTurnStarted/completed and runAttempts are protected by runMu.
	// A caller-managed logical turn (ACP) can span several Run attempts while
	// retaining one TurnID and exactly one turn/start + turn/end pair.
	lifecycleTurnStarted   bool
	lifecycleTurnCompleted bool
	runAttempts            int
	// reasoningRelief lowers reasoning effort after a reply spent its output
	// allowance thinking, so the retry has room left for an answer.
	reasoningRelief        bool
	graceVerificationRound bool
}

// controllerTotals is the turn-lifetime accounting owned by one Controller.
// ACP may call Run repeatedly for nudges or capability recovery; those calls
// are continuations of the same turn and must not reset all-in limits.
type controllerTotals struct {
	usage                    model.Usage
	costUSD                  float64
	modelRequests            int
	toolCalls                int
	modelExecutions          []model.ExecutionIdentity
	progress                 ProgressSnapshot
	startedAt                time.Time
	completionRepairAttempts int
	continuations            int
	noChangeContinuations    int
	// verificationContinuations counts continuations rejected for missing or
	// failed post-change verification.
	verificationContinuations int
	// noCheckConfirmations counts the times the model was asked whether its
	// work is finished because the workspace has no check at all.
	noCheckConfirmations int
	graceModelRequests   int
	autoVerificationRan  bool
}

// RequestBuilder returns the base chat request for one round. Its Messages
// field must carry the full, unprojected working transcript (the caller's
// own conversation store or message slice); Controller replaces Messages
// with the projected result before calling the model. round is the 1-based
// round number the Governor assigned this call (see Governor.Rounds).
type RequestBuilder func(ctx context.Context, round int) (model.ChatRequest, error)

// ModelCaller performs one model turn against an already-projected request.
// A caller may return a non-nil response alongside an error when the provider
// emitted billable material before failing; Controller persists/accounts that
// partial response and refuses to treat it as a fresh retry. useContinuation
// reports whether Controller resolved a provider continuation window for this
// round (see ControllerConfig.Continuation); implementations that do not use
// continuation can ignore it.
type ModelCaller interface {
	Call(ctx context.Context, req model.ChatRequest, useContinuation bool) (*model.ChatResponse, error)
}

// ModelCallerFunc adapts a function to ModelCaller.
type ModelCallerFunc func(ctx context.Context, req model.ChatRequest, useContinuation bool) (*model.ChatResponse, error)

// Call implements ModelCaller.
func (f ModelCallerFunc) Call(ctx context.Context, req model.ChatRequest, useContinuation bool) (*model.ChatResponse, error) {
	return f(ctx, req, useContinuation)
}

// ModelDispatchCall carries the exact durable step identity immediately
// adjacent to the provider invocation. Request remains the provider-facing
// payload; StepID is Buckley's stable execution identity.
type ModelDispatchCall struct {
	Request         model.ChatRequest
	UseContinuation bool
	RunID           string
	TaskID          string
	TurnID          string
	StepID          string
	Kind            string
	Round           int
	StreamSink      StreamSink
}

// ContextualModelCaller is an additive extension used by adapters that must
// fence provider effects against a durable execution lease.
type ContextualModelCaller interface {
	ModelCaller
	CallWithContext(context.Context, ModelDispatchCall) (*model.ChatResponse, error)
}

type ContextualModelCallerFunc func(context.Context, ModelDispatchCall) (*model.ChatResponse, error)

func (f ContextualModelCallerFunc) Call(ctx context.Context, req model.ChatRequest, useContinuation bool) (*model.ChatResponse, error) {
	return f(ctx, ModelDispatchCall{Request: req, UseContinuation: useContinuation})
}

func (f ContextualModelCallerFunc) CallWithContext(ctx context.Context, call ModelDispatchCall) (*model.ChatResponse, error) {
	return f(ctx, call)
}

// ResponseToolOfferModelCaller is an additive ModelCaller extension for
// callers that can retry a provider request with a different tool-offer
// shape. ToolsOffered reports the exact request that produced Response, not
// the Controller request that initiated the logical call. Controller uses it
// as the effect-boundary fuse before accepting structured tool calls.
//
// Callers that invoke the provider exactly once with the supplied request do
// not need this extension: Controller derives the offer state from that
// request. A caller that internally changes Tools or ToolChoice before a
// successful retry must implement this interface.
type ResponseToolOfferModelCaller interface {
	ModelCaller
	CallWithResponseToolOffer(context.Context, ModelDispatchCall) (*model.ChatResponse, bool, error)
}

// ResponseToolOfferModelCallerFunc adapts an offer-aware model caller while
// retaining ModelCaller compatibility for direct callers.
type ResponseToolOfferModelCallerFunc func(context.Context, ModelDispatchCall) (*model.ChatResponse, bool, error)

func (f ResponseToolOfferModelCallerFunc) Call(ctx context.Context, req model.ChatRequest, useContinuation bool) (*model.ChatResponse, error) {
	response, _, err := f(ctx, ModelDispatchCall{Request: req, UseContinuation: useContinuation})
	return response, err
}

func (f ResponseToolOfferModelCallerFunc) CallWithResponseToolOffer(ctx context.Context, call ModelDispatchCall) (*model.ChatResponse, bool, error) {
	return f(ctx, call)
}

// ToolOutcome is one dispatched tool call's result, already formatted as the
// content a tool-role model.Message carries back to the model. Approval,
// posture/permission gating (parked decisions pass straight through as a
// normal, non-error outcome), audit logging, and danger checks are the
// ToolDispatcher's responsibility; Controller treats every outcome as
// opaque content plus a success flag for the Governor.
type ToolOutcome struct {
	Content string
	Success bool
	// Error and Stderr are bounded diagnostic projections for failed-event
	// telemetry. Content remains the model-facing result and the evidence store
	// retains the complete body.
	Error  string
	Stderr string
	// EffectClass is an optional caller-provided effect classification such
	// as readonly, modifying, destructive, or control. It is recorded with
	// the durable step event so a future retry policy can be conservative.
	EffectClass string
	// StateObserved reports that the dispatcher applied a workspace-state
	// observation policy around this call. StateChanged is the resulting
	// verdict. These are deliberately separate from EffectClass: permissions
	// describe what a tool may do, while progress describes what it did.
	StateObserved bool
	StateChanged  bool
	// StateFingerprint binds verification to the observed post-tool state.
	StateFingerprint       string
	StateObservationFailed bool
	StateObservationError  string
	// VerificationObserved reports that this outcome is a verification/check
	// result. VerificationPassed is the typed pass/fail result.
	VerificationObserved bool
	VerificationPassed   bool
	// VerificationUnavailable reports that a verification tool could not run
	// its check: the call was refused before launch, or the workspace has
	// nothing for it to run. Such an outcome holds no pass or fail evidence,
	// so it is never VerificationObserved and never replaces the last
	// verification result. The reason is a short plain sentence.
	VerificationUnavailable       bool
	VerificationUnavailableReason string
	// EvidenceID optionally links this outcome to a durable evidence object.
	// Verification passes that clear completion debt should provide one.
	EvidenceID string `json:"-"`
	// YieldObserved reports whether the adapter can state an exact result
	// count. A true zero is a successful empty query, not an error.
	YieldObserved bool
	YieldCount    int
	YieldUnit     string
}

// ToolDispatcher executes one round's tool calls, in the same order the
// model requested them, and returns one ToolOutcome per call. IDs are
// already backfilled (see BackfillToolCallIDs) by the time Controller calls
// Dispatch. A non-nil error aborts the turn immediately (for example,
// context cancellation while a caller waits on an approval). When Dispatch
// returns a prefix of outcomes with that error, Controller durably records the
// prefix before failing only the unresolved suffix; a later retry can replay
// completed prefix calls instead of executing their effects again.
type ToolDispatcher interface {
	Dispatch(ctx context.Context, calls []model.ToolCall) ([]ToolOutcome, error)
}

// ToolDispatcherFunc adapts a function to ToolDispatcher.
type ToolDispatcherFunc func(ctx context.Context, calls []model.ToolCall) ([]ToolOutcome, error)

// Dispatch implements ToolDispatcher.
func (f ToolDispatcherFunc) Dispatch(ctx context.Context, calls []model.ToolCall) ([]ToolOutcome, error) {
	return f(ctx, calls)
}

// ToolDispatchCall carries the durable identity for one model-requested tool
// call. Call remains the provider-facing value (including its provider tool
// call ID); the other fields are Buckley's execution identity and must not be
// substituted into the model transcript.
//
// ApprovalID is empty when the controller does not have a complete durable
// identity. Dispatchers must fall back to Call.ID in that case so legacy
// callers retain their existing approval behavior.
type ToolDispatchCall struct {
	Call               model.ToolCall
	ProviderToolCallID string
	ApprovalID         string
	RunID              string
	TaskID             string
	TurnID             string
	StepID             string
	Round              int
	ToolIndex          int
}

// ContextualToolDispatcher is an additive extension to ToolDispatcher. The
// controller uses it when a dispatcher opts into durable tool-call identity;
// ordinary ToolDispatcher implementations continue to receive model.ToolCall
// values exactly as before.
type ContextualToolDispatcher interface {
	ToolDispatcher
	DispatchWithContext(ctx context.Context, calls []ToolDispatchCall) ([]ToolOutcome, error)
}

// ContextualToolDispatcherFunc adapts a contextual dispatch function while
// retaining the legacy ToolDispatcher method for callers that invoke it
// directly.
type ContextualToolDispatcherFunc func(context.Context, []ToolDispatchCall) ([]ToolOutcome, error)

func (f ContextualToolDispatcherFunc) Dispatch(ctx context.Context, calls []model.ToolCall) ([]ToolOutcome, error) {
	contextual := make([]ToolDispatchCall, len(calls))
	for index, call := range calls {
		contextual[index] = ToolDispatchCall{
			Call:               call,
			ProviderToolCallID: call.ID,
		}
	}
	return f(ctx, contextual)
}

func (f ContextualToolDispatcherFunc) DispatchWithContext(ctx context.Context, calls []ToolDispatchCall) ([]ToolOutcome, error) {
	return f(ctx, calls)
}

// ToolOutcomeObserver observes a resolved tool outcome after it has either
// been dispatched or loaded from durable evidence. Observers must keep
// replay handling side-effect free; replayed is true when the dispatcher was
// intentionally skipped and the observer is only rehydrating local state.
type ToolOutcomeObserver func(ctx context.Context, call model.ToolCall, outcome ToolOutcome, replayed bool) error

// HistorySink observes every message Controller appends to the working
// transcript: the assistant turn (with or without tool calls) and each tool
// result. Controller does not retain conversation state itself; a nil
// HistorySink is valid when a caller only needs Result.Message from a
// single-shot call.
type HistorySink interface {
	Append(msg model.Message)
}

// HistorySinkFunc adapts a function to HistorySink.
type HistorySinkFunc func(msg model.Message)

// Append implements HistorySink.
func (f HistorySinkFunc) Append(msg model.Message) { f(msg) }

// Finish reasons Controller can report on Result when a turn ends without a
// plain-text completion. The empty string means the turn ended normally
// (the model returned content with no further tool calls).
const (
	// FinishReasonLoopGuard means the Governor stopped the turn (a round
	// or tool-call ceiling, an exact/outcome repeat, or a short cycle).
	// Result.GuardDecision carries the underlying Decision.
	FinishReasonLoopGuard = "loop_guard"
	FinishReasonStop      = "stop"
	// FinishReasonStepCap means ControllerConfig.StepCap (a persona-derived
	// iteration budget) stopped the turn before the Governor's own ceiling
	// would have.
	FinishReasonStepCap = "step_cap"
	// FinishReasonEmptyChoices means the model returned a response with no
	// choices.
	FinishReasonEmptyChoices = "empty_choices"
	// FinishReasonInvalidCompletion means the provider returned a no-tool
	// candidate that was empty, unreadable, or explicitly truncated.
	FinishReasonInvalidCompletion = "invalid_completion"
	// FinishReasonModelError means the provider failed after returning a
	// response fragment. The fragment is preserved as an incomplete result;
	// callers must not retry the logical step blindly.
	FinishReasonModelError = "model_error"

	partialDispatchJournalTimeout = 5 * time.Second
	// fallbackCostBoundedOutputTokens is used only when neither the caller nor
	// the model catalog supplies an output/context ceiling. Making the fallback
	// explicit prevents an unpriceable provider default from defeating a child
	// budget; 8K matches Buckley's existing review-agent completion allowance.
	fallbackCostBoundedOutputTokens = 8192
	// Provider framing is not present in ChatRequest's JSON. The byte-based
	// input bound below adds a fixed and per-item reserve for role separators,
	// tool wrappers, and provider control tokens. Catalog context can constrain
	// projection/output planning but never lowers this pricing bound.
	conservativeProviderFramingTokens        = 256
	conservativeProviderFramingTokensPerItem = 16
)

// CompletionStatus distinguishes a real terminal answer from a turn that
// stopped with useful evidence but could not synthesize it into an answer.
// Callers that launch child processes must never project incomplete as
// completed merely because the process itself exited cleanly.
type CompletionStatus string

const (
	CompletionConclusive CompletionStatus = "conclusive"
	CompletionIncomplete CompletionStatus = "incomplete"
)

// Termination describes the harness intervention behind an abnormal stop.
// It remains populated after successful finalization so observability can
// distinguish an ordinary model answer from an evidence-preserving recovery.
type Termination struct {
	Kind                        string
	Code                        string
	Reason                      string
	FinalizationAttempted       bool
	FinalizationError           string
	ProviderError               string
	finalizationBudgetExhausted bool
}

// StopReason exposes harness-generated detail without disclosing provider
// errors or rejected output carried by other termination reasons.
func (t Termination) StopReason() string {
	switch t.Kind {
	case "exact_repeat", "outcome_repeat", "action_cycle", "read_only_budget", "round_limit", "tool_call_limit", "step_cap", "model_request_limit", "emergency_fuse",
		TerminationCompletedUnverified, TerminationVerificationStalled:
		if t.Reason != "" {
			return t.Kind + ": " + t.Reason
		}
	}
	return t.Kind
}

// IncompleteTurnError reports that Buckley preserved the turn's evidence but
// could not produce a conclusive terminal answer from it.
type IncompleteTurnError struct {
	FinishReason      string
	StopReason        string
	Code              string
	Reason            string
	FinalizationError string
	ProviderError     string
}

func (e *IncompleteTurnError) Error() string {
	if e == nil {
		return "agentloop: turn is incomplete"
	}
	reason := strings.TrimSpace(e.Reason)
	if reason == "" {
		reason = "the turn stopped before a conclusive answer was produced"
	}
	message := "agentloop: incomplete turn: " + strings.TrimSuffix(reason, ".")
	if detail := strings.TrimSpace(e.FinalizationError); detail != "" {
		message += "; final synthesis failed: " + detail
	}
	if detail := strings.TrimSpace(e.ProviderError); detail != "" {
		message += "; provider error: " + detail
	}
	return message
}

// costCeilingError marks a request or response that cannot be admitted under
// an explicit all-in cost ceiling. It stays private: callers receive the
// stable IncompleteTurnError contract, while Controller uses this type to
// distinguish an intentional budget stop from provider and persistence errors.
type costCeilingError struct {
	synthesis bool
	reason    string
}

func (e *costCeilingError) Error() string {
	if e == nil || strings.TrimSpace(e.reason) == "" {
		return "explicit child cost ceiling cannot admit another model request"
	}
	return e.reason
}

// Result is the outcome of one Controller.Run call.
type Result struct {
	// Message is the final assistant response when the turn ended
	// normally (FinishReason == ""). Its zero value otherwise.
	Message model.Message
	// Usage accumulates every round's reported token usage (model.AddUsage).
	Usage model.Usage
	// CostUSD accumulates the priced usage for every model request when the
	// caller supplies ControllerConfig.CostForUsage.
	CostUSD float64
	// Rounds is the number of model rounds executed (Governor.Rounds).
	Rounds int
	// ToolCalls is the number of confirmed tool outcomes observed across every
	// round, including durable replay. Tool requests whose external outcome is
	// still ambiguous are represented by the step journal and do not inflate
	// this counter.
	ToolCalls int
	// ModelRequests counts every provider request attempted by the controller,
	// including a reserved final synthesis request.
	ModelRequests int
	// FinishReason is "" on a normal completion, or one of the
	// FinishReason* constants describing why the turn stopped early.
	FinishReason string
	// GuardDecision is populated when FinishReason == FinishReasonLoopGuard.
	GuardDecision Decision
	// Content is a caller-facing message describing an abnormal stop
	// (loop guard or step cap). Empty on a normal completion or an empty
	// model response, since callers already differ on how to surface those.
	Content string
	// Partial is true when the provider returned usable material but the
	// logical request failed before producing a conclusive turn. Message and
	// Content then contain the preserved fragment; it must not be treated as a
	// successful assistant answer or retried as a fresh provider call.
	Partial bool
	// Progress is the shared, provider-neutral operation projection for this
	// run. It remains available even when the turn stops before a final model
	// response so callers can report truthful partial work.
	Progress ProgressSnapshot
	// CompletionStatus is conclusive only when Message contains a terminal
	// assistant answer. A guard/cap stop is incomplete unless the shared
	// no-tools finalization pass succeeds.
	CompletionStatus CompletionStatus
	// Termination records why the harness stopped and whether its reserved
	// no-tools finalization request succeeded.
	Termination Termination
	// ModelExecutions records observed model-response identities in call order.
	// Missing entries mean identity evidence was unavailable; Buckley never
	// infers these values from the request alone.
	ModelExecutions []model.ExecutionIdentity
}

// RequireConclusive converts Result's explicit completion projection into an
// error suitable for process and run-lifecycle adapters.
func (r *Result) RequireConclusive() error {
	if r != nil && r.CompletionStatus == CompletionConclusive {
		return nil
	}
	if r == nil {
		return &IncompleteTurnError{Reason: "the controller returned no result"}
	}
	return &IncompleteTurnError{
		FinishReason:      r.FinishReason,
		StopReason:        r.Termination.StopReason(),
		Code:              r.Termination.Code,
		Reason:            r.Termination.Reason,
		FinalizationError: r.Termination.FinalizationError,
		ProviderError:     r.Termination.ProviderError,
	}
}

// DurableStepJournal is the complete step-state port required by a durable
// Controller. Its static shape prevents a partially capable journal from
// reaching an external-effect boundary and failing only at runtime.
type DurableStepJournal interface {
	runledger.FencedStepJournal
}

// ControllerConfig wires one Controller instance.
type ControllerConfig struct {
	Intervention *ToolIntervention
	Advisor      TurnAdvisor
	Watchdog     *LoopWatchdog
	FoldContext  func(ctx context.Context, reason string) error
	// OnStop reports the original intervention before final synthesis starts.
	OnStop func(Termination)
	// Governor is consulted at the start of every round (BeginRound) and
	// after every dispatched tool call (Observe). Optional; when nil,
	// Controller uses New(DefaultConfig()).
	Governor *Governor

	// StepCap overrides the round ceiling when positive: a persona-derived
	// iteration budget (persona.Persona.StepCap) layered on top of the
	// Governor's own MaxRounds. Zero means no override.
	StepCap int

	// FinalizeOnStop reserves one final model request after a guard or step cap.
	// The request carries the completed tool transcript with tools disabled, so
	// evidence can be synthesized without permitting more actions. Surfaces
	// that map a turn to a process/run lifecycle should enable this.
	FinalizeOnStop bool

	// AllowParallelToolBatch lets the harness dispatch a round's tool calls
	// as one parallel batch even when the wire request did not set
	// ParallelToolCalls. It never mutates req.ParallelToolCalls: wire
	// semantics stay untouched, only internal dispatch width changes.
	AllowParallelToolBatch bool

	// FinalizationInstruction retains a caller-owned output contract when
	// the final request no longer carries tool schemas. It grants no tool access.
	FinalizationInstruction string

	// MaxCostUSD is an explicit all-in, client-side per-turn admission ceiling.
	// Zero leaves spend unbounded. CostForUsage is required when MaxCostUSD is
	// positive. Before a real provider dispatch, Controller prices a conservative
	// request-admission input bound plus its maximum output allowance and clamps
	// that allowance to the affordable remainder. This is not provider payment
	// authorization: upstream invoice and accounting details observed after
	// dispatch can differ. Completed durable steps are replayed without another
	// reservation. When a provider omits usage for a completed response, the
	// controller charges the full admitted reservation instead of rejecting the
	// response or pricing a non-authoritative local token estimate.
	// A provider response whose reported usage still crosses the ceiling is
	// rejected before its content or tool calls can be accepted.
	MaxCostUSD   float64
	CostForUsage func(model.Usage) (float64, error)
	// NormalizeCostBoundedRequest lets the model adapter map Controller's
	// portable completion allowance onto the provider's actual wire field and
	// reject providers that cannot enforce it. Nil preserves the portable
	// ChatRequest field selected by applyRequestOutputAllowance; callers that
	// route to an adapter with different semantics should supply this hook.
	NormalizeCostBoundedRequest func(model.ChatRequest) (model.ChatRequest, error)
	// TokenBudget can be shared by several transient controllers in one run.
	TokenBudget *TokenBudget
	// RequestBudget optionally shares one all-in model-request allowance
	// across several transient controllers in one run. Nil is unlimited.
	RequestBudget *RequestBudget
	// MaxModelRequests is an explicit all-in request ceiling. Unlike the
	// Governor's action-round fuse, it includes the reserved final synthesis.
	// Zero leaves request count unbounded.
	MaxModelRequests int

	// BuildRequest is required.
	BuildRequest RequestBuilder
	// CallModel is required.
	CallModel ModelCaller
	// DispatchTools is required whenever the model can return tool calls;
	// Controller errors lazily if a turn needs it and it is unset.
	DispatchTools ToolDispatcher
	// ObserveToolOutcome can rehydrate caller-owned in-memory state for a
	// replayed result without re-executing the tool. It is called for every
	// resolved outcome after durable evidence is available.
	ObserveToolOutcome ToolOutcomeObserver
	// History is optional.
	History HistorySink
	// StreamSink optionally receives incremental content, reasoning, and
	// tool-call deltas while each model round executes. When CallModel
	// implements StreamingModelCaller, Controller streams live through
	// CallStream; otherwise completed text/reasoning is emitted once per round.
	StreamSink StreamSink
	// OnModelRetry observes a bounded, redacted recovery notice. It must not retry the turn.
	OnModelRetry func(string)

	// ContextWindow resolves the model's context length for projection.
	// Optional; nil or a non-positive result falls back to the byte-budget
	// path in conversation.ProjectModelMessagesForRequestPinned.
	ContextWindow func(modelID string) int

	// Continuation, ContinuationEligible, and ProviderID together enable
	// continuation-aware projection (decision 0001): when set, Controller
	// restores the coordinator, pins the represented prefix during
	// projection, and applies the epoch rule (reset and recompile) if the
	// pinned projection still overflows its budget. All three are
	// optional; Continuation nil disables continuation entirely.
	Continuation         *model.ContinuationCoordinator
	ContinuationEligible func(modelID string) bool
	ProviderID           func(modelID string) string

	// Progress, when set, is consulted at the end of every tool round
	// (section 20, shadow-first rollout): the decision and its policy
	// trace are recorded to the RunLedger as a controller.decision event.
	// The engine enforces only stop_safety, and only in dynamic mode;
	// richer routing (verify, replan, park) is the goal loop's job, so a
	// shadow controller can never change engine behavior.
	Progress *ProgressController
	// CompletionContract, when set, validates whether a terminal assistant
	// answer is a usable result based on typed progress evidence rather than
	// provider names, prompt text, or final prose.
	CompletionContract *CompletionContract

	// StopOnUnavailableVerification stops after the configured unavailable
	// verification streak when a changed workspace remains unverified.
	StopOnUnavailableVerification bool

	// RunLedger, when set, receives one event per model request
	// (started/completed/failed), one per tool-dispatch batch, and one per
	// controller stop decision. RunID and SessionID identify the events;
	// TaskID is optional. Recording is best-effort: a ledger write failure
	// never fails the turn.
	RunLedger runledger.Store
	// Evidence, when set, captures exact model requests/responses and tool
	// inputs/results. Evidence failures fail the turn because a replayable
	// step must not be acknowledged without its result.
	Evidence evidence.Store
	// StepJournal, when set, records stable logical steps and reuses completed
	// outputs instead of executing them again after a restart. Its composite
	// type statically requires guarded transitions, dispatch marking, and claim
	// fencing; nil explicitly selects non-durable controller execution.
	StepJournal DurableStepJournal
	// LifecycleObserver receives a redacted live projection of controller
	// transitions. It is observe-only and best-effort; exact request/response
	// bodies remain in Evidence and durable RunLedger records.
	LifecycleObserver LifecycleObserver
	// DeferLifecycleTurnEnd makes each Run emit attempt boundaries while the
	// caller owns the logical turn boundary. Such callers must invoke
	// CompleteLifecycleTurn exactly once after accepting or rejecting the
	// overall turn. ACP uses this for nudge/continuation Run calls.
	DeferLifecycleTurnEnd bool
	RunID                 string
	SessionID             string
	TaskID                string
	// TurnID is stable across retries of one goal-loop turn. It changes when
	// the goal loop advances to a new checkpoint generation.
	TurnID string
}

// NewController constructs a Controller. BuildRequest and CallModel are
// required.
func NewController(cfg ControllerConfig) (*Controller, error) {
	if cfg.BuildRequest == nil {
		return nil, fmt.Errorf("agentloop: BuildRequest is required")
	}
	if cfg.CallModel == nil {
		return nil, fmt.Errorf("agentloop: CallModel is required")
	}
	if cfg.MaxCostUSD < 0 || math.IsNaN(cfg.MaxCostUSD) || math.IsInf(cfg.MaxCostUSD, 0) {
		return nil, fmt.Errorf("agentloop: MaxCostUSD must be finite and non-negative")
	}
	if cfg.MaxModelRequests < 0 {
		return nil, fmt.Errorf("agentloop: MaxModelRequests must not be negative")
	}
	if cfg.MaxCostUSD > 0 && cfg.CostForUsage == nil {
		return nil, fmt.Errorf("agentloop: CostForUsage is required when MaxCostUSD is set")
	}
	if cfg.Governor == nil {
		cfg.Governor = New(DefaultConfig())
	}
	return &Controller{cfg: cfg}, nil
}

// Run executes the turn loop to completion: it builds and projects a
// request, calls the model, backfills tool-call IDs, dispatches any tool
// calls, appends history, accumulates usage, and consults the Governor,
// once per round, until the model returns a response with no tool calls, an
// empty response, a fatal error, or the Governor/step cap stops the loop.
func (c *Controller) Run(ctx context.Context) (result *Result, runErr error) {
	if c == nil {
		return nil, fmt.Errorf("agentloop: nil controller")
	}
	// Governor and the cumulative counters below form one turn state machine.
	// Serialize Run calls so a nudge cannot race another continuation and admit
	// both against the same unspent remainder.
	c.runMu.Lock()
	defer c.runMu.Unlock()
	if c.cfg.DeferLifecycleTurnEnd && c.lifecycleTurnCompleted {
		return nil, fmt.Errorf("agentloop: logical turn is already complete")
	}
	if c.totals.startedAt.IsZero() {
		c.totals.startedAt = time.Now()
	}
	runAttempt := 0
	continuation := false
	if c.cfg.DeferLifecycleTurnEnd {
		c.runAttempts++
		runAttempt = c.runAttempts
		continuation = runAttempt > 1
	}
	if !c.cfg.DeferLifecycleTurnEnd {
		c.emitLifecycle(LifecycleEvent{
			Type:      LifecycleTurnStart,
			Timestamp: time.Now().UTC(),
			Status:    string(CompletionIncomplete),
		})
	} else if !c.lifecycleTurnStarted {
		c.emitLifecycle(LifecycleEvent{
			Type:         LifecycleTurnStart,
			Timestamp:    time.Now().UTC(),
			Status:       string(CompletionIncomplete),
			RunAttempt:   runAttempt,
			Continuation: continuation,
		})
		c.lifecycleTurnStarted = true
	}
	if c.cfg.DeferLifecycleTurnEnd {
		c.emitLifecycle(LifecycleEvent{
			Type:         LifecycleAttemptStart,
			Timestamp:    time.Now().UTC(),
			Status:       string(CompletionIncomplete),
			RunAttempt:   runAttempt,
			Continuation: continuation,
		})
	}
	result = &Result{
		Usage:            cloneControllerUsage(c.totals.usage),
		CostUSD:          c.totals.costUSD,
		Rounds:           c.cfg.Governor.Rounds(),
		ToolCalls:        c.totals.toolCalls,
		ModelRequests:    c.totals.modelRequests,
		ModelExecutions:  modelExecutionIdentitiesForResult(c.totals.modelExecutions),
		Progress:         c.totals.progress,
		CompletionStatus: CompletionIncomplete,
	}
	started := c.totals.startedAt
	progress := progressTracker{snapshot: c.totals.progress, captureBudgetEvidence: c.cfg.MaxCostUSD > 0}
	contract, contractEnabled := c.completionContract()
	defer func() {
		if result.Termination.Kind != "" && !result.Termination.FinalizationAttempted && c.cfg.OnStop != nil {
			c.cfg.OnStop(result.Termination)
		}
		result.Progress = progress.Snapshot()
		if result.CompletionStatus == CompletionIncomplete && !result.Partial && (result.Termination.Kind == "cost_limit" || result.Termination.finalizationBudgetExhausted) {
			result.appendBudgetProgress()
		}
		c.totals.usage = cloneControllerUsage(result.Usage)
		c.totals.costUSD = result.CostUSD
		c.totals.modelRequests = result.ModelRequests
		c.totals.toolCalls = result.ToolCalls
		c.totals.modelExecutions = cloneModelExecutionIdentities(result.ModelExecutions)
		c.totals.progress = result.Progress
		end := LifecycleEvent{
			Type:         LifecycleTurnEnd,
			Timestamp:    time.Now().UTC(),
			Status:       string(result.CompletionStatus),
			FinishReason: result.FinishReason,
			StopReason:   result.Termination.Kind,
			Error:        lifecycleErrorProjection(result, runErr),
		}
		if c.cfg.DeferLifecycleTurnEnd {
			end.Type = LifecycleAttemptEnd
			end.RunAttempt = runAttempt
			end.Continuation = continuation
		}
		c.emitLifecycle(end)
	}()
	if c.interruptedToolRoundErr != nil {
		result.FinishReason = IncompleteToolRoundInterrupted
		result.CompletionStatus = CompletionIncomplete
		result.Termination = c.interruptedToolRound
		return result, c.interruptedToolRoundErr
	}

	emptyTerminalRetries := 0
	transportTerminalRetries := 0
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}

		govDecision := c.cfg.Governor.BeginRound()
		result.Rounds = c.cfg.Governor.Rounds()
		if c.cfg.StepCap > 0 && result.Rounds > c.cfg.StepCap {
			result.FinishReason = FinishReasonStepCap
			result.Content = fmt.Sprintf("Buckley stopped after the %d-step persona limit.", c.cfg.StepCap)
			result.Termination = Termination{Kind: "step_cap", Reason: result.Content}
			c.recordDecision(ctx, "step_cap", result.Content)
			if err := c.maybeRunAutoVerification(ctx, result, result.Rounds, &progress); err != nil {
				return result, err
			}
			return c.finalizeStoppedTurn(ctx, result, result.Rounds)
		}
		if govDecision.Stop {
			result.FinishReason = FinishReasonLoopGuard
			result.GuardDecision = govDecision
			result.Content = GuardStopMessage(govDecision.Reason)
			result.Termination = Termination{Kind: govDecision.Kind, Reason: govDecision.Reason}
			c.recordDecision(ctx, govDecision.Kind, govDecision.Reason)
			if err := c.maybeRunAutoVerification(ctx, result, result.Rounds, &progress); err != nil {
				return result, err
			}
			if contractEnabled && contract.PromoteVerifiedStop && contract.evaluate(result.Progress) == nil {
				return c.finalizeVerifiedStop(ctx, result, result.Rounds)
			}
			return c.finalizeStoppedTurn(ctx, result, result.Rounds)
		}
		if c.cfg.FinalizeOnStop && c.effectiveMaxModelRequests() > 0 && c.cfg.Governor.ToolCalls() > 0 && result.ModelRequests+1 >= c.effectiveMaxModelRequests() {
			if contractEnabled && contract.AllowGraceVerification && contract.AutoVerificationCall == nil && c.totals.graceModelRequests == 0 && isMissingPostChangeVerification(contract.evaluate(progress.Snapshot())) && c.canRunGraceVerification(ctx, result, result.Rounds) {
				c.totals.graceModelRequests = 1
				c.graceVerificationRound = true
			} else {
				if err := c.maybeRunAutoVerification(ctx, result, result.Rounds, &progress); err != nil {
					return result, err
				}
				maxRequests := c.effectiveMaxModelRequests()
				reason := fmt.Sprintf("one of the %d explicit model requests remains and is reserved for final synthesis", maxRequests)
				result.FinishReason = FinishReasonLoopGuard
				result.GuardDecision = Decision{Stop: true, Kind: "model_request_limit", Reason: reason}
				result.Termination = Termination{Kind: "model_request_limit", Reason: reason}
				c.recordDecision(ctx, "model_request_limit", reason)
				return c.finalizeStoppedTurn(ctx, result, result.Rounds)
			}
		}
		if c.effectiveMaxModelRequests() > 0 && result.ModelRequests >= c.effectiveMaxModelRequests() {
			return c.stopModelRequestLimit(ctx, result)
		}

		roundResult, contextWindow, roundErr := c.executeModelRound(ctx, result, result.Rounds)
		c.graceVerificationRound = false
		var accountingErr error
		if roundResult != nil && roundResult.response != nil {
			accountingErr = c.addUsageCost(result, roundResult.response.Usage, roundResult.chargedCostUSD, roundResult.costRecorded, roundResult.pricingError)
			accountingErr = errors.Join(accountingErr, roundResult.tokenBudgetErr)
		}
		providerPartial := roundResult != nil && roundResult.partial
		providerError := ""
		if providerPartial {
			providerError = strings.TrimSpace(roundResult.providerError)
		}
		if accountingErr != nil {
			var ceilingErr *costCeilingError
			if errors.As(accountingErr, &ceilingErr) {
				stopped, stopErr := c.stopForCostLimit(ctx, result, ceilingErr, result.Rounds)
				if providerPartial {
					stopped.Termination.ProviderError = providerError
				}
				// The response that crossed the ceiling is paid for: show it,
				// marked incomplete, rather than only a stop notice.
				if stopped.CompletionStatus != CompletionConclusive && (providerPartial || responseHasMaterial(roundResult.response)) {
					c.capturePartialResponse(stopped, roundResult.response)
					stopErr = stopped.RequireConclusive()
				}
				if roundErr != nil && stopErr != nil {
					return stopped, errors.Join(stopErr, roundErr, accountingErr)
				}
				return stopped, stopErr
			}
			result.CompletionStatus = CompletionIncomplete
			result.Termination = Termination{Kind: "cost_accounting", Reason: accountingErr.Error(), ProviderError: providerError}
			if providerPartial {
				c.capturePartialResponse(result, roundResult.response)
				return result, errors.Join(result.RequireConclusive(), roundErr, accountingErr)
			}
			return result, errors.Join(roundErr, accountingErr)
		}
		if providerPartial {
			if roundResult.partialRetryable && !c.shouldKeepMeteredPartial(roundResult.response) && ctx.Err() == nil && transportTerminalRetries < maxTransportRetries && c.hasModelRequestCapacity(result) {
				transportTerminalRetries++
				c.recordPartialResponseRetry(ctx, roundResult, transportTerminalRetries)
				if waitErr := transportRetrySleep(ctx, transportTerminalRetries, nil); waitErr == nil {
					continue
				} else {
					roundErr = errors.Join(roundErr, waitErr)
				}
			}
			c.capturePartialResponse(result, roundResult.response)
			result.CompletionStatus = CompletionIncomplete
			reason := "the provider failed after returning a partial response"
			result.FinishReason = FinishReasonModelError
			kind := FinishReasonModelError
			if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(roundErr, ctxErr) {
				kind = "cancelled"
				if errors.Is(ctxErr, context.DeadlineExceeded) {
					kind = "deadline_exceeded"
				}
				reason = "the turn stopped after receiving a partial model response"
			}
			result.Termination = Termination{Kind: kind, Reason: reason, ProviderError: providerError}
			c.recordDecision(ctx, kind, reason)
			return result, errors.Join(result.RequireConclusive(), roundErr)
		}
		if roundErr != nil {
			var ceilingErr *costCeilingError
			if errors.As(roundErr, &ceilingErr) {
				return c.stopForCostLimit(ctx, result, ceilingErr, result.Rounds)
			}
			// OpenRouter's shared-pool 429 (an upstream provider's own quota,
			// not an OpenRouter-side limit) must never abort the run on its
			// first occurrence: back off and retry like any other
			// transport-classified failure.
			// A transient failure (5xx, network, stream stall) that outlived
			// the client's own retries gets the same backoff: no response was
			// accepted, so asking again is safe.
			if transientRoundError(roundErr) && !errors.Is(roundErr, context.DeadlineExceeded) && ctx.Err() == nil && transportTerminalRetries < maxTransportRetries && c.hasModelRequestCapacity(result) {
				transportTerminalRetries++
				c.recordDecision(ctx, "transport_retry", roundErr.Error())
				if waitErr := transportRetrySleep(ctx, transportTerminalRetries, roundErr); waitErr != nil {
					return result, errors.Join(roundErr, waitErr)
				}
				continue
			}
			return result, roundErr
		}
		var resp *model.ChatResponse
		if roundResult != nil {
			resp = roundResult.response
		}
		if resp == nil || len(resp.Choices) == 0 {
			result.FinishReason = FinishReasonEmptyChoices
			result.Termination = Termination{Kind: FinishReasonEmptyChoices, Reason: "the model returned no response choices"}
			if c.cfg.Governor.ToolCalls() > 0 {
				return c.finalizeStoppedTurn(ctx, result, result.Rounds)
			}
			return result, nil
		}

		choice := resp.Choices[0]
		if isTruncatedFinishReason(choice.FinishReason) {
			// A reply that spent its whole allowance thinking, leaving no
			// visible text, is retried at lower effort and asked to be
			// concise before Buckley surrenders the reasoning it produced.
			visible, _ := model.ExtractTextContent(choice.Message.Content)
			if strings.TrimSpace(visible) == "" && len(choice.Message.ToolCalls) == 0 && responseThought(resp) && emptyTerminalRetries < maxEmptyTerminalRetries && ctx.Err() == nil {
				if !c.hasModelRequestCapacity(result) {
					return c.stopModelRequestLimit(ctx, result)
				}
				emptyTerminalRetries++
				c.reasoningRelief = true
				c.recordDecision(ctx, "truncated_terminal_retry", "model response was truncated at its output limit")
				if c.cfg.History != nil {
					c.cfg.History.Append(model.Message{
						Role:    "user",
						Content: "Your previous reply hit the output limit before it was complete. Think briefly, then call a tool or give your complete answer concisely.",
					})
				}
				continue
			}
			result.FinishReason = FinishReasonInvalidCompletion
			result.Termination = Termination{Kind: FinishReasonInvalidCompletion, Reason: "model response was truncated at its output limit"}
			preserveTruncatedPublicPrefix(result, choice)
			preserveReasoningTrace(result, choice.Message)
			if c.cfg.Governor.ToolCalls() > 0 {
				return c.finalizeStoppedTurn(ctx, result, result.Rounds)
			}
			return result, nil
		}

		msg := choice.Message
		if len(msg.ToolCalls) > 0 && !roundResultAllowsToolDispatch(roundResult, msg.ToolCalls) {
			return c.rejectUnofferedToolCalls(ctx, result, msg, roundResult)
		}
		if note := c.cfg.Intervention.check(msg.ToolCalls); note != "" {
			c.recordDecision(ctx, "tool_intervention", note)
			if c.interventionRetried || c.cfg.History == nil || !c.hasModelRequestCapacity(result) {
				result.FinishReason = FinishReasonLoopGuard
				result.Termination = Termination{Kind: FinishReasonLoopGuard, Reason: note}
				result.CompletionStatus = CompletionIncomplete
				return result, result.RequireConclusive()
			}
			c.interventionRetried = true
			c.cfg.History.Append(model.Message{Role: "user", Content: "The proposed tool batch was skipped before execution. " + note})
			continue
		}
		if len(msg.ToolCalls) == 0 {
			text, candidateErr := validateTerminalCandidate(choice)
			if candidateErr != nil {
				// An empty reply with no confirmed generated material (or
				// an explicit native_finish_reason "network_error") is a
				// transport failure, not a model answer -- see the
				// constants above. Retry it with backoff, completely
				// separate from the immediate corrective nudge below, and
				// never fall through to that nudge: a model that never ran
				// gets nothing to nudge.
				if isTransportFailureCandidate(choice, resp) {
					if transportTerminalRetries < maxTransportRetries && c.hasModelRequestCapacity(result) {
						transportTerminalRetries++
						c.recordDecision(ctx, "transport_retry", candidateErr.Error())
						if waitErr := transportRetrySleep(ctx, transportTerminalRetries, nil); waitErr != nil {
							result.FinishReason = FinishReasonInvalidCompletion
							result.Termination = Termination{Kind: FinishReasonInvalidCompletion, Reason: candidateErr.Error()}
							return result, waitErr
						}
						continue
					}
					c.recordDecision(ctx, "transport_retry_exhausted", candidateErr.Error())
					result.FinishReason = FinishReasonInvalidCompletion
					result.Termination = Termination{Kind: FinishReasonInvalidCompletion, Reason: candidateErr.Error()}
					// Unlike a deliberate governor stop (cost ceiling, loop
					// guard, step cap), a transport-exhausted turn has made no
					// genuine progress to gate a summary on -- there is
					// nothing about ToolCalls()==0 that says another attempt
					// is wasted, and finalizeStoppedTurn carries its own
					// fresh transport-backoff budget (maxTransportRetries
					// again), which is exactly what a still-recovering
					// upstream needs. Gating this on prior tool calls turned
					// an intermittent, several-minute OpenRouter network_error
					// burst that hit round 1 into an unrecoverable run death
					// (2026-08-23 run_01M0RGJE21TW6HVH59DKCNME3Q,
					// run_01M0RGF3Z9HZNZSK65ZZNV5FZQ) instead of the graceful,
					// evidence-preserving stop every other guard path gets.
					return c.finalizeStoppedTurn(ctx, result, result.Rounds)
				}
				// A tool-free reply with unusable text (empty, or truncated)
				// on a live round gets a bounded corrective retry before the
				// turn is surrendered. Some models emit reasoning-only turns
				// with empty content; without this, such a turn dies on its
				// first round with no work done.
				if emptyTerminalRetries < maxEmptyTerminalRetries {
					if !c.hasModelRequestCapacity(result) {
						return c.stopModelRequestLimit(ctx, result)
					}
					emptyTerminalRetries++
					if responseThought(resp) {
						c.reasoningRelief = true
					}
					c.recordDecision(ctx, "empty_terminal_retry", candidateErr.Error())
					if c.cfg.History != nil {
						c.cfg.History.Append(model.Message{
							Role: "user",
							Content: "Your previous reply was not usable (" + candidateErr.Error() + "). " +
								"Continue the task now: either call a tool, or reply with your complete answer as plain text. Do not send an empty message.",
						})
					}
					continue
				}
				result.FinishReason = FinishReasonInvalidCompletion
				result.Termination = Termination{Kind: FinishReasonInvalidCompletion, Reason: candidateErr.Error()}
				preserveReasoningTrace(result, msg)
				if c.cfg.Governor.ToolCalls() > 0 {
					return c.finalizeStoppedTurn(ctx, result, result.Rounds)
				}
				return result, nil
			}
			result.Message = msg
			result.Content = text
			if contractEnabled {
				if contract.MaxContinuations > 0 {
					if blocked, ok := parseBlockedResult(text); ok {
						result.CompletionStatus = CompletionIncomplete
						result.Termination = Termination{Kind: "blocked", Code: "blocked", Reason: blocked.Reason + "; human input: " + blocked.RequiredInput}
						c.recordDecision(ctx, "blocked", result.Termination.Reason)
						if c.cfg.History != nil {
							c.cfg.History.Append(msg)
						}
						return result, result.RequireConclusive()
					}
				}
				if err := contract.evaluateFinalResponse(progress.Snapshot(), text); err != nil {
					result.CompletionStatus = CompletionIncomplete
					result.Termination = Termination{Kind: "completion_contract", Code: completionContractErrorCode(err), Reason: err.Error()}
					c.recordDecision(ctx, "completion_contract_rejected", err.Error())
					if contract.MaxContinuations > 0 {
						action, verificationReason := contract.verificationStop(err, progress.Snapshot(), c.totals.verificationContinuations, c.totals.noCheckConfirmations > 0)
						if action == verificationEndUnverified && contract.ValidateFinalResponse != nil && contract.ValidateFinalResponse(text) != nil {
							// An answer that fails its output contract cannot end the run.
							action = verificationContinue
						}
						switch action {
						case verificationEndUnverified:
							// The work is done and no check can verify it. End with an
							// explicit conclusive outcome that says so, not a loop.
							result.Termination = Termination{Kind: TerminationCompletedUnverified, Code: TerminationCompletedUnverified, Reason: verificationReason}
							c.recordDecision(ctx, TerminationCompletedUnverified, verificationReason)
							result.CompletionStatus = CompletionConclusive
							if c.cfg.History != nil {
								c.cfg.History.Append(msg)
							}
							return result, nil
						case verificationEndStalled:
							result.Termination = Termination{Kind: TerminationVerificationStalled, Code: TerminationVerificationStalled, Reason: verificationReason}
							c.recordDecision(ctx, TerminationVerificationStalled, verificationReason)
							return result, result.RequireConclusive()
						}
						if c.totals.continuations >= contract.MaxContinuations {
							result.Termination = Termination{Kind: "continuation_limit", Code: "continuation_limit", Reason: fmt.Sprintf("reached the %d-continuation limit: %s", contract.MaxContinuations, err)}
							c.recordDecision(ctx, "continuation_limit", result.Termination.Reason)
							return result, result.RequireConclusive()
						}
						if !c.completionRepairBudgetAvailable(result) {
							result.Termination = Termination{Kind: "emergency_fuse", Code: "emergency_fuse", Reason: "completion requires more work but the model, tool, or cost budget is exhausted"}
							c.recordDecision(ctx, "emergency_fuse", result.Termination.Reason)
							return result, result.RequireConclusive()
						}
						if contract.MaxNoChangeContinuations > 0 && completionContractErrorCode(err) == string(CompletionMissingObservableChange) {
							if c.totals.noChangeContinuations >= contract.MaxNoChangeContinuations {
								result.Termination = Termination{Kind: "no_observable_change", Code: "no_observable_change", Reason: fmt.Sprintf("the model answered %d times without changing the workspace; if the task needs no file changes, say so in the brief: %s", c.totals.noChangeContinuations+1, err)}
								c.recordDecision(ctx, "no_observable_change", result.Termination.Reason)
								return result, result.RequireConclusive()
							}
							c.totals.noChangeContinuations++
						}
						c.totals.continuations++
						if isVerificationContractError(err) {
							c.totals.verificationContinuations++
						}
						instruction := continuationInstruction(err, text)
						if action == verificationConfirm {
							c.totals.noCheckConfirmations++
							instruction = noCheckConfirmationInstruction(verificationReason, text)
						}
						if c.cfg.History != nil {
							c.cfg.History.Append(msg)
							c.cfg.History.Append(model.Message{Role: "user", Content: instruction})
						}
						c.recordDecision(ctx, "oneshot_continuation", err.Error())
						if contract.OnContinuation != nil {
							contract.OnContinuation(c.totals.continuations, err.Error())
						}
						continue
					}
					if c.totals.completionRepairAttempts < contract.MaxRepairAttempts && c.completionRepairBudgetAvailable(result) {
						c.totals.completionRepairAttempts++
						if c.cfg.History != nil {
							c.cfg.History.Append(model.Message{Role: "user", Content: contract.RepairInstructionFor(err)})
						}
						continue
					}
					return result, result.RequireConclusive()
				}
			}
			result.CompletionStatus = CompletionConclusive
			result.Termination = Termination{}
			if c.cfg.History != nil {
				c.cfg.History.Append(msg)
			}
			return result, nil
		}

		msg.ToolCalls = BackfillToolCallIDs(msg.ToolCalls)
		toolCallsClipped := false
		if remaining := c.cfg.Governor.RemainingToolCalls(); len(msg.ToolCalls) > remaining {
			toolCallsClipped = true
			// Preserve a protocol-valid transcript by advertising only calls that
			// can actually run. The complete provider response remains in durable
			// evidence, while omitted calls never reach the dispatcher.
			msg.ToolCalls = msg.ToolCalls[:remaining]
		}
		if len(msg.ToolCalls) == 0 {
			reason := "tool loop has no remaining calls in its harness allowance; raise it with --max-tool-calls or oneshot.max_tool_calls, or remove it by setting 0"
			result.FinishReason = FinishReasonLoopGuard
			result.GuardDecision = Decision{Stop: true, Kind: "tool_call_limit", Reason: reason}
			result.Content = GuardStopMessage(reason)
			result.Termination = Termination{Kind: "tool_call_limit", Reason: reason}
			c.recordDecision(ctx, "tool_call_limit", reason)
			if err := c.maybeRunAutoVerification(ctx, result, result.Rounds, &progress); err != nil {
				return result, err
			}
			if contractEnabled && contract.PromoteVerifiedStop && contract.evaluate(result.Progress) == nil {
				return c.finalizeVerifiedStop(ctx, result, result.Rounds)
			}
			return c.finalizeStoppedTurn(ctx, result, result.Rounds)
		}
		if c.cfg.History != nil {
			c.cfg.History.Append(msg)
		}
		toolRound, stopDecision, toolErr := c.executeToolBatch(ctx, msg.ToolCalls, result.Rounds, roundResult.parallelToolCalls, &progress)
		result.ToolCalls += toolRound.knownOutcomeCount()
		result.Progress = progress.Snapshot()
		if toolErr != nil {
			return result, c.markToolRoundInterrupted(result, toolErr)
		}
		if !stopDecision.Stop {
			c.adviseAfterFailure(ctx, msg.ToolCalls, toolRound.outcomes)
			if c.cfg.Watchdog != nil {
				var eval types.RuleEvaluator
				if c.cfg.Intervention != nil {
					eval = c.cfg.Intervention.Rules
				}
				wd := c.cfg.Watchdog.ObserveRound(eval, msg.ToolCalls, result.Progress.StateChangedCalls > 0, result.ToolCalls)
				switch wd.Action {
				case "escalate":
					reason := wd.Message
					if reason == "" {
						reason = "spin-loop watchdog escalated repeated reads without progress"
					}
					result.FinishReason = FinishReasonLoopGuard
					result.GuardDecision = Decision{Stop: true, Kind: "watchdog_spin_loop", Reason: reason}
					result.Content = GuardStopMessage(reason)
					result.Termination = Termination{Kind: "watchdog_spin_loop", Reason: reason}
					c.recordDecision(ctx, "watchdog_spin_loop", reason)
					return c.finalizeStoppedTurn(ctx, result, result.Rounds)
				case "fold_context":
					if c.cfg.FoldContext != nil {
						if ferr := c.cfg.FoldContext(ctx, wd.Message); ferr == nil {
							c.recordDecision(ctx, "watchdog_fold_context", wd.Message)
							break
						}
					}
					if c.cfg.History != nil && wd.Message != "" {
						c.cfg.History.Append(model.Message{Role: "user", Content: wd.Message})
						c.recordDecision(ctx, "watchdog_nudge", wd.Message)
					}
				case "nudge":
					if c.cfg.History != nil && wd.Message != "" {
						c.cfg.History.Append(model.Message{Role: "user", Content: wd.Message})
						c.recordDecision(ctx, "watchdog_nudge", wd.Message)
					}
				}
			}
		}
		if !stopDecision.Stop && c.cfg.StopOnUnavailableVerification && contractEnabled && contract.MaxVerificationUnavailable > 0 && result.Progress.VerificationUnavailableStreak >= contract.MaxVerificationUnavailable {
			var contractErr *CompletionContractError
			if err := contract.evaluate(result.Progress); errors.As(err, &contractErr) && contractErr.Reason == CompletionMissingPostChangeVerification {
				reason := fmt.Sprintf("%d verification attempts in a row could not run; the latest changes remain unverified", result.Progress.VerificationUnavailableStreak)
				if why := strings.TrimSpace(result.Progress.lastUnavailableReason); why != "" {
					reason += ": " + why
				}
				result.CompletionStatus = CompletionIncomplete
				result.Termination = Termination{Kind: TerminationVerificationStalled, Code: "verification_unavailable", Reason: reason}
				c.recordDecision(ctx, result.Termination.Kind, reason)
				return result, result.RequireConclusive()
			}
		}
		if contractEnabled && contract.SubmittedResponse != nil && !toolCallsClipped {
			successfulRound := true
			for _, outcome := range toolRound.outcomes {
				if !outcome.Success {
					successfulRound = false
					break
				}
			}
			if successfulRound && contract.evaluate(result.Progress) == nil {
				if err := ctx.Err(); err != nil {
					return result, err
				}
				text, ready := contract.SubmittedResponse()
				if err := ctx.Err(); err != nil {
					return result, err
				}
				if ready && strings.TrimSpace(text) != "" && contract.evaluateFinalResponse(result.Progress, text) == nil {
					if err := ctx.Err(); err != nil {
						return result, err
					}
					if stop := c.consultProgress(ctx, result, resp.Usage, contextWindow, started); stop {
						result.Termination = Termination{Kind: result.GuardDecision.Kind, Reason: result.GuardDecision.Reason}
						return c.finalizeStoppedTurn(ctx, result, result.Rounds)
					}
					if err := ctx.Err(); err != nil {
						return result, err
					}
					result.Message = model.Message{Role: "assistant", Content: text}
					result.Content = text
					result.CompletionStatus = CompletionConclusive
					result.Termination = Termination{}
					if c.cfg.History != nil {
						c.cfg.History.Append(result.Message)
					}
					c.recordDecision(ctx, "submitted_response_completed", "accepted tool result passed the completion contract")
					return result, nil
				}
				if err := ctx.Err(); err != nil {
					return result, err
				}
			}
		}
		if stopDecision.Stop {
			result.FinishReason = FinishReasonLoopGuard
			result.GuardDecision = stopDecision
			result.Content = GuardStopMessage(stopDecision.Reason)
			result.Termination = Termination{Kind: stopDecision.Kind, Reason: stopDecision.Reason}
			c.recordDecision(ctx, stopDecision.Kind, stopDecision.Reason)
			if err := c.maybeRunAutoVerification(ctx, result, result.Rounds+1, &progress); err != nil {
				return result, err
			}
			if contractEnabled && contract.PromoteVerifiedStop && contract.evaluate(result.Progress) == nil {
				return c.finalizeVerifiedStop(ctx, result, result.Rounds)
			}
			return c.finalizeStoppedTurn(ctx, result, result.Rounds)
		}

		if stop := c.consultProgress(ctx, result, resp.Usage, contextWindow, started); stop {
			result.Termination = Termination{Kind: result.GuardDecision.Kind, Reason: result.GuardDecision.Reason}
			return c.finalizeStoppedTurn(ctx, result, result.Rounds)
		}
		if c.cfg.MaxCostUSD > 0 && result.CostUSD >= c.cfg.MaxCostUSD {
			reason := fmt.Sprintf("model spend reached the explicit $%.4f child limit", c.cfg.MaxCostUSD)
			result.FinishReason = FinishReasonLoopGuard
			result.GuardDecision = Decision{Stop: true, Kind: "cost_limit", Reason: reason}
			result.Content = GuardStopMessage(reason)
			result.Termination = Termination{Kind: "cost_limit", Reason: reason}
			c.recordDecision(ctx, "cost_limit", reason)
			return c.finalizeStoppedTurn(ctx, result, result.Rounds)
		}
	}
}

// CompleteLifecycleTurn closes a caller-managed logical turn. It is
// idempotent and emits no duplicate turn/end event. Raw causes remain in
// turnErr for errors.Is/errors.As; the live event receives only a bounded,
// redacted projection.
func (c *Controller) CompleteLifecycleTurn(result *Result, turnErr error) {
	if c == nil || !c.cfg.DeferLifecycleTurnEnd {
		return
	}
	c.runMu.Lock()
	defer c.runMu.Unlock()
	if c.lifecycleTurnCompleted {
		return
	}
	if !c.lifecycleTurnStarted {
		c.emitLifecycle(LifecycleEvent{
			Type:       LifecycleTurnStart,
			Timestamp:  time.Now().UTC(),
			Status:     string(CompletionIncomplete),
			RunAttempt: c.runAttempts,
		})
		c.lifecycleTurnStarted = true
	}
	status := CompletionIncomplete
	finishReason := ""
	stopReason := ""
	if result != nil {
		if turnErr == nil {
			status = result.CompletionStatus
		}
		finishReason = result.FinishReason
		stopReason = result.Termination.Kind
	}
	c.emitLifecycle(LifecycleEvent{
		Type:         LifecycleTurnEnd,
		Timestamp:    time.Now().UTC(),
		Status:       string(status),
		FinishReason: finishReason,
		StopReason:   stopReason,
		Error:        lifecycleErrorProjection(result, turnErr),
		RunAttempt:   c.runAttempts,
		Continuation: c.runAttempts > 1,
	})
	c.lifecycleTurnCompleted = true
}

func lifecycleErrorProjection(result *Result, runErr error) string {
	if result != nil {
		if projection := modelstep.NormalizeErrorText(result.Termination.FinalizationError); projection != "" {
			return projection
		}
	}
	return modelstep.NormalizeError(runErr)
}

func cloneControllerUsage(usage model.Usage) model.Usage {
	if usage.PromptTokensDetails != nil {
		details := *usage.PromptTokensDetails
		usage.PromptTokensDetails = &details
	}
	if usage.CompletionTokenDetails != nil {
		details := *usage.CompletionTokenDetails
		usage.CompletionTokenDetails = &details
	}
	return usage
}

func (c *Controller) completionContract() (CompletionContract, bool) {
	if c == nil || c.cfg.CompletionContract == nil {
		return CompletionContract{}, false
	}
	return c.cfg.CompletionContract.Normalize(), true
}

func (c *Controller) completionRepairBudgetAvailable(result *Result) bool {
	if c == nil {
		return false
	}
	if !c.hasModelRequestCapacity(result) {
		return false
	}
	if c.cfg.MaxCostUSD > 0 && result != nil && result.CostUSD >= c.cfg.MaxCostUSD {
		return false
	}
	if c.cfg.Governor != nil && c.cfg.Governor.RemainingToolCalls() <= 0 {
		return false
	}
	return true
}

func (c *Controller) markToolRoundInterrupted(result *Result, cause error) error {
	reason := "tool execution stopped after a callback, persistence, or observer path left outcome evidence unresolved"
	termination := Termination{
		Kind:   IncompleteToolRoundInterrupted,
		Code:   IncompleteToolRoundInterrupted,
		Reason: reason,
	}
	if result != nil {
		result.FinishReason = IncompleteToolRoundInterrupted
		result.CompletionStatus = CompletionIncomplete
		result.Termination = termination
	}
	if c != nil {
		c.interruptedToolRound = termination
	}
	var incomplete error
	if result != nil {
		incomplete = result.RequireConclusive()
	} else {
		incomplete = &IncompleteTurnError{
			FinishReason: IncompleteToolRoundInterrupted,
			Code:         IncompleteToolRoundInterrupted,
			Reason:       reason,
		}
	}
	err := errors.Join(incomplete, cause)
	if c != nil {
		c.interruptedToolRoundErr = err
	}
	return err
}

func completionContractErrorCode(err error) string {
	var contractErr *CompletionContractError
	if errors.As(err, &contractErr) && contractErr.Reason != "" {
		return string(contractErr.Reason)
	}
	return "completion_contract"
}

// executeModelRound owns the durable model-step lifecycle. Keeping it outside
// Run makes the turn loop read as the state machine it is, while preserving
// exactly the same request evidence, replay, event, and failure semantics for
// every surface that shares Controller.
func (c *Controller) executeModelRound(ctx context.Context, result *Result, round int) (*modelRoundResult, int, error) {
	req, contextWindow, useContinuation, err := c.projectedModelRequest(ctx, round)
	if err != nil {
		return nil, contextWindow, err
	}
	authorizedTools := requestToolNames(req)
	parallelToolCalls := (req.ParallelToolCalls != nil && *req.ParallelToolCalls) || (c.cfg.AllowParallelToolBatch && len(req.Tools) > 0 && req.ToolChoice != "none")
	roundResult, err := c.executePreparedModelRound(ctx, result, req, round, "model", useContinuation)
	if roundResult != nil {
		roundResult.authorizedTools = authorizedTools
		roundResult.parallelToolCalls = parallelToolCalls
	}
	return roundResult, contextWindow, err
}

// finalizeStoppedTurn reserves one tools-disabled model request after the
// harness has stopped actions. The completed transcript remains the source of
// truth; finalization can summarize it but can neither dispatch nor invent a
// new tool result.
func (c *Controller) finalizeVerifiedStop(ctx context.Context, result *Result, round int) (*Result, error) {
	result.CompletionStatus = CompletionConclusive
	result.FinishReason = FinishReasonStop
	result.GuardDecision = Decision{}
	result.Termination = Termination{}
	if strings.TrimSpace(result.Content) == "" {
		result.Content = "The requested changes were verified successfully."
	}
	c.recordDecision(ctx, "verified_stop_promoted", "auto-verification passed at loop stop")

	finalized, err := c.finalizeStoppedTurn(ctx, result, round)
	if err != nil {
		return finalized, err
	}
	if finalized != nil {
		finalized.CompletionStatus = CompletionConclusive
		finalized.FinishReason = FinishReasonStop
		finalized.GuardDecision = Decision{}
		finalized.Termination = Termination{}
		if strings.TrimSpace(finalized.Content) == "" {
			finalized.Content = "The requested changes were verified successfully."
		}
	}
	return finalized, nil
}

func (c *Controller) finalizeStoppedTurn(ctx context.Context, result *Result, round int) (*Result, error) {
	if c == nil || result == nil || !c.cfg.FinalizeOnStop {
		return result, nil
	}
	result.Termination.FinalizationAttempted = true
	if c.cfg.OnStop != nil {
		c.cfg.OnStop(result.Termination)
	}
	c.recordDecision(ctx, "finalization_started", result.Termination.Reason)
	if c.effectiveMaxModelRequests() > 0 && result.ModelRequests >= c.effectiveMaxModelRequests() {
		return c.failFinalization(ctx, result, fmt.Errorf("explicit %d-request child limit left no request for final synthesis", c.effectiveMaxModelRequests()))
	}
	if c.cfg.MaxCostUSD > 0 && result.CostUSD >= c.cfg.MaxCostUSD {
		result.Termination.finalizationBudgetExhausted = true
		return c.failFinalization(ctx, result, fmt.Errorf("explicit $%.4f child limit left no spend allowance for final synthesis", c.cfg.MaxCostUSD))
	}

	var correctionCause error
	var lastFailureCause error
	finalizationOrdinal := 0
	transportRetries := 0
	for attempt := 1; attempt <= maxFinalizationAttempts; attempt++ {
		if c.cfg.RequestBudget != nil && c.cfg.RequestBudget.Remaining() <= 0 && attempt > 1 {
			return c.failFinalization(ctx, result, fmt.Errorf("invalid final synthesis: %w (shared request budget exhausted before a retry)", finalizationRetryCause(correctionCause, lastFailureCause)))
		}
		if c.effectiveMaxModelRequests() > 0 && result.ModelRequests >= c.effectiveMaxModelRequests() {
			return c.failFinalization(ctx, result, fmt.Errorf("invalid final synthesis: %w (request limit reached before a retry)", finalizationRetryCause(correctionCause, lastFailureCause)))
		}
		if c.cfg.MaxCostUSD > 0 && result.CostUSD >= c.cfg.MaxCostUSD {
			result.Termination.finalizationBudgetExhausted = true
			return c.failFinalization(ctx, result, fmt.Errorf("invalid final synthesis: %w (spend limit reached before a retry)", finalizationRetryCause(correctionCause, lastFailureCause)))
		}
		req, err := c.buildFinalizationRequest(ctx, round, result.Termination.Reason, correctionCause)
		if err != nil {
			return c.failFinalization(ctx, result, err)
		}
		roundResult, roundErr := c.executePreparedModelRoundWithOrdinal(ctx, result, req, round, "finalize", finalizationOrdinal, false)
		var response *model.ChatResponse
		if roundResult != nil {
			response = roundResult.response
		}
		var accountingErr error
		if roundResult != nil && response != nil {
			accountingErr = c.addUsageCost(result, response.Usage, roundResult.chargedCostUSD, roundResult.costRecorded, roundResult.pricingError)
			accountingErr = errors.Join(accountingErr, roundResult.tokenBudgetErr)
		}
		providerPartial := roundResult != nil && roundResult.partial
		providerError := ""
		if providerPartial {
			providerError = strings.TrimSpace(roundResult.providerError)
		}
		if accountingErr != nil {
			if providerPartial || (roundResult.tokenBudgetErr != nil && responseHasMaterial(response)) {
				c.capturePartialResponse(result, response)
				result.Termination.ProviderError = providerError
			}
			failure := errors.Join(roundErr, accountingErr)
			failed, incompleteErr := c.failFinalization(ctx, result, failure)
			if roundErr != nil {
				return failed, errors.Join(incompleteErr, failure)
			}
			return failed, incompleteErr
		}
		if providerPartial {
			if roundResult.partialRetryable && !c.shouldKeepMeteredPartial(response) && ctx.Err() == nil && transportRetries < maxTransportRetries && c.hasModelRequestCapacity(result) {
				transportRetries++
				c.recordPartialResponseRetry(ctx, roundResult, transportRetries)
				if waitErr := transportRetrySleep(ctx, transportRetries, nil); waitErr == nil {
					finalizationOrdinal++
					attempt--
					continue
				} else {
					roundErr = errors.Join(roundErr, waitErr)
				}
			}
			c.capturePartialResponse(result, response)
			result.Termination.ProviderError = providerError
			if roundErr == nil {
				if providerError != "" {
					roundErr = errors.New(providerError)
				} else {
					roundErr = fmt.Errorf("the provider failed after returning a partial response")
				}
			}
			failed, incompleteErr := c.failFinalization(ctx, result, roundErr)
			return failed, errors.Join(incompleteErr, roundErr)
		}
		if roundErr != nil {
			// OpenRouter's shared-pool 429 (an upstream provider's own
			// quota, not an OpenRouter-side limit) must never abort
			// finalization on its first occurrence: back off and retry
			// instead of failing the turn.
			if isSharedPoolRateLimitErr(roundErr) && !c.hasModelRequestCapacity(result) {
				failed, incompleteErr := c.failFinalization(ctx, result, fmt.Errorf("invalid final synthesis: %w (request limit reached before a retry)", roundErr))
				return failed, errors.Join(incompleteErr, roundErr)
			}
			if isSharedPoolRateLimitErr(roundErr) && transportRetries < maxTransportRetries && c.hasModelRequestCapacity(result) {
				lastFailureCause = roundErr
				transportRetries++
				c.recordDecision(ctx, "transport_retry", roundErr.Error())
				if waitErr := transportRetrySleep(ctx, transportRetries, roundErr); waitErr != nil {
					failed, incompleteErr := c.failFinalization(ctx, result, errors.Join(roundErr, waitErr))
					return failed, errors.Join(incompleteErr, roundErr, waitErr)
				}
				attempt--
				continue
			}
			failed, incompleteErr := c.failFinalization(ctx, result, roundErr)
			return failed, errors.Join(incompleteErr, roundErr)
		}
		// From here the provider round succeeded and was billed. A response
		// that is well-formed transport-wise but unusable as a final answer
		// (no choices, tool calls while tools were disabled, empty text) is
		// retried with a corrective nudge instead of failing the turn.
		var malformedCause error
		if response == nil || len(response.Choices) == 0 {
			malformedCause = fmt.Errorf("model returned no response choices")
		} else {
			choice := response.Choices[0]
			message := choice.Message
			if isTruncatedFinishReason(choice.FinishReason) {
				preserveTruncatedPublicPrefix(result, choice)
			}
			if len(message.ToolCalls) > 0 {
				malformedCause = fmt.Errorf("model requested %d tool call(s) while tools were disabled", len(message.ToolCalls))
			} else if text, err := validateTerminalCandidate(choice); err != nil {
				malformedCause = err
				// An empty final reply with no confirmed generated material
				// (or an explicit native_finish_reason "network_error") is
				// a transport failure, not a malformed answer. Back off and
				// retry it on its own bounded budget, separate from and
				// never falling through to the ordinary corrective-nudge
				// attempts below: a model that never ran gets nothing to
				// nudge.
				if isTransportFailureCandidate(choice, response) {
					lastFailureCause = malformedCause
					if transportRetries < maxTransportRetries && c.hasModelRequestCapacity(result) {
						transportRetries++
						c.recordDecision(ctx, "transport_retry", malformedCause.Error())
						if waitErr := transportRetrySleep(ctx, transportRetries, nil); waitErr != nil {
							failed, incompleteErr := c.failFinalization(ctx, result, errors.Join(malformedCause, waitErr))
							return failed, errors.Join(incompleteErr, malformedCause, waitErr)
						}
						finalizationOrdinal++
						attempt--
						continue
					}
					c.recordDecision(ctx, "transport_retry_exhausted", malformedCause.Error())
					if !c.hasModelRequestCapacity(result) {
						return c.failFinalization(ctx, result, fmt.Errorf("invalid final synthesis: %w (request limit reached before a retry)", malformedCause))
					}
					return c.failFinalization(ctx, result, fmt.Errorf("invalid final synthesis: %w", malformedCause))
				}
			} else {
				if message.Role == "" {
					message.Role = "assistant"
				}
				result.Message = message
				result.Content = text
				if contract, ok := c.completionContract(); ok {
					if err := contract.evaluateFinalResponse(result.Progress, text); err != nil {
						result.Termination.Code = completionContractErrorCode(err)
						return c.failFinalization(ctx, result, err)
					}
				}
				result.CompletionStatus = CompletionConclusive
				result.Partial = false
				if c.cfg.History != nil {
					c.cfg.History.Append(message)
				}
				c.recordDecision(ctx, "finalization_completed", result.Termination.Reason)
				return result, nil
			}
		}
		correctionCause = malformedCause
		lastFailureCause = malformedCause
		if attempt < maxFinalizationAttempts && c.hasModelRequestCapacity(result) {
			c.recordDecision(ctx, "finalization_retry", malformedCause.Error())
			finalizationOrdinal++
			continue
		}
	}
	return c.failFinalization(ctx, result, fmt.Errorf("invalid final synthesis: %w", finalizationRetryCause(correctionCause, lastFailureCause)))
}

func finalizationRetryCause(correctionCause, lastFailureCause error) error {
	if correctionCause != nil {
		return correctionCause
	}
	if lastFailureCause != nil {
		return lastFailureCause
	}
	return fmt.Errorf("unknown finalization failure")
}

// maxFinalizationAttempts bounds the corrective retries for a final synthesis
// whose provider round succeeded but whose content was unusable (empty text,
// tool calls while tools were disabled, or no choices). Transport, provider,
// and accounting failures never retry here.
const maxFinalizationAttempts = 3

// maxEmptyTerminalRetries bounds the corrective retries when a live round
// returns a tool-free reply with no usable text. Each retry appends a
// corrective user message and consumes normal round budget.
const maxEmptyTerminalRetries = 2

// Transport-retry classification and backoff.
//
// OpenRouter can commit an HTTP 200 status line before dispatch to the
// upstream provider fails; the body that follows is a shell:
// choices[0].native_finish_reason is "network_error", message content is
// null, and there is no usage object at all (OpenRouter never wrote a
// generation record for it). Rendering absent usage as 0/0/0 made this
// indistinguishable from a genuine, tokenless empty stop, so it used to take
// the immediate corrective-nudge retry (a couple of bounded, un-delayed
// attempts) meant for a model that really did answer with nothing. That is
// wrong for a transport failure: retrying instantly just re-hits the same
// congested/failing path. This bucket instead waits with exponential
// backoff and jitter before each retry, and is never used once a response
// carries confirmed nonzero token usage.
//
// The same backoff also covers OpenRouter's 429
// {"limit_source":"upstream_provider_shared_pool"} response (an upstream
// provider's own shared quota, not an OpenRouter-side limit): it must never
// abort a run on its first occurrence.
const (
	// maxTransportRetries bounds backoff retries for a transport-classified
	// failure (empty response with no confirmed usage, native_finish_reason
	// "network_error", or an upstream shared-pool 429). It is independent of
	// maxEmptyTerminalRetries and maxFinalizationAttempts.
	maxTransportRetries = 4
	// transportRetryInitialInterval is the base backoff for the first
	// transport retry; calculateBackoff's jitter centers the actual first
	// delay near this value.
	transportRetryInitialInterval = 30 * time.Second
	// transportRetryMaxInterval caps backoff growth across attempts.
	transportRetryMaxInterval = 5 * time.Minute
	// transportRetryMultiplier is the exponential growth factor per attempt.
	transportRetryMultiplier = 2.0
	// transportFailureFinishReason is the OpenRouter native_finish_reason
	// value confirmed for the early-200 upstream network failure shell.
	transportFailureFinishReason = "network_error"
)

// transportRetrySleep blocks until the backoff for the given 1-based attempt
// elapses, or ctx is canceled first. It is a package variable so tests can
// replace it and avoid sleeping in real time; production leaves it as the
// exponential-backoff-with-jitter implementation below.
func transportRetryDelay(attempt int, err error) time.Duration {
	delay := transportRetryBackoff(attempt)
	var apiErr *model.APIError
	if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
		hint := apiErr.RetryAfter
		if hint > delay {
			delay = hint
		}
	}
	return delay
}

var transportRetrySleep = func(ctx context.Context, attempt int, err error) error {
	delay := transportRetryDelay(attempt, err)
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < delay {
		return context.DeadlineExceeded
	}
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// transientRoundError reports a round failure that only transient errors
// caused. A joined error that also carries a policy stop, such as a route
// that changed before a safe retry, is final.
func transientRoundError(err error) bool {
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		errs := wrapped.Unwrap()
		for _, e := range errs {
			if !transientRoundError(e) {
				return false
			}
		}
		return len(errs) > 0
	case interface{ Unwrap() error }:
		if inner := wrapped.Unwrap(); inner != nil {
			return transientRoundError(inner)
		}
	}
	return transientPartialResponseError(err)
}

// transientPartialResponseError excludes permanent API and resource-limit failures.
func transientPartialResponseError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, model.ErrProviderResponseTooLarge) || errors.Is(err, model.ErrProviderStreamTooLarge) || errors.Is(err, model.ErrProviderStreamFrameTooLarge) {
		return false
	}
	var apiErr *model.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Retryable || apiErr.IsSharedPoolRateLimit()
	}
	var networkErr net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkErr)
}

func (c *Controller) recordPartialResponseRetry(ctx context.Context, round *modelRoundResult, attempt int) {
	pending := 0
	if choice := firstResponseChoice(round.response); choice != nil {
		pending = len(choice.Message.ToolCalls)
	}
	detail := modelstep.NormalizeErrorText(round.providerError)
	notice := fmt.Sprintf("Partial model response interrupted: %s. Retrying model request (%d/%d) from completed tool results; %d incomplete tool calls were not executed.", detail, attempt, maxTransportRetries, pending)
	slog.Warn("retrying partial model response", "attempt", attempt, "pending_tool_calls", pending, "provider_error", detail)
	c.recordEvent(ctx, runledger.EventControllerDecision, map[string]any{"kind": "partial_response_retry", "decision": "partial_response_retry", "reason": notice, "provider_error": detail, "attempt": attempt, "pending_tool_calls": pending})
	if c.cfg.OnModelRetry != nil {
		c.cfg.OnModelRetry(notice)
	}
}

// transportRetryBackoff calculates the delay before the next transport-retry
// attempt using exponential backoff with jitter, shaped like
// (*model.Client).calculateBackoff: it starts near
// transportRetryInitialInterval, never exceeds transportRetryMaxInterval,
// and adds jitter of up to half the capped delay so concurrent turns do not
// retry in lockstep.
func transportRetryBackoff(attempt int) time.Duration {
	if attempt <= 0 {
		attempt = 1
	}
	delay := float64(transportRetryInitialInterval)
	for i := 1; i < attempt; i++ {
		delay *= transportRetryMultiplier
	}
	delay = math.Min(delay, float64(transportRetryMaxInterval))
	jitter := rand.Float64() * delay * 0.5
	delay = delay*0.75 + jitter
	return time.Duration(delay)
}

// isTransportFinishReason reports whether a choice's native_finish_reason
// names a known transport failure rather than a model-produced stop.
func isTransportFinishReason(nativeFinishReason string) bool {
	return strings.EqualFold(strings.TrimSpace(nativeFinishReason), transportFailureFinishReason)
}

// isTransportFailureCandidate reports whether a tool-free, empty-text
// candidate looks like the OpenRouter early-200 transport failure rather
// than a genuine model generation with no final-answer text. It never fires
// for a truncated finish reason -- that is a distinct, already-handled
// failure mode -- and it never fires once the response carries generated
// material such as tool calls or reasoning. Private reasoning is evidence
// that the model ran, but it is not answer text and must only get the
// bounded corrective-nudge path below.
//
// It also never fires once the response carries confirmed nonzero
// *completion* token usage, which is the one accounting signal a transport
// failure cannot fake: a response that never reached generation cannot have
// billed completion tokens no matter what its prompt accounting says.
// Deliberately not gated on response.UsagePresent alone: that flag records
// whether the wire response carried a usage object at all (see
// ChatResponse.UsagePresent), which is valuable ledger evidence, but every
// non-OpenRouter provider adapter -- and every test double -- constructs
// *model.ChatResponse Go literals directly and has no reason to set it.
//
// The gate checks CompletionTokens alone, not the older all-zero
// (prompt/completion/total) requirement: a provider can legitimately bill
// nonzero prompt tokens for a request whose generation never started (the
// prompt was received and priced before the transport failure occurred), so
// requiring PromptTokens==0 too let a nonzero prompt count defeat this
// classification for what is still, by every other signal, a degenerate
// transport-class response. completion_tokens==0 with no usable text is the
// one condition the corrective-nudge carve-out ("usage present and
// completion tokens nonzero") explicitly leaves for this bucket.
func isTransportFailureCandidate(choice model.Choice, response *model.ChatResponse) bool {
	if isTruncatedFinishReason(choice.FinishReason) {
		return false
	}
	if hasGeneratedCandidateMaterial(choice.Message) {
		return false
	}
	if isTransportFinishReason(choice.NativeFinishReason) {
		return true
	}
	if response == nil {
		return true
	}
	return response.Usage.CompletionTokens == 0
}

func hasGeneratedCandidateMaterial(msg model.Message) bool {
	if text, err := model.ExtractTextContent(msg.Content); err == nil && strings.TrimSpace(text) != "" {
		return true
	}
	if len(msg.ToolCalls) > 0 {
		return true
	}
	if strings.TrimSpace(msg.Reasoning) != "" {
		return true
	}
	for _, detail := range msg.ReasoningDetails {
		if strings.TrimSpace(detail.Text) != "" ||
			strings.TrimSpace(detail.Summary) != "" ||
			strings.TrimSpace(detail.Data) != "" ||
			detail.Signature != nil ||
			len(detail.Extra) > 0 {
			return true
		}
	}
	return false
}

// isSharedPoolRateLimitErr unwraps err looking for an OpenRouter 429 whose
// body is {"limit_source":"upstream_provider_shared_pool"}: an upstream
// provider's own shared quota, not an OpenRouter-side limit.
func isSharedPoolRateLimitErr(err error) bool {
	var apiErr *model.APIError
	return errors.As(err, &apiErr) && apiErr.IsSharedPoolRateLimit()
}

// firstResponseChoice returns response's first choice, or nil when the
// response or its choices are absent.
func firstResponseChoice(response *model.ChatResponse) *model.Choice {
	if response == nil || len(response.Choices) == 0 {
		return nil
	}
	return &response.Choices[0]
}

func validateTerminalCandidate(choice model.Choice) (string, error) {
	if isTruncatedFinishReason(choice.FinishReason) {
		return "", fmt.Errorf("model response was truncated at its output limit")
	}
	text, err := model.ExtractTextContent(choice.Message.Content)
	if err != nil {
		return "", fmt.Errorf("extract model response: %w", err)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", fmt.Errorf("model returned a final response without text")
	}
	return text, nil
}

// capturePartialResponse keeps the last provider material visible even when
// the request cannot complete. It deliberately does not append history or
// dispatch tool calls: a response that arrived with a transport/provider
// error is evidence, not an accepted turn. A usage-only response still gets
// an honest receipt so a billable request can never disappear as a bare error.
func (c *Controller) capturePartialResponse(result *Result, response *model.ChatResponse) {
	if result == nil {
		return
	}
	result.Partial = true
	if response == nil {
		return
	}
	if len(response.Choices) > 0 {
		result.Message = response.Choices[0].Message
		if text, err := model.ExtractTextContent(response.Choices[0].Message.Content); err == nil && strings.TrimSpace(text) != "" {
			result.Content = strings.TrimSpace(text)
			return
		}
		if len(response.Choices[0].Message.ToolCalls) > 0 {
			result.Content = fmt.Sprintf("Partial model response preserved with %d unexecuted tool call(s); the provider request failed before Buckley could safely continue.", len(response.Choices[0].Message.ToolCalls))
			return
		}
		if preserveReasoningTrace(result, response.Choices[0].Message) {
			return
		}
	}
	result.Content = fmt.Sprintf("The provider reported billable usage (%d token(s)) but returned no usable answer; Buckley preserved the raw response evidence.", response.Usage.TotalTokens)
}

func requestOffersTools(req model.ChatRequest) bool {
	return len(req.Tools) > 0 && req.ToolChoice != "none"
}

func requestToolNames(req model.ChatRequest) map[string]struct{} {
	if !requestOffersTools(req) {
		return nil
	}
	names := make(map[string]struct{}, len(req.Tools))
	for _, schema := range req.Tools {
		function, _ := schema["function"].(map[string]any)
		if name, _ := function["name"].(string); name != "" {
			names[name] = struct{}{}
		}
	}
	return names
}

func (c *Controller) effectiveMaxModelRequests() int {
	if c == nil || c.cfg.MaxModelRequests <= 0 {
		return 0
	}
	return c.cfg.MaxModelRequests + c.totals.graceModelRequests
}

func isVerificationToolSchemaName(name string) bool {
	return name == "run_verification" || name == "run_tests"
}

func filterVerificationTools(tools []map[string]any) []map[string]any {
	filtered := make([]map[string]any, 0, len(tools))
	for _, schema := range tools {
		function, _ := schema["function"].(map[string]any)
		if name, _ := function["name"].(string); isVerificationToolSchemaName(name) {
			filtered = append(filtered, schema)
		}
	}
	return filtered
}

func (c *Controller) canRunGraceVerification(ctx context.Context, result *Result, round int) bool {
	if c == nil || result == nil || c.cfg.BuildRequest == nil {
		return false
	}
	if c.cfg.Governor != nil && c.cfg.Governor.RemainingToolCalls() <= 0 {
		return false
	}
	if c.cfg.MaxCostUSD > 0 && result.CostUSD >= c.cfg.MaxCostUSD {
		return false
	}
	if c.cfg.RequestBudget != nil && c.cfg.RequestBudget.Remaining() < 2 {
		return false
	}
	req, err := c.cfg.BuildRequest(ctx, round)
	return err == nil && len(filterVerificationTools(req.Tools)) > 0
}

func (c *Controller) maybeRunAutoVerification(ctx context.Context, result *Result, stepRound int, progress *progressTracker) error {
	if c == nil || result == nil || progress == nil {
		return nil
	}
	contract, ok := c.completionContract()
	if !ok || !contract.RequirePostChangeVerification || contract.AutoVerificationCall == nil || c.totals.autoVerificationRan || ctx.Err() != nil || (c.cfg.MaxCostUSD > 0 && result.CostUSD >= c.cfg.MaxCostUSD) || !isMissingPostChangeVerification(contract.evaluate(progress.Snapshot())) {
		return nil
	}
	c.totals.autoVerificationRan = true
	call := *contract.AutoVerificationCall
	if call.ID == "" {
		call.ID = fmt.Sprintf("auto-verify-%d", stepRound)
	}
	if call.Type == "" {
		call.Type = "function"
	}
	if c.cfg.History != nil {
		c.cfg.History.Append(model.Message{Role: "assistant", ToolCalls: []model.ToolCall{call}})
	}
	toolRound, _, toolErr := c.executeToolBatch(ctx, []model.ToolCall{call}, stepRound, false, progress)
	if toolRound != nil {
		result.ToolCalls += toolRound.knownOutcomeCount()
	}
	result.Progress = progress.Snapshot()
	if toolErr != nil {
		return c.markToolRoundInterrupted(result, toolErr)
	}
	return nil
}

func roundResultAllowsToolDispatch(roundResult *modelRoundResult, calls []model.ToolCall) bool {
	if roundResult == nil || !roundResult.responseToolOfferKnown || !roundResult.responseToolsOffered {
		return false
	}
	for _, call := range calls {
		if _, ok := roundResult.authorizedTools[call.Function.Name]; !ok {
			return false
		}
	}
	return true
}

func (c *Controller) rejectUnofferedToolCalls(ctx context.Context, result *Result, message model.Message, roundResult *modelRoundResult) (*Result, error) {
	if result == nil {
		return nil, fmt.Errorf("agentloop: reject unoffered tool calls without a result")
	}
	reason := fmt.Sprintf("model requested %d tool call(s) but the response-producing request did not offer tools", len(message.ToolCalls))
	if roundResult == nil || !roundResult.responseToolOfferKnown {
		reason = fmt.Sprintf("model requested %d tool call(s) but the response-producing request's tool offer cannot be verified", len(message.ToolCalls))
	} else if roundResult.responseToolsOffered {
		for _, call := range message.ToolCalls {
			if _, ok := roundResult.authorizedTools[call.Function.Name]; !ok {
				name := truncateIncompleteNoticeText(modelstep.NormalizeErrorText(call.Function.Name), 96)
				reason = fmt.Sprintf("model requested tool %q, which was not offered by this request", name)
				break
			}
		}
	}
	// The completed model step and its durable response evidence remain intact.
	// Preserve the returned assistant message as incomplete evidence, but do not
	// append it to history or begin a durable tool step.
	result.Message = message
	result.Partial = true
	result.Content = fmt.Sprintf("Model response preserved with %d unexecuted tool call(s); %s.", len(message.ToolCalls), reason)
	result.FinishReason = FinishReasonInvalidCompletion
	result.CompletionStatus = CompletionIncomplete
	result.Termination = Termination{Kind: FinishReasonInvalidCompletion, Code: "unoffered_tool_call", Reason: reason}
	c.recordDecision(ctx, "unoffered_tool_call", reason)
	return result, result.RequireConclusive()
}

// preserveReasoningTrace makes the model's reasoning the result when the
// reply has no usable text, so a turn that spent its allowance thinking still
// hands back what the model worked out. It reports whether it did.
func preserveReasoningTrace(result *Result, msg model.Message) bool {
	if result == nil || strings.TrimSpace(result.Content) != "" {
		return false
	}
	reasoning := model.ReasoningText(msg)
	if reasoning == "" {
		return false
	}
	result.Partial = true
	result.Content = reasoningTraceNotice + reasoning
	result.Message = model.Message{Role: "assistant", Content: result.Content, Reasoning: msg.Reasoning, ReasoningDetails: msg.ReasoningDetails}
	return true
}

const reasoningTraceNotice = "The model stopped before giving a final answer. Its reasoning so far:\n\n"

func (c *Controller) stopModelRequestLimit(ctx context.Context, result *Result) (*Result, error) {
	reason := "shared model request budget exhausted"
	maxRequests := c.effectiveMaxModelRequests()
	if maxRequests > 0 && result.ModelRequests >= maxRequests {
		reason = fmt.Sprintf("model requests reached the explicit %d-request child limit", maxRequests)
	}
	result.FinishReason = FinishReasonLoopGuard
	result.GuardDecision = Decision{Stop: true, Kind: "model_request_limit", Reason: reason}
	result.Termination = Termination{Kind: "model_request_limit", Reason: reason}
	c.recordDecision(ctx, "model_request_limit", reason)
	return c.finalizeStoppedTurn(ctx, result, result.Rounds)
}

func (c *Controller) hasModelRequestCapacity(result *Result) bool {
	if c.effectiveMaxModelRequests() > 0 && result != nil && result.ModelRequests >= c.effectiveMaxModelRequests() {
		return false
	}
	if c.cfg.RequestBudget != nil && c.cfg.RequestBudget.Remaining() <= 0 {
		return false
	}
	return true
}

// responseHasMaterial reports whether a response carries text or reasoning
// worth showing; unexecuted tool calls are not an answer.
func responseHasMaterial(response *model.ChatResponse) bool {
	choice := firstResponseChoice(response)
	if choice == nil {
		return false
	}
	text, _ := model.ExtractTextContent(choice.Message.Content)
	return strings.TrimSpace(text) != "" || model.ReasoningText(choice.Message) != ""
}

// responseThought reports whether a reply spent output on reasoning, readable
// or encrypted.
func responseThought(resp *model.ChatResponse) bool {
	choice := firstResponseChoice(resp)
	if choice == nil {
		return false
	}
	details := resp.Usage.CompletionTokenDetails
	return model.ReasoningText(choice.Message) != "" || details != nil && details.ReasoningTokens > 0
}

// withLowReasoningEffort asks for the lowest effort every provider accepts.
func withLowReasoningEffort(req model.ChatRequest) model.ChatRequest {
	if req.Reasoning == nil || strings.TrimSpace(req.Reasoning.Effort) == "" {
		return req
	}
	switch strings.ToLower(strings.TrimSpace(req.Reasoning.Effort)) {
	case "low", "minimal", "none", "off":
		return req
	}
	reasoning := *req.Reasoning
	reasoning.Effort = "low"
	req.Reasoning = &reasoning
	return req
}

func preserveTruncatedPublicPrefix(result *Result, choice model.Choice) {
	if result == nil {
		return
	}
	text, err := model.ExtractTextContent(choice.Message.Content)
	if err != nil {
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	result.Partial = true
	result.Content = text
	result.Message = model.Message{Role: "assistant", Content: text}
}

func isTruncatedFinishReason(reason string) bool {
	return model.IsTruncatedFinishReason(reason)
}

func (c *Controller) addUsageCost(result *Result, usage model.Usage, chargedCostUSD float64, costRecorded bool, pricingError string) error {
	if result == nil {
		return nil
	}
	result.Usage = model.AddUsage(result.Usage, usage)
	if c == nil || c.cfg.CostForUsage == nil {
		return nil
	}
	if pricingError = strings.TrimSpace(pricingError); pricingError != "" {
		if c.cfg.MaxCostUSD > 0 {
			return &costCeilingError{reason: "original model response could not be priced safely and was rejected: " + pricingError}
		}
		return fmt.Errorf("agentloop: persisted model pricing failure: %s", pricingError)
	}
	if !costRecorded {
		if c.cfg.MaxCostUSD > 0 {
			return &costCeilingError{reason: "durable model response has no original charged cost; refusing to reprice it under an active child ceiling"}
		}
		var err error
		chargedCostUSD, err = c.priceUsage(usage)
		if err != nil {
			return err
		}
	}
	if chargedCostUSD < 0 || math.IsNaN(chargedCostUSD) || math.IsInf(chargedCostUSD, 0) {
		return fmt.Errorf("agentloop: recorded model usage cost must be finite and non-negative")
	}
	result.CostUSD += chargedCostUSD
	if c.cfg.MaxCostUSD > 0 && result.CostUSD > c.cfg.MaxCostUSD {
		return &costCeilingError{reason: fmt.Sprintf(
			"model response reported $%.6f total spend, exceeding the explicit $%.6f child ceiling; its content and tool calls were rejected",
			result.CostUSD,
			c.cfg.MaxCostUSD,
		)}
	}
	return nil
}

func (c *Controller) priceUsage(usage model.Usage) (float64, error) {
	if c == nil || c.cfg.CostForUsage == nil {
		return 0, nil
	}
	// Some provider adapters leave TotalTokens unset. Supplying the derived
	// total makes CostForUsage implementations based on either split or total
	// token accounting agree, without rewriting the provider's reported usage.
	if usage.TotalTokens <= 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	cost, err := c.cfg.CostForUsage(usage)
	if err != nil {
		return 0, fmt.Errorf("agentloop: price model usage: %w", err)
	}
	if cost < 0 || math.IsNaN(cost) || math.IsInf(cost, 0) {
		return 0, fmt.Errorf("agentloop: priced model usage must be finite and non-negative")
	}
	return cost, nil
}

type modelCostReservation struct {
	inputTokens  int
	outputTokens int
	envelopeUSD  float64
	remainingUSD float64
}

type modelRoundResult struct {
	parallelToolCalls bool
	response          *model.ChatResponse
	chargedCostUSD    float64
	costRecorded      bool
	pricingError      string
	tokenBudgetErr    error
	partial           bool
	partialRetryable  bool
	providerError     string
	identity          *model.ExecutionIdentity
	// responseToolOffer is the tool-offer decision for the exact provider
	// request that produced response. It is persisted with the response so
	// replay cannot widen a no-tools retry back into a dispatchable call.
	responseToolOfferKnown bool
	responseToolsOffered   bool
	// Initiating schemas are the authorization ceiling even when an adapter
	// retries without tools. Rebuilt from the digest-checked request on replay.
	authorizedTools map[string]struct{}
}

const (
	modelResponseEvidenceVersion = modelstep.ResponseVersion
	modelResponseCostMetadataKey = "charged_cost_usd"
	blockedModelStepErrorPrefix  = modelstep.BlockedMarkerPrefix
	blockedModelStepErrorRunes   = modelstep.MaxPersistedErrorRunes
)

// modelResponseEvidenceEnvelope keeps the provider response and the original
// usage- or reservation-based charge for that logical call in one
// content-addressed body. Cost therefore participates in evidence identity
// instead of being lost when the evidence store deduplicates equal response
// JSON with different metadata.
type modelResponseEvidenceEnvelope = modelstep.ResponseEnvelope

// blockedModelStepRecord is stored in ExecutionStep.Error only when a provider
// returned a response and an error but Buckley could not finish journaling that
// response. The marker makes the already billable logical call fail closed and
// carries enough context to replay its response evidence when that evidence was
// stored before the journal failed. Older records may use StepFailed; the
// terminal fallback uses StepBlocked when writing that failure marker fails.
type blockedModelStepRecord = modelstep.BlockedMarker

// reserveModelRequest converts a provider-defined output default into an
// explicit, priceable allowance and ensures the conservative request-admission
// envelope fits the turn's unspent ceiling. It is deliberately not presented
// as an exact provider invoice. Calls are sequential, so this
// reservation needs no shared mutable balance: observed response spend is
// charged before any subsequent request can reach this boundary.
func (c *Controller) reserveModelRequest(req model.ChatRequest, spentUSD float64) (model.ChatRequest, modelCostReservation, error) {
	if c == nil || c.cfg.MaxCostUSD <= 0 {
		return req, modelCostReservation{}, nil
	}
	if requestContainsUnpricedImageContent(req) {
		return req, modelCostReservation{}, &costCeilingError{reason: "cannot safely admit multimodal image input under an explicit child cost ceiling because no authoritative image-token estimator is available"}
	}
	remainingUSD := c.cfg.MaxCostUSD - spentUSD
	if remainingUSD <= 0 {
		return req, modelCostReservation{}, &costCeilingError{reason: fmt.Sprintf(
			"explicit $%.6f child ceiling has no spend remaining before model dispatch",
			c.cfg.MaxCostUSD,
		)}
	}

	// First normalize an explicit provisional allowance. Provider routing and
	// deterministic wire decorations can change the model, context lookup, and
	// serialized input size; all three must be reflected in admission pricing.
	requestedOutput := explicitRequestOutputAllowance(req)
	usedFallback := requestedOutput <= 0
	if usedFallback {
		requestedOutput = fallbackCostBoundedOutputTokens
	}
	requested, err := c.priceCostBoundedCandidate(req, requestedOutput)
	if err != nil {
		return req, modelCostReservation{}, err
	}
	if usedFallback {
		contextAllowance := defaultCostBoundedOutputAllowance(requested.inputTokens, requested.contextWindow)
		if contextAllowance != requestedOutput {
			requestedOutput = contextAllowance
			requested, err = c.priceCostBoundedCandidate(req, requestedOutput)
			if err != nil {
				return req, modelCostReservation{}, err
			}
		}
	}
	requestedOutput = requested.outputTokens
	if requested.envelopeUSD <= remainingUSD {
		return requested.request, modelCostReservation{
			inputTokens:  requested.inputTokens,
			outputTokens: requested.outputTokens,
			envelopeUSD:  requested.envelopeUSD,
			remainingUSD: remainingUSD,
		}, nil
	}

	// Model pricing is monotone in completion tokens for the Manager-backed
	// pricers used by production. Binary search finds the largest whole-token
	// allowance whose independently normalized and priced envelope remains
	// within the declared remainder. Normalizing every candidate is important:
	// even the decimal width of a wire cap, or provider-added fields derived from
	// it, participates in the conservative input bound.
	low, high := 1, requestedOutput
	var affordable *pricedModelRequest
	for low <= high {
		mid := low + (high-low)/2
		candidate, candidateErr := c.priceCostBoundedCandidate(req, mid)
		if candidateErr != nil {
			return req, modelCostReservation{}, candidateErr
		}
		if candidate.envelopeUSD <= remainingUSD {
			copy := candidate
			affordable = &copy
			low = mid + 1
		} else {
			high = mid - 1
		}
	}
	if affordable == nil {
		return req, modelCostReservation{}, &costCeilingError{reason: fmt.Sprintf(
			"explicit $%.6f child ceiling cannot fund the normalized conservative input bound plus even one completion token",
			c.cfg.MaxCostUSD,
		)}
	}
	if affordable.envelopeUSD > remainingUSD {
		return req, modelCostReservation{}, &costCeilingError{reason: "model output allowance could not be clamped safely within the remaining child cost ceiling"}
	}
	if affordable.outputTokens < lowEffortOutputTokens {
		// A clamped allowance this small leaves nothing for an answer at a
		// high effort. "low" is no longer than any effort it replaces, so the
		// priced input bound still holds.
		affordable.request = withLowReasoningEffort(affordable.request)
	}
	return affordable.request, modelCostReservation{
		inputTokens:  affordable.inputTokens,
		outputTokens: affordable.outputTokens,
		envelopeUSD:  affordable.envelopeUSD,
		remainingUSD: remainingUSD,
	}, nil
}

type pricedModelRequest struct {
	request       model.ChatRequest
	inputTokens   int
	outputTokens  int
	contextWindow int
	inputUSD      float64
	envelopeUSD   float64
}

// priceCostBoundedCandidate performs the exact preparation sequence that an
// admitted request relies on: cap, provider normalization, normalized-model
// context lookup, conservative serialized-input bound, and pricing. Callers
// must use the returned request rather than reapplying only the portable cap.
func (c *Controller) priceCostBoundedCandidate(base model.ChatRequest, allowance int) (pricedModelRequest, error) {
	if allowance <= 0 {
		return pricedModelRequest{}, &costCeilingError{reason: "model request has no positive bounded output allowance"}
	}
	normalized, err := c.normalizeCostBoundedOutput(base, allowance)
	if err != nil {
		return pricedModelRequest{}, err
	}
	if requestContainsUnpricedImageContent(normalized) {
		return pricedModelRequest{}, &costCeilingError{reason: "provider normalization introduced multimodal image input that cannot be priced without an authoritative image-token estimator"}
	}
	outputTokens := explicitRequestOutputAllowance(normalized)
	if outputTokens <= 0 {
		return pricedModelRequest{}, &costCeilingError{reason: "provider normalization removed the enforceable output allowance"}
	}
	if outputTokens > allowance {
		return pricedModelRequest{}, &costCeilingError{reason: fmt.Sprintf(
			"provider normalization broadened the output allowance from %d to %d tokens",
			allowance,
			outputTokens,
		)}
	}
	contextWindow := 0
	if c.cfg.ContextWindow != nil {
		contextWindow = c.cfg.ContextWindow(normalized.Model)
	}
	inputTokens, err := conservativeRequestInputTokenBound(normalized)
	if err != nil {
		return pricedModelRequest{}, &costCeilingError{reason: fmt.Sprintf("cannot bound normalized model request input before dispatch: %v", err)}
	}
	price := func(completionTokens int) (float64, error) {
		usage := model.Usage{
			PromptTokens:     inputTokens,
			CompletionTokens: completionTokens,
			TotalTokens:      inputTokens + completionTokens,
			// The provider may write any of this input to its prompt cache.
			AdmissionBound: true,
		}
		cost, priceErr := c.priceUsage(usage)
		if priceErr != nil {
			return 0, &costCeilingError{reason: fmt.Sprintf("cannot safely price normalized model request before dispatch: %v", priceErr)}
		}
		return cost, nil
	}
	inputUSD, err := price(0)
	if err != nil {
		return pricedModelRequest{}, err
	}
	envelopeUSD, err := price(outputTokens)
	if err != nil {
		return pricedModelRequest{}, err
	}
	if envelopeUSD < inputUSD {
		return pricedModelRequest{}, &costCeilingError{reason: "cannot safely clamp model output because priced cost decreases as completion tokens increase"}
	}
	return pricedModelRequest{
		request:       normalized,
		inputTokens:   inputTokens,
		outputTokens:  outputTokens,
		contextWindow: contextWindow,
		inputUSD:      inputUSD,
		envelopeUSD:   envelopeUSD,
	}, nil
}

func (c *Controller) normalizeCostBoundedOutput(req model.ChatRequest, allowance int) (model.ChatRequest, error) {
	req = applyRequestOutputAllowance(req, allowance)
	if c == nil || c.cfg.NormalizeCostBoundedRequest == nil {
		return req, nil
	}
	normalized, err := c.cfg.NormalizeCostBoundedRequest(req)
	if err != nil {
		return req, &costCeilingError{reason: fmt.Sprintf("provider cannot enforce the cost-bounded output allowance: %v", err)}
	}
	// Manager reapplies the same normalization immediately before provider
	// dispatch. Require idempotence here so the request whose bytes were priced
	// is equivalent to that eventual wire preparation.
	rerenormalized, err := c.cfg.NormalizeCostBoundedRequest(normalized)
	if err != nil {
		return req, &costCeilingError{reason: fmt.Sprintf("provider cost-bound normalization is not replay-safe: %v", err)}
	}
	if !reflect.DeepEqual(normalized, rerenormalized) {
		return req, &costCeilingError{reason: "provider cost-bound normalization is not idempotent; refusing to price a request that can change before dispatch"}
	}
	return normalized, nil
}

// jsonByteCounter is a counting writer that discards the encoded bytes.
// It lets conservativeRequestInputTokenBound measure the exact serialized
// length of a request without retaining a throwaway json.Marshal buffer.
type jsonByteCounter int

func (c *jsonByteCounter) Write(p []byte) (int, error) {
	*c += jsonByteCounter(len(p))
	return len(p), nil
}

// conservativeRequestInputTokenBound treats every serialized UTF-8 byte as
// one input token, then reserves provider framing tokens. This is deliberately
// more conservative than EstimateRequestTokens' byte/4 planning estimate.
// Catalog context is deliberately not a ceiling on this pricing bound: a stale
// or understated catalog value must not make an accepted serialized request
// look cheaper than its own bytes.
func conservativeRequestInputTokenBound(req model.ChatRequest) (int, error) {
	bound, err := measureRequestInput(req)
	return bound.tokens(), err
}

type requestInputBound struct {
	serialized, fixedTokens, messageBytes int
}

func (b requestInputBound) tokens() int {
	return max(b.serialized, b.fixedTokens+b.messageBytes/4)
}

func measureRequestInput(req model.ChatRequest) (requestInputBound, error) {
	var count jsonByteCounter
	enc := json.NewEncoder(&count)
	enc.SetEscapeHTML(true)
	if err := enc.Encode(req); err != nil {
		return requestInputBound{}, err
	}
	// json.Encoder.Encode appends a trailing '\n' that json.Marshal does
	// not produce; subtract it so encodedLen == len(json.Marshal(req)).
	encodedLen := int(count)
	if encodedLen > 0 {
		encodedLen--
	}
	items := len(req.Messages) + len(req.Tools) + 1
	messages := req.Messages
	req.Messages = nil
	overhead := model.EstimateRequestTokens(req)
	return requestInputBound{
		serialized:   encodedLen + conservativeProviderFramingTokens + items*conservativeProviderFramingTokensPerItem,
		fixedTokens:  overhead.Fixed + overhead.Tools,
		messageBytes: model.EstimateMessagesBytes(messages),
	}, nil
}

func requestContainsUnpricedImageContent(req model.ChatRequest) bool {
	for _, message := range req.Messages {
		if contentContainsUnpricedImage(message.Content) {
			return true
		}
	}
	return false
}

func contentContainsUnpricedImage(content any) bool {
	return reflectedContentContainsUnpricedImage(reflect.ValueOf(content), make(map[contentVisit]struct{}), 0)
}

type contentVisit struct {
	typ reflect.Type
	ptr uintptr
}

const maxContentInspectionDepth = 128

// reflectedContentContainsUnpricedImage handles the concrete content shapes
// adapters and JSON decoders commonly produce without relying on one exact map
// or slice type. A visited set plus a depth fuse makes caller-owned cyclic
// pointer/map/slice graphs safe to inspect.
func reflectedContentContainsUnpricedImage(value reflect.Value, visited map[contentVisit]struct{}, depth int) bool {
	if !value.IsValid() || depth > maxContentInspectionDepth {
		return false
	}
	if value.Kind() == reflect.Interface {
		if value.IsNil() {
			return false
		}
		return reflectedContentContainsUnpricedImage(value.Elem(), visited, depth+1)
	}
	if value.CanInterface() {
		switch typed := value.Interface().(type) {
		case model.ContentPart:
			return typed.ImageURL != nil || isImageContentType(typed.Type)
		case json.RawMessage:
			return rawJSONContainsUnpricedImage(typed, visited, depth+1)
		case *json.RawMessage:
			if typed == nil {
				return false
			}
			return rawJSONContainsUnpricedImage(*typed, visited, depth+1)
		}
	}

	switch value.Kind() {
	case reflect.Pointer:
		if value.IsNil() || alreadyVisitedContent(value, visited) {
			return false
		}
		return reflectedContentContainsUnpricedImage(value.Elem(), visited, depth+1)
	case reflect.Map:
		if value.IsNil() || alreadyVisitedContent(value, visited) {
			return false
		}
		iterator := value.MapRange()
		for iterator.Next() {
			key := strings.ToLower(strings.TrimSpace(fmt.Sprint(iterator.Key().Interface())))
			nested := iterator.Value()
			if isImageContentKey(key) && reflectedValuePresent(nested) {
				return true
			}
			if key == "type" && reflectedValueIsImageContentType(nested) {
				return true
			}
			if reflectedContentContainsUnpricedImage(nested, visited, depth+1) {
				return true
			}
		}
	case reflect.Slice:
		if value.IsNil() || alreadyVisitedContent(value, visited) {
			return false
		}
		for i := 0; i < value.Len(); i++ {
			if reflectedContentContainsUnpricedImage(value.Index(i), visited, depth+1) {
				return true
			}
		}
	case reflect.Array:
		for i := 0; i < value.Len(); i++ {
			if reflectedContentContainsUnpricedImage(value.Index(i), visited, depth+1) {
				return true
			}
		}
	case reflect.Struct:
		typ := value.Type()
		for i := 0; i < value.NumField(); i++ {
			fieldType := typ.Field(i)
			field := value.Field(i)
			if !field.CanInterface() {
				continue
			}
			name := strings.ToLower(fieldType.Name)
			jsonName := strings.Split(fieldType.Tag.Get("json"), ",")[0]
			if jsonName != "" && jsonName != "-" {
				name = strings.ToLower(jsonName)
			}
			if isImageContentKey(name) && reflectedValuePresent(field) {
				return true
			}
			if name == "type" && reflectedValueIsImageContentType(field) {
				return true
			}
			if reflectedContentContainsUnpricedImage(field, visited, depth+1) {
				return true
			}
		}
	}
	return false
}

func alreadyVisitedContent(value reflect.Value, visited map[contentVisit]struct{}) bool {
	key := contentVisit{typ: value.Type(), ptr: value.Pointer()}
	if key.ptr == 0 {
		return false
	}
	if _, exists := visited[key]; exists {
		return true
	}
	visited[key] = struct{}{}
	return false
}

func rawJSONContainsUnpricedImage(raw json.RawMessage, visited map[contentVisit]struct{}, depth int) bool {
	if len(raw) == 0 {
		return false
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return false
	}
	return reflectedContentContainsUnpricedImage(reflect.ValueOf(decoded), visited, depth+1)
}

func reflectedValuePresent(value reflect.Value) bool {
	for value.IsValid() && value.Kind() == reflect.Interface {
		if value.IsNil() {
			return false
		}
		value = value.Elem()
	}
	if !value.IsValid() {
		return false
	}
	switch value.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		return !value.IsNil()
	case reflect.String:
		return strings.TrimSpace(value.String()) != ""
	default:
		return !value.IsZero()
	}
}

func reflectedValueIsImageContentType(value reflect.Value) bool {
	for value.IsValid() && value.Kind() == reflect.Interface {
		if value.IsNil() {
			return false
		}
		value = value.Elem()
	}
	return value.IsValid() && value.Kind() == reflect.String && isImageContentType(value.String())
}

func isImageContentKey(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "image", "image_url", "input_image":
		return true
	default:
		return false
	}
}

func isImageContentType(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "image", "image_url", "input_image":
		return true
	default:
		return false
	}
}

func requestOutputAllowance(req model.ChatRequest, inputTokens, contextWindow int) int {
	if allowance := explicitRequestOutputAllowance(req); allowance > 0 {
		return allowance
	}
	return defaultCostBoundedOutputAllowance(inputTokens, contextWindow)
}

func explicitRequestOutputAllowance(req model.ChatRequest) int {
	allowance := max(req.MaxTokens, req.MaxCompletionTokens)
	if req.Reasoning != nil {
		allowance = max(allowance, req.Reasoning.MaxTokens)
	}
	return allowance
}

// lowEffortOutputTokens is the clamped output allowance below which reasoning
// effort drops to low.
const lowEffortOutputTokens = 4096

func defaultCostBoundedOutputAllowance(inputTokens, contextWindow int) int {
	if contextWindow > 0 {
		// Use the context-derived remainder when it is useful, but never turn
		// an input pricing upper bound that saturates the context window into a
		// zero-output request. The named fallback becomes an explicit portable
		// cap and the complete input+output admission envelope is still priced;
		// provider adapters with different wire semantics normalize it through
		// ControllerConfig.NormalizeCostBoundedRequest.
		if remaining := contextWindow - inputTokens; remaining > 0 {
			return min(fallbackCostBoundedOutputTokens, remaining)
		}
	}
	return fallbackCostBoundedOutputTokens
}

func applyRequestOutputAllowance(req model.ChatRequest, allowance int) model.ChatRequest {
	allowance = max(1, allowance)
	switch {
	case req.MaxTokens > 0 && req.MaxCompletionTokens > 0:
		req.MaxTokens = min(req.MaxTokens, allowance)
		req.MaxCompletionTokens = min(req.MaxCompletionTokens, allowance)
	case req.MaxTokens > 0:
		req.MaxTokens = min(req.MaxTokens, allowance)
	case req.MaxCompletionTokens > 0:
		req.MaxCompletionTokens = min(req.MaxCompletionTokens, allowance)
	default:
		req.MaxTokens = allowance
	}
	if req.Reasoning != nil && req.Reasoning.MaxTokens > allowance {
		copy := *req.Reasoning
		copy.MaxTokens = allowance
		req.Reasoning = &copy
	}
	return req
}

func (c *Controller) buildFinalizationRequest(ctx context.Context, round int, reason string, malformedCause error) (model.ChatRequest, error) {
	req, err := c.cfg.BuildRequest(ctx, round)
	if err != nil {
		return model.ChatRequest{}, fmt.Errorf("agentloop: build finalization request: %w", err)
	}
	return c.prepareFinalizationRequest(req, reason, malformedCause), nil
}

func (c *Controller) prepareFinalizationRequest(req model.ChatRequest, reason string, malformedCause error) model.ChatRequest {
	req.Tools = nil
	req.ToolChoice = "none"
	req.ParallelToolCalls = nil
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "the harness stopped further tool execution"
	}
	messages := append([]model.Message(nil), req.Messages...)
	prompt := "Buckley stopped further tool execution because " + strings.TrimSuffix(reason, ".") + ". " +
		"Do not call tools. Use only the evidence already present in the conversation; report what it supports and what remains unverified. " +
		"Preserve the required output format, using its tools-disabled fallback if specified. " +
		"For JSON output, return only the JSON object: no preamble, Markdown fence, or trailing commentary. " +
		"Use the schema's exact status values, not aliases. An exhausted work budget does not prove task completion."
	if malformedCause != nil {
		prompt += " Your previous reply was not a usable final answer (" + malformedCause.Error() + "). " +
			"Reply now with the final synthesis in the required output format. Do not call tools. Do not return an empty message."
	}
	if instruction := strings.TrimSpace(c.cfg.FinalizationInstruction); instruction != "" {
		prompt += "\n\n" + instruction
	}
	req.Messages = append(messages, model.Message{
		// A terminal user message is legal across providers that reject
		// system/developer roles after conversation or tool messages.
		Role:    "user",
		Content: prompt,
	})

	contextWindow := 0
	if c.cfg.ContextWindow != nil {
		contextWindow = c.cfg.ContextWindow(req.Model)
	}
	// Finalization deliberately sends a self-contained projected transcript.
	// Reusing an opaque continuation after a harness intervention could omit the
	// newest tool evidence from providers with stale cursor state.
	return ProjectForContinuation(req, contextWindow, nil, "", false)
}

func (c *Controller) failFinalization(ctx context.Context, result *Result, cause error) (*Result, error) {
	if cause == nil {
		cause = fmt.Errorf("unknown finalization failure")
	}
	result.CompletionStatus = CompletionIncomplete
	var ceiling *costCeilingError
	if errors.As(cause, &ceiling) {
		result.Termination.finalizationBudgetExhausted = true
	}
	result.Termination.FinalizationError = modelstep.NormalizeError(cause)
	c.recordDecision(ctx, "finalization_failed", result.Termination.FinalizationError)
	return result, result.RequireConclusive()
}

func (c *Controller) stopForCostLimit(ctx context.Context, result *Result, cause error, round int) (*Result, error) {
	if result == nil {
		result = &Result{CompletionStatus: CompletionIncomplete}
	}
	reason := "explicit child cost ceiling stopped the model request"
	if cause != nil && strings.TrimSpace(cause.Error()) != "" {
		reason = cause.Error()
	}
	result.FinishReason = FinishReasonLoopGuard
	result.GuardDecision = Decision{Stop: true, Kind: "cost_limit", Reason: reason}
	result.Content = GuardStopMessage(reason)
	result.CompletionStatus = CompletionIncomplete
	result.Termination = Termination{Kind: "cost_limit", Reason: reason}
	c.recordDecision(ctx, "cost_limit", reason)
	var ceiling *costCeilingError
	reserveFinal := errors.As(cause, &ceiling) && ceiling.synthesis
	if c != nil && c.cfg.FinalizeOnStop && (c.cfg.Governor.ToolCalls() > 0 || reserveFinal) {
		return c.finalizeStoppedTurn(ctx, result, round)
	}
	return result, result.RequireConclusive()
}

func (r *Result) appendBudgetProgress() {
	progress := r.Progress
	if progress.ToolCalls == 0 {
		return
	}
	var report strings.Builder
	fmt.Fprintf(&report, "\n\nWork preserved before the budget stop\n- Tools: %d succeeded, %d failed.\n", progress.SuccessfulToolCalls, progress.FailedToolCalls)
	switch {
	case progress.LastVerificationSequence == 0:
		report.WriteString("- Verification remains open. No check result was recorded.\n")
	case progress.LastVerificationSequence < progress.LastStateChangeSequence || progress.LastVerificationSequence <= progress.LastStateFailureSequence:
		report.WriteString("- Verification remains open for the latest workspace state.\n")
	case progress.LastVerificationPassed:
		report.WriteString("- The latest recorded check passed.\n")
	default:
		report.WriteString("- The latest recorded check failed.\n")
	}
	for _, outcome := range progress.recentTools {
		if outcome.name == "" {
			continue
		}
		status := "failed"
		if outcome.success {
			status = "succeeded"
		}
		fmt.Fprintf(&report, "- `%s` %s", outcome.name, status)
		if outcome.evidenceID != "" {
			fmt.Fprintf(&report, " · evidence `%s`", outcome.evidenceID)
		}
		if outcome.preview != "" {
			fmt.Fprintf(&report, " · %s", outcome.preview)
		}
		report.WriteByte('\n')
	}
	r.Content = strings.TrimSpace(r.Content + report.String())
}

func (c *Controller) executePreparedModelRound(ctx context.Context, result *Result, req model.ChatRequest, round int, stepKind string, useContinuation bool) (*modelRoundResult, error) {
	return c.executePreparedModelRoundWithOrdinal(ctx, result, req, round, stepKind, 0, useContinuation)
}

func (c *Controller) executePreparedModelRoundWithOrdinal(ctx context.Context, result *Result, req model.ChatRequest, round int, stepKind string, ordinal int, useContinuation bool) (*modelRoundResult, error) {
	stepID := StableStepID(c.cfg.RunID, c.cfg.TaskID, c.cfg.TurnID, round, stepKind, ordinal)
	// The durable input is the caller's logical request before the execution
	// policy applies a spend-dependent output clamp. This lets a completed step
	// replay without consulting current pricing or creating a second reservation.
	var inputDigest string
	// Transient controllers have no consumer for a durable request digest.
	if c.cfg.StepJournal != nil || c.cfg.RunLedger != nil || c.cfg.Evidence != nil || c.cfg.LifecycleObserver != nil {
		var err error
		inputDigest, err = c.modelInputDigest(ctx, stepID, req)
		if err != nil {
			return nil, fmt.Errorf("agentloop: digest model request: %w", err)
		}
	}
	blockedResult, blocked, err := c.replayBlockedModelStep(ctx, stepID, inputDigest, req.Model, round, stepKind)
	if blocked {
		if result != nil {
			result.ModelRequests++
		}
		appendModelExecutionIdentity(result, blockedResult)
		return blockedResult, err
	}
	if err != nil {
		return nil, err
	}
	step, replay, err := c.beginStep(ctx, stepID, stepKind, inputDigest)
	if err != nil {
		return nil, err
	}
	planned := modelStepPayload(stepID, step.Attempt, inputDigest, req.Model, round, "")
	planned["phase"] = stepKind
	if replay {
		if result != nil {
			// Count the already-terminal logical request against the same all-in
			// request contract, but do not reserve or dispatch it again.
			result.ModelRequests++
		}
		switch step.Status {
		case runledger.StepCompleted:
			roundResult, err := c.replayModelStep(ctx, stepID, step, planned)
			appendModelExecutionIdentity(result, roundResult)
			return roundResult, err
		case runledger.StepBlocked:
			roundResult, err := c.replayBlockedExecutionStep(ctx, step, inputDigest, req.Model, round, stepKind)
			appendModelExecutionIdentity(result, roundResult)
			return roundResult, err
		default:
			return nil, fmt.Errorf("agentloop: model step %s returned replay for non-terminal status %q", stepID, step.Status)
		}
	}

	spent := resultCostUSD(result)
	synthesisReserve := c.reserveForSynthesis(req, result, stepKind)
	req, reservation, err := c.reserveModelRequest(req, spent+synthesisReserve)
	if err != nil {
		c.failStep(ctx, step, err)
		return nil, err
	}
	req, tokenReservation, err := c.reserveRequestTokens(req)
	if err != nil {
		c.failStep(ctx, step, err)
		return nil, err
	}
	if c.cfg.RequestBudget != nil && req.RetryMode == model.RequestRetryDefault {
		req.RetryMode = model.RequestRetryAccounted
	}
	if c.cfg.RequestBudget != nil && !c.cfg.RequestBudget.acquire() {
		c.cfg.TokenBudget.release(tokenReservation)
		err := &costCeilingError{reason: "review model request budget exhausted"}
		c.failStep(ctx, step, err)
		return nil, err
	}
	requestEvidenceID, _, err := c.recordJSONEvidence(ctx, evidence.KindModelRequest, compactModelRequestEvidence(req, inputDigest, round), stepID, map[string]any{"round": round})
	if err != nil {
		if c.cfg.RequestBudget != nil {
			c.cfg.RequestBudget.release()
		}
		c.cfg.TokenBudget.release(tokenReservation)
		c.failStep(ctx, step, err)
		return nil, err
	}
	planned = modelStepPayload(stepID, step.Attempt, inputDigest, req.Model, round, requestEvidenceID)
	planned["phase"] = stepKind
	planned["tool_schema_count"] = len(req.Tools)
	if c.cfg.MaxCostUSD > 0 {
		planned["estimated_prompt_tokens"] = reservation.inputTokens
		planned["reserved_completion_tokens"] = reservation.outputTokens
		planned["reserved_cost_usd"] = reservation.envelopeUSD
		planned["remaining_cost_usd"] = reservation.remainingUSD
		if synthesisReserve > 0 {
			planned["synthesis_reserve_usd"] = synthesisReserve
		}
	}
	c.recordEvent(ctx, runledger.EventModelRequestPlanned, planned)
	if err := c.markStepDispatched(ctx, step); err != nil {
		c.cfg.RequestBudget.release()
		c.cfg.TokenBudget.release(tokenReservation)
		return nil, err
	}
	if result != nil {
		result.ModelRequests++
	}
	roundResult, err := c.callAndRecordModelStep(ctx, req, reservation, step, inputDigest, planned, round, stepKind, useContinuation)
	if c.cfg.TokenBudget != nil {
		switch {
		case roundResult != nil && roundResult.response != nil:
			roundResult.tokenBudgetErr = c.cfg.TokenBudget.settle(tokenReservation, roundResult.response.Usage)
		case model.IsRateLimitRejection(err):
			c.cfg.TokenBudget.release(tokenReservation)
		}
	}
	appendModelExecutionIdentity(result, roundResult)
	return roundResult, err
}

func (c *Controller) reserveForSynthesis(req model.ChatRequest, result *Result, stepKind string) float64 {
	if c.cfg.MaxCostUSD <= 0 || !c.cfg.FinalizeOnStop || result == nil || result.ToolCalls == 0 || stepKind != "model" || !requestOffersTools(req) {
		return 0
	}
	// Protect a short, tools-disabled answer before spending more on exploration.
	// Reprice against the latest evidence each round rather than holding a fixed
	// percentage of the original cap.
	const synthesisOutputTokens = 512
	allowance := synthesisOutputTokens
	if explicit := explicitRequestOutputAllowance(req); explicit > 0 {
		allowance = min(allowance, explicit)
	}
	synthesis := withLowReasoningEffort(c.prepareFinalizationRequest(req, "the review budget leaves one final synthesis request", nil))
	quote, err := c.priceCostBoundedCandidate(synthesis, allowance)
	if err != nil {
		return 0
	}
	return quote.envelopeUSD
}

func appendModelExecutionIdentity(result *Result, roundResult *modelRoundResult) {
	if result == nil || roundResult == nil {
		return
	}
	if roundResult.response != nil {
		result.ModelExecutions = append(result.ModelExecutions, responseExecutionIdentities(roundResult.response)...)
		return
	}
	if roundResult.identity != nil {
		result.ModelExecutions = append(result.ModelExecutions, *roundResult.identity)
	}
}

func cloneModelExecutionIdentities(input []model.ExecutionIdentity) []model.ExecutionIdentity {
	if input == nil {
		return nil
	}
	out := make([]model.ExecutionIdentity, len(input))
	copy(out, input)
	return out
}

func modelExecutionIdentitiesForResult(input []model.ExecutionIdentity) []model.ExecutionIdentity {
	if input == nil {
		return []model.ExecutionIdentity{}
	}
	return cloneModelExecutionIdentities(input)
}

func resultCostUSD(result *Result) float64 {
	if result == nil {
		return 0
	}
	return result.CostUSD
}

func (c *Controller) projectedModelRequest(ctx context.Context, round int) (model.ChatRequest, int, bool, error) {
	req, err := c.cfg.BuildRequest(ctx, round)
	if err != nil {
		return model.ChatRequest{}, 0, false, fmt.Errorf("agentloop: build request: %w", err)
	}
	if c.reasoningRelief {
		req = withLowReasoningEffort(req)
	}
	contextWindow := 0
	if c.cfg.ContextWindow != nil {
		contextWindow = c.cfg.ContextWindow(req.Model)
	}
	useContinuation := c.cfg.Continuation != nil && c.cfg.ContinuationEligible != nil && c.cfg.ContinuationEligible(req.Model)
	providerID := ""
	if useContinuation && c.cfg.ProviderID != nil {
		providerID = c.cfg.ProviderID(req.Model)
	}
	if c.graceVerificationRound {
		req.Tools = filterVerificationTools(req.Tools)
		req.Messages = append(req.Messages, model.Message{Role: "user", Content: "Final verification window before synthesis: only verification tools remain available. Run verification on your latest workspace changes now."})
	}
	req = ProjectForContinuation(req, contextWindow, c.cfg.Continuation, providerID, useContinuation)
	return req, contextWindow, useContinuation, nil
}

func modelStepPayload(stepID string, attempt int, inputDigest, modelID string, round int, requestEvidenceID string) map[string]any {
	payload := stepPayload(stepID, attempt, inputDigest)
	payload["model"] = modelID
	payload["round"] = round
	if requestEvidenceID != "" {
		payload["request_evidence_id"] = requestEvidenceID
	}
	return payload
}

func (c *Controller) replayBlockedModelStep(ctx context.Context, stepID, inputDigest, modelID string, round int, stepKind string) (*modelRoundResult, bool, error) {
	if c == nil || c.cfg.StepJournal == nil {
		return nil, false, nil
	}
	step, err := c.cfg.StepJournal.GetStep(ctx, c.cfg.RunID, stepID)
	if errors.Is(err, runledger.ErrStepNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("agentloop: inspect model step %s before retry: %w", stepID, err)
	}
	if step.Status != runledger.StepBlocked {
		return nil, false, nil
	}
	roundResult, replayErr := c.replayBlockedExecutionStep(ctx, step, inputDigest, modelID, round, stepKind)
	return roundResult, true, replayErr
}

func (c *Controller) replayBlockedExecutionStep(ctx context.Context, step runledger.ExecutionStep, inputDigest, modelID string, round int, stepKind string) (*modelRoundResult, error) {
	stepID := step.StepID
	if step.InputDigest != "" && inputDigest != "" && step.InputDigest != inputDigest {
		return nil, fmt.Errorf("agentloop: execution step %s input digest changed", stepID)
	}
	if !strings.HasPrefix(step.Error, blockedModelStepErrorPrefix) {
		return nil, runledger.RecoveryErrorForStep(step)
	}
	marker, err := modelstep.ValidateBlockedStep(step)
	if err != nil {
		return nil, fmt.Errorf("agentloop: validate retry block for model step %s: %w", stepID, err)
	}
	roundResult := &modelRoundResult{
		partial:       true,
		providerError: marker.ProviderError,
	}
	replayErr := errors.Join(errors.New(marker.ProviderError), errors.New(marker.DurabilityError))
	evidenceID := marker.ResponseEvidenceID
	var object *evidence.Object
	if evidenceID != "" {
		if c.cfg.Evidence == nil {
			return roundResult, errors.Join(replayErr, fmt.Errorf("agentloop: evidence store is required to replay %s", evidenceID))
		} else {
			obj, loadErr := c.cfg.Evidence.Get(ctx, evidenceID)
			if loadErr != nil {
				return roundResult, errors.Join(replayErr, fmt.Errorf("agentloop: load retry-blocked evidence %s: %w", evidenceID, loadErr))
			}
			object = &obj
		}
	}
	blocked, err := modelstep.ValidateBlockedReplay(step, object)
	if err != nil {
		return roundResult, errors.Join(replayErr, fmt.Errorf("agentloop: validate retry-blocked model step %s: %w", stepID, err))
	}
	if blocked.Response != nil {
		roundResult.response = blocked.Response.Response
		roundResult.chargedCostUSD = blocked.Response.ChargedCostUSD
		roundResult.costRecorded = blocked.Response.CostRecorded
		roundResult.pricingError = blocked.Response.PricingError
		roundResult.identity = responseExecutionIdentity(blocked.Response.Response)
		roundResult.responseToolOfferKnown = blocked.Response.ResponseToolsOffered != nil
		if blocked.Response.ResponseToolsOffered != nil {
			roundResult.responseToolsOffered = *blocked.Response.ResponseToolsOffered
		}
	}
	payload := modelStepPayload(stepID, step.Attempt, inputDigest, modelID, round, "")
	payload["phase"] = stepKind
	payload["replayed"] = true
	payload["retry_blocked"] = true
	payload["provider_error"] = roundResult.providerError
	if evidenceID != "" {
		payload["response_evidence_id"] = evidenceID
	}
	addExecutionIdentityPayload(payload, roundResult.identity)
	c.recordEventWithEvidence(ctx, runledger.EventModelRequestReplayed, payload, evidenceIDs(evidenceID))
	return roundResult, replayErr
}

func (c *Controller) blockModelStepRetry(ctx context.Context, step runledger.ExecutionStep, providerError string, durabilityErr error, responseEvidenceID, outputDigest string) error {
	if c == nil || c.cfg.StepJournal == nil || providerError == "" {
		return nil
	}
	record := blockedModelStepRecord{
		Version:            modelstep.BlockedMarkerVersion,
		Incomplete:         true,
		ProviderError:      providerError,
		DurabilityError:    modelstep.NormalizeError(durabilityErr),
		ResponseEvidenceID: strings.TrimSpace(responseEvidenceID),
		OutputDigest:       strings.TrimSpace(outputDigest),
	}
	failure, err := modelstep.EncodeBlockedMarker(record)
	if err != nil {
		return fmt.Errorf("agentloop: encode retry block for model step %s: %w", step.StepID, err)
	}
	if err := c.cfg.StepJournal.BlockStep(ctx, step, failure, record.ResponseEvidenceID, record.OutputDigest, time.Now().UTC()); err != nil {
		return fmt.Errorf("agentloop: terminally block model step %s: %w", step.StepID, err)
	}
	return nil
}

func (c *Controller) replayModelStep(ctx context.Context, stepID string, step runledger.ExecutionStep, payload map[string]any) (*modelRoundResult, error) {
	if step.OutputEvidenceID == "" {
		return nil, fmt.Errorf("agentloop: completed model step %s has no response evidence", stepID)
	}
	if c == nil || c.cfg.Evidence == nil {
		return nil, fmt.Errorf("agentloop: evidence store is required to replay %s", step.OutputEvidenceID)
	}
	obj, err := c.cfg.Evidence.Get(ctx, step.OutputEvidenceID)
	if err != nil {
		return nil, fmt.Errorf("agentloop: load replay evidence %s: %w", step.OutputEvidenceID, err)
	}
	decoded, err := modelstep.ValidateResponseEvidence(step.OutputEvidenceID, step.OutputDigest, obj)
	if err != nil {
		return nil, fmt.Errorf("agentloop: validate replay evidence %s: %w", step.OutputEvidenceID, err)
	}
	payload["replayed"] = true
	payload["response_evidence_id"] = step.OutputEvidenceID
	if decoded.CostRecorded {
		payload[modelResponseCostMetadataKey] = decoded.ChargedCostUSD
	}
	identity := responseExecutionIdentity(decoded.Response)
	addExecutionIdentityPayload(payload, identity)
	c.recordEventWithEvidence(ctx, runledger.EventModelRequestReplayed, payload, []string{step.OutputEvidenceID})
	roundResult := &modelRoundResult{
		response:               decoded.Response,
		chargedCostUSD:         decoded.ChargedCostUSD,
		costRecorded:           decoded.CostRecorded,
		pricingError:           decoded.PricingError,
		partial:                decoded.Partial,
		partialRetryable:       decoded.PartialRetryable,
		providerError:          decoded.ProviderError,
		identity:               identity,
		responseToolOfferKnown: decoded.ResponseToolsOffered != nil,
	}
	if decoded.ResponseToolsOffered != nil {
		roundResult.responseToolsOffered = *decoded.ResponseToolsOffered
	}
	return roundResult, nil
}

func (c *Controller) callAndRecordModelStep(ctx context.Context, req model.ChatRequest, reservation modelCostReservation, step runledger.ExecutionStep, inputDigest string, planned map[string]any, round int, stepKind string, useContinuation bool) (*modelRoundResult, error) {
	c.recordEvent(ctx, runledger.EventModelRequestStarted, planned)
	var response *model.ChatResponse
	var callErr error
	responseToolsOffered := requestOffersTools(req)
	var trackedSink *trackingStreamSink
	var dispatchSink StreamSink
	if c.cfg.StreamSink != nil {
		trackedSink = &trackingStreamSink{inner: c.cfg.StreamSink}
		dispatchSink = trackedSink
	}
	if c.cfg.Intervention != nil {
		dispatchSink = interventionStream{guard: c.cfg.Intervention, next: dispatchSink}
	}
	call := ModelDispatchCall{
		Request: req, UseContinuation: useContinuation,
		RunID: c.cfg.RunID, TaskID: c.cfg.TaskID, TurnID: c.cfg.TurnID,
		StepID: step.StepID, Kind: stepKind, Round: round,
		StreamSink: dispatchSink,
	}
	if offerAware, ok := c.cfg.CallModel.(ResponseToolOfferModelCaller); ok {
		response, responseToolsOffered, callErr = offerAware.CallWithResponseToolOffer(ctx, call)
	} else if streaming, ok := c.cfg.CallModel.(StreamingModelCaller); ok && dispatchSink != nil {
		response, callErr = streaming.CallStream(ctx, call, dispatchSink)
	} else if contextual, ok := c.cfg.CallModel.(ContextualModelCaller); ok {
		response, callErr = contextual.CallWithContext(ctx, call)
	} else {
		response, callErr = c.cfg.CallModel.Call(ctx, req, useContinuation)
	}
	if trackedSink != nil && !trackedSink.emitted.Load() && response != nil {
		emitCompletedStreamDelta(trackedSink, call, response)
	}
	persistedProviderError := modelstep.NormalizeError(callErr)
	if callErr != nil && response == nil {
		blockErr := c.blockDispatchedStep(ctx, step, callErr, "", "")
		failed := modelStepPayload(step.StepID, step.Attempt, inputDigest, req.Model, round, "")
		failed["phase"] = stepKind
		failed["error"] = persistedProviderError
		c.recordEvent(ctx, runledger.EventModelRequestFailed, failed)
		return nil, errors.Join(callErr, blockErr)
	}
	if response == nil {
		err := fmt.Errorf("agentloop: model caller returned a nil response")
		blockErr := c.blockDispatchedStep(ctx, step, err, "", "")
		failed := modelStepPayload(step.StepID, step.Attempt, inputDigest, req.Model, round, "")
		failed["phase"] = stepKind
		failed["error"] = err.Error()
		c.recordEvent(ctx, runledger.EventModelRequestFailed, failed)
		return nil, errors.Join(err, blockErr)
	}
	chargedCostUSD := 0.0
	costRecorded := false
	reservationCharged := false
	pricingError := ""
	if c.cfg.CostForUsage != nil {
		if c.shouldChargeModelReservation(response, reservation) {
			// The request was admitted against this conservative envelope before
			// dispatch. When a compatible provider omits usage, charging the full
			// reservation keeps the ceiling fail-closed without discarding a
			// completed response merely because exact accounting is unavailable.
			chargedCostUSD = reservation.envelopeUSD
			costRecorded = true
			reservationCharged = true
		} else {
			var priceErr error
			chargedCostUSD, priceErr = c.priceUsage(response.Usage)
			if priceErr != nil {
				// The provider response already exists and may have incurred cost.
				// Persist both it and the pricing failure as a completed logical step
				// so retry fails closed without buying the response again.
				pricingError = modelstep.NormalizeError(priceErr)
				chargedCostUSD = 0
			} else {
				costRecorded = true
			}
		}
	}
	// Native agents may have performed effects inside the provider call.
	// Only retry API responses whose incomplete tools have not been dispatched.
	// An adapter that records its own attempts retains retry ownership.
	partialRetryable := ctx.Err() == nil && transientPartialResponseError(callErr) && len(response.ExecutionEvidence) == 0 && len(response.AttemptEvidence) == 0 && !isNativeCLIProvider(req.Model, c.cfg.ProviderID, response.ExecutionIdentity)
	responseEnvelope := modelResponseEvidenceEnvelope{
		Version:              modelResponseEvidenceVersion,
		Response:             response,
		ResponseToolsOffered: &responseToolsOffered,
		ChargedCostUSD:       chargedCostUSD,
		CostRecorded:         costRecorded,
		PricingError:         pricingError,
		Partial:              callErr != nil,
		PartialRetryable:     partialRetryable,
	}
	if callErr != nil {
		responseEnvelope.ProviderError = persistedProviderError
	}
	roundResult := &modelRoundResult{
		response:               response,
		chargedCostUSD:         chargedCostUSD,
		costRecorded:           costRecorded,
		pricingError:           pricingError,
		partial:                callErr != nil,
		identity:               responseExecutionIdentity(response),
		responseToolOfferKnown: true,
		responseToolsOffered:   responseToolsOffered,
	}
	if callErr != nil {
		// Keep callErr itself raw in the returned error chain for internal
		// classification/retry logic. Result, lifecycle, durable, and ACP-facing
		// projections receive only this bounded/redacted form.
		roundResult.providerError = persistedProviderError
	}
	responseBody, err := modelstep.EncodeResponse(responseEnvelope)
	if err != nil {
		if callErr == nil {
			return roundResult, errors.Join(err, c.blockDispatchedStep(ctx, step, err, "", ""))
		}
		blockErr := c.blockModelStepRetry(ctx, step, persistedProviderError, err, "", "")
		return roundResult, errors.Join(callErr, err, blockErr)
	}
	responseEvidenceID, outputDigest, err := c.recordEvidenceBody(ctx, evidence.KindModelResponse, responseBody, step.StepID, map[string]any{
		"round": round,
		"model": req.Model,
	})
	if err != nil {
		if callErr == nil {
			return roundResult, errors.Join(err, c.blockDispatchedStep(ctx, step, err, "", ""))
		}
		blockErr := c.blockModelStepRetry(ctx, step, persistedProviderError, err, responseEvidenceID, outputDigest)
		return roundResult, errors.Join(callErr, err, blockErr)
	}
	if err := c.completeStep(ctx, step, responseEvidenceID, outputDigest); err != nil {
		if callErr == nil {
			return roundResult, errors.Join(err, c.blockDispatchedStep(ctx, step, err, responseEvidenceID, outputDigest))
		}
		blockErr := c.blockModelStepRetry(ctx, step, persistedProviderError, err, responseEvidenceID, outputDigest)
		return roundResult, errors.Join(callErr, err, blockErr)
	}
	roundResult.partialRetryable = responseEnvelope.PartialRetryable
	completed := modelStepPayload(step.StepID, step.Attempt, inputDigest, req.Model, round, "")
	completed["phase"] = stepKind
	completed["prompt_tokens"] = response.Usage.PromptTokens
	completed["completion_tokens"] = response.Usage.CompletionTokens
	for _, key := range []string{"estimated_prompt_tokens", "tool_schema_count"} {
		if value, ok := planned[key]; ok {
			completed[key] = value
		}
	}
	if details := response.Usage.PromptTokensDetails; details != nil {
		completed["cached_prompt_tokens"] = details.CachedTokens
	}
	completed["cache_write_tokens"] = response.Usage.CacheWrites()
	completed["cache_write_1h_tokens"] = response.Usage.CacheWrite1hTokens
	if details := response.Usage.CompletionTokenDetails; details != nil {
		completed["reasoning_tokens"] = details.ReasoningTokens
	}
	// usage_present distinguishes a response that never carried a usage
	// object (an OpenRouter early-200 transport failure shell) from one
	// with an honest, literally-zero usage object -- both otherwise render
	// as 0/0/0 above.
	completed["usage_present"] = response.UsagePresent
	completed["usage_estimated"] = response.Usage.Estimated
	if choice := firstResponseChoice(response); choice != nil && choice.NativeFinishReason != "" {
		completed["native_finish_reason"] = choice.NativeFinishReason
	}
	if costRecorded {
		completed[modelResponseCostMetadataKey] = chargedCostUSD
	}
	if reservationCharged {
		completed["cost_basis"] = "reserved_envelope"
	}
	if pricingError != "" {
		completed["pricing_error"] = pricingError
	}
	if responseEnvelope.Partial {
		completed["partial"] = true
		completed["provider_error"] = responseEnvelope.ProviderError
	}
	if responseEvidenceID != "" {
		completed["response_evidence_id"] = responseEvidenceID
	}
	addExecutionIdentityPayload(completed, roundResult.identity)
	eventType := runledger.EventModelRequestCompleted
	if responseEnvelope.Partial {
		eventType = runledger.EventModelRequestFailed
	}
	c.recordEventWithEvidence(ctx, eventType, completed, evidenceIDs(responseEvidenceID))
	return roundResult, callErr
}

func isNativeCLIProvider(modelID string, providerLookup func(string) string, identity *model.ExecutionIdentity) bool {
	for _, provider := range []string{"codex", "agy"} {
		if modelID == provider || strings.HasPrefix(modelID, provider+"/") {
			return true
		}
	}
	if providerLookup != nil {
		switch providerLookup(modelID) {
		case "codex", "agy":
			return true
		}
	}
	if identity != nil {
		switch identity.ProviderID {
		case "codex", "agy":
			return true
		}
	}
	return false
}

func responseExecutionIdentity(response *model.ChatResponse) *model.ExecutionIdentity {
	if response == nil || response.ExecutionIdentity == nil {
		return nil
	}
	identity := *response.ExecutionIdentity
	if identity == (model.ExecutionIdentity{}) {
		return nil
	}
	return &identity
}

func responseExecutionIdentities(response *model.ChatResponse) []model.ExecutionIdentity {
	if response == nil {
		return nil
	}
	out := make([]model.ExecutionIdentity, 0, len(response.AttemptEvidence)+1)
	for _, attempt := range response.AttemptEvidence {
		if attempt.ExecutionIdentity == nil {
			out = append(out, model.ExecutionIdentity{})
			continue
		}
		out = append(out, *attempt.ExecutionIdentity)
	}
	if identity := responseExecutionIdentity(response); identity != nil {
		if len(out) == 0 || out[len(out)-1] != *identity {
			out = append(out, *identity)
		}
	}
	if len(out) == 0 {
		out = append(out, model.ExecutionIdentity{})
	}
	return out
}

func addExecutionIdentityPayload(payload map[string]any, identity *model.ExecutionIdentity) {
	if payload == nil || identity == nil || *identity == (model.ExecutionIdentity{}) {
		return
	}
	if identity.RequestedModel != "" {
		payload["requested_model"] = identity.RequestedModel
	}
	if identity.SelectedModel != "" {
		payload["selected_model"] = identity.SelectedModel
	}
	if identity.ProviderID != "" {
		payload["provider_id"] = identity.ProviderID
	}
	if identity.ResponseModel != "" {
		payload["response_model"] = identity.ResponseModel
	}
	if identity.ResponseID != "" {
		payload["response_id"] = identity.ResponseID
	}
	if identity.Conflicted {
		payload["execution_identity_conflicted"] = true
	}
}

func (c *Controller) shouldChargeModelReservation(response *model.ChatResponse, reservation modelCostReservation) bool {
	if c == nil || c.cfg.MaxCostUSD <= 0 || reservation.remainingUSD <= 0 || response == nil || response.UsagePresent {
		return false
	}
	usage := response.Usage
	return usage.Estimated || (usage.PromptTokens == 0 && usage.CompletionTokens == 0 && usage.TotalTokens == 0)
}

// toolRoundState keeps the durable state for one batch of model-requested
// tools. It remains private because callers only need the Controller's turn
// result; keeping the bookkeeping together makes replay and dispatch order
// explicit without leaking a second orchestration API.
type toolRoundState struct {
	firstIndex     int
	batchSize      int
	priorStop      bool
	calls          []model.ToolCall
	steps          []runledger.ExecutionStep
	outcomes       []ToolOutcome
	replayed       []bool
	known          []bool
	pendingCalls   []model.ToolCall
	pendingIndexes []int
	records        []map[string]any
}

func newToolRoundState(calls []model.ToolCall) *toolRoundState {
	return &toolRoundState{
		calls:          calls,
		batchSize:      len(calls),
		steps:          make([]runledger.ExecutionStep, len(calls)),
		outcomes:       make([]ToolOutcome, len(calls)),
		replayed:       make([]bool, len(calls)),
		known:          make([]bool, len(calls)),
		pendingCalls:   make([]model.ToolCall, 0, len(calls)),
		pendingIndexes: make([]int, 0, len(calls)),
		records:        make([]map[string]any, len(calls)),
	}
}

func (s *toolRoundState) knownOutcomeCount() int {
	if s == nil {
		return 0
	}
	count := 0
	for _, known := range s.known {
		if known {
			count++
		}
	}
	return count
}

func (c *Controller) prepareToolRound(ctx context.Context, state *toolRoundState, round int) error {
	for index := range state.calls {
		if err := c.prepareToolStep(ctx, state, round, index); err != nil {
			var replayErrs []error
			for replayIndex := 0; replayIndex < index; replayIndex++ {
				if !state.replayed[replayIndex] {
					continue
				}
				if replayErr := c.replayToolStep(ctx, state, replayIndex); replayErr != nil {
					replayErrs = append(replayErrs, replayErr)
				}
			}
			return errors.Join(append([]error{err}, replayErrs...)...)
		}
	}
	c.recordEvent(ctx, runledger.EventToolRequested, map[string]any{
		"count":      len(state.calls),
		"round":      round,
		"call_steps": state.records,
	})
	for index := range state.calls {
		if state.replayed[index] {
			if err := c.replayToolStep(ctx, state, index); err != nil {
				return err
			}
			continue
		}
		c.recordEvent(ctx, runledger.EventToolStarted, state.records[index])
	}
	return nil
}

func (c *Controller) appendUnresolvedToolMessages(state *toolRoundState, content string) {
	if c == nil || c.cfg.History == nil || state == nil {
		return
	}
	for index, call := range state.calls {
		if state.known[index] {
			continue
		}
		c.cfg.History.Append(model.Message{
			Role:       "tool",
			ToolCallID: call.ID,
			Name:       call.Function.Name,
			Content:    content,
		})
	}
}

func (c *Controller) prepareToolStep(ctx context.Context, state *toolRoundState, round, index int) error {
	call := state.calls[index]
	stepID := StableStepID(c.cfg.RunID, c.cfg.TaskID, c.cfg.TurnID, round, "tool", state.firstIndex+index)
	inputDigest, err := jsonDigest(call)
	if err != nil {
		return fmt.Errorf("agentloop: digest tool request: %w", err)
	}
	requestEvidenceID, _, err := c.recordJSONEvidence(ctx, evidence.KindToolRequest, call, stepID, map[string]any{"round": round, "tool": call.Function.Name})
	if err != nil {
		return err
	}
	step, replay, err := c.beginStep(ctx, stepID, "tool", inputDigest)
	if err != nil {
		return err
	}
	state.steps[index] = step
	record := stepPayload(stepID, step.Attempt, inputDigest)
	record["tool"] = call.Function.Name
	record["call_id"] = call.ID
	if requestEvidenceID != "" {
		record["request_evidence_id"] = requestEvidenceID
	}
	state.records[index] = record
	if replay {
		if step.Status == runledger.StepBlocked {
			return runledger.RecoveryErrorForStep(step)
		}
		if step.Status != runledger.StepCompleted {
			return fmt.Errorf("agentloop: tool step %s returned replay for terminal status %q", stepID, step.Status)
		}
		state.replayed[index] = true
		return nil
	}
	state.pendingCalls = append(state.pendingCalls, call)
	state.pendingIndexes = append(state.pendingIndexes, index)
	return nil
}

func (c *Controller) replayToolStep(ctx context.Context, state *toolRoundState, index int) error {
	step := state.steps[index]
	if step.OutputEvidenceID == "" {
		return fmt.Errorf("agentloop: completed tool step %s has no result evidence", step.StepID)
	}
	if err := c.loadJSONEvidence(ctx, step.OutputEvidenceID, &state.outcomes[index]); err != nil {
		return err
	}
	state.outcomes[index].EvidenceID = step.OutputEvidenceID
	state.replayed[index] = true
	state.known[index] = true
	record := state.records[index]
	record["replayed"] = true
	record["output_evidence_id"] = step.OutputEvidenceID
	c.recordEventWithEvidence(ctx, runledger.EventToolReplayed, record, []string{step.OutputEvidenceID})
	return nil
}

func (c *Controller) dispatchToolRound(ctx context.Context, state *toolRoundState, round int) error {
	if len(state.pendingCalls) == 0 {
		return nil
	}
	if c.cfg.DispatchTools == nil {
		return fmt.Errorf("agentloop: model requested tools but no ToolDispatcher is configured")
	}
	for _, index := range state.pendingIndexes {
		if err := c.markStepDispatched(ctx, state.steps[index]); err != nil {
			return err
		}
	}
	pendingOutcomes, dispatchErr := c.dispatchPendingTools(ctx, state, round)
	// Once Dispatch reports outcomes, external effects may already exist. Give
	// their receipts a short cleanup window that cannot be cut off by a caller
	// cancellation racing with this handoff.
	journalCtx, journalCancel := context.WithTimeout(context.WithoutCancel(ctx), partialDispatchJournalTimeout)
	defer journalCancel()
	resolved := min(len(pendingOutcomes), len(state.pendingIndexes))
	for position := 0; position < resolved; position++ {
		index := state.pendingIndexes[position]
		state.outcomes[index] = pendingOutcomes[position]
		if err := c.persistToolOutcome(journalCtx, state, round, index); err != nil {
			return errors.Join(err, c.blockPendingToolSteps(journalCtx, state, position+1, err))
		}
	}
	if dispatchErr != nil {
		return errors.Join(dispatchErr, c.blockPendingToolSteps(journalCtx, state, resolved, dispatchErr))
	}
	if len(pendingOutcomes) != len(state.pendingIndexes) {
		err := fmt.Errorf("agentloop: tool dispatcher returned %d outcomes for %d calls", len(pendingOutcomes), len(state.pendingIndexes))
		return errors.Join(err, c.blockPendingToolSteps(journalCtx, state, resolved, err))
	}
	return nil
}

func (c *Controller) dispatchPendingTools(ctx context.Context, state *toolRoundState, round int) ([]ToolOutcome, error) {
	if c.cfg.Evidence != nil {
		ctx = evidence.WithCommandOutputScope(ctx, evidence.CommandOutputScope{
			Store: c.cfg.Evidence, RunID: c.cfg.RunID, SessionID: c.cfg.SessionID, TaskID: c.cfg.TaskID,
		})
	}
	if contextual, ok := c.cfg.DispatchTools.(ContextualToolDispatcher); ok {
		calls := make([]ToolDispatchCall, len(state.pendingIndexes))
		for position, index := range state.pendingIndexes {
			call := state.calls[index]
			stepID := state.steps[index].StepID
			calls[position] = ToolDispatchCall{
				Call:               call,
				ProviderToolCallID: call.ID,
				ApprovalID:         StableApprovalID(c.cfg.RunID, c.cfg.TaskID, c.cfg.TurnID, stepID, round, state.firstIndex+index),
				RunID:              c.cfg.RunID,
				TaskID:             c.cfg.TaskID,
				TurnID:             c.cfg.TurnID,
				StepID:             stepID,
				Round:              round,
				ToolIndex:          state.firstIndex + index,
			}
		}
		return contextual.DispatchWithContext(ctx, calls)
	}
	return c.cfg.DispatchTools.Dispatch(ctx, state.pendingCalls)
}

func (c *Controller) blockPendingToolSteps(ctx context.Context, state *toolRoundState, start int, dispatchErr error) error {
	var blockErrors []error
	for _, index := range state.pendingIndexes[start:] {
		blockErrors = append(blockErrors, c.blockDispatchedStep(ctx, state.steps[index], dispatchErr, "", ""))
		failed := state.records[index]
		failed["error"] = modelstep.NormalizeError(dispatchErr)
		c.recordEvent(ctx, runledger.EventToolFailed, failed)
	}
	return errors.Join(blockErrors...)
}

func (c *Controller) persistToolOutcome(ctx context.Context, state *toolRoundState, round, index int) error {
	call := state.calls[index]
	step := state.steps[index]
	outcome := state.outcomes[index]
	outputEvidenceID, outputDigest, err := c.recordJSONEvidence(ctx, evidence.KindToolResult, outcome, step.StepID, map[string]any{
		"round": round,
		"tool":  call.Function.Name,
	})
	if err != nil {
		return errors.Join(err, c.blockDispatchedStep(ctx, step, err, "", ""))
	}
	outcome.EvidenceID = outputEvidenceID
	state.outcomes[index] = outcome
	record := state.records[index]
	record["effect_class"] = outcome.EffectClass
	record["success"] = outcome.Success
	if !outcome.Success {
		errorText, stderr := normalizedToolFailure(outcome)
		record["error"] = errorText
		if stderr != "" {
			record["stderr"] = stderr
		}
	}
	record["state_observed"] = outcome.StateObserved
	record["state_changed"] = outcome.StateChanged
	record["state_observation_failed"] = outcome.StateObservationFailed
	if outcome.StateObservationError != "" {
		record["state_observation_error"] = outcome.StateObservationError
	}
	record["verification_observed"] = outcome.VerificationObserved
	record["verification_passed"] = outcome.VerificationPassed
	if outcome.VerificationUnavailable {
		record["verification_unavailable"] = true
		record["verification_unavailable_reason"] = modelstep.NormalizeErrorText(outcome.VerificationUnavailableReason)
	}
	record["yield_observed"] = outcome.YieldObserved
	if outcome.YieldObserved {
		record["yield_count"] = outcome.YieldCount
		record["yield_unit"] = outcome.YieldUnit
	}
	if outputEvidenceID != "" {
		record["output_evidence_id"] = outputEvidenceID
	}
	if err := c.completeStep(ctx, step, outputEvidenceID, outputDigest); err != nil {
		return errors.Join(err, c.blockDispatchedStep(ctx, step, err, outputEvidenceID, outputDigest))
	}
	state.known[index] = true
	if outcome.Success {
		c.recordEventWithEvidence(ctx, runledger.EventToolCompleted, record, evidenceIDs(outputEvidenceID))
		return nil
	}
	c.recordEventWithEvidence(ctx, runledger.EventToolFailed, record, evidenceIDs(outputEvidenceID))
	return nil
}

func normalizedToolFailure(outcome ToolOutcome) (string, string) {
	errorText := strings.TrimSpace(outcome.Error)
	stderr := strings.TrimSpace(outcome.Stderr)
	if errorText == "" {
		content := strings.TrimSpace(outcome.Content)
		if strings.HasPrefix(strings.ToLower(content), "error:") {
			errorText = strings.TrimSpace(content[len("error:"):])
		} else {
			for _, line := range strings.Split(content, "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(strings.ToLower(line), "error:") {
					errorText = strings.TrimSpace(line[len("error:"):])
					break
				}
			}
		}
	}
	if errorText == "" {
		errorText = "tool reported an unsuccessful result"
	}
	return modelstep.NormalizeErrorText(errorText), modelstep.NormalizeErrorText(stderr)
}

func (c *Controller) observeToolRound(ctx context.Context, state *toolRoundState, progress *progressTracker) (Decision, error) {
	var stopDecision Decision
	var observerErrs []error
	if state == nil {
		return stopDecision, nil
	}
	for index, call := range state.calls {
		if !state.known[index] {
			continue
		}
		outcome := state.outcomes[index]
		progress.Observe(call.Function.Name, outcome)
		if c.cfg.ObserveToolOutcome != nil {
			if err := c.cfg.ObserveToolOutcome(ctx, call, outcome, state.replayed[index]); err != nil {
				observerErrs = append(observerErrs, fmt.Errorf("agentloop: observe tool %s outcome: %w", call.Function.Name, err))
			}
		}
		content := outcome.Content
		progressDecision := c.cfg.Governor.ObserveProgress(outcome.EffectClass, outcome.Success, outcome.StateObserved, outcome.StateChanged)
		decision := c.cfg.Governor.Observe(call.Function.Name, call.Function.Arguments, content, outcome.Success)
		verificationDecision := c.cfg.Governor.ObserveVerification(call.Function.Name, call.Function.Arguments, outcome)
		if !decision.Stop && (verificationDecision.Stop || strings.TrimSpace(decision.Nudge) == "") {
			decision = verificationDecision
		}
		decision = mergeGovernorDecisions(decision, progressDecision)
		if strings.TrimSpace(decision.Nudge) != "" {
			content += "\n\n" + decision.Nudge
		}
		if outcome.VerificationUnavailable || (outcome.VerificationObserved && !outcome.VerificationPassed) {
			if contract, enabled := c.completionContract(); enabled && contract.MaxContinuations > 0 {
				if nudge := contract.verificationNudge(progress.Snapshot(), outcome.VerificationUnavailable); nudge != "" {
					content += "\n\n" + nudge
				}
			}
		}
		if state.firstIndex+index == state.batchSize-1 && !state.priorStop && !decision.Stop && !stopDecision.Stop {
			if remaining := c.cfg.Governor.RemainingToolCalls(); remaining >= 1 && remaining <= 3 {
				content += fmt.Sprintf("\n\nHarness budget: %d tool calls remain. Reserve enough for any required verification after your last edit; report unverified work as incomplete.", remaining)
				if contract, enabled := c.completionContract(); enabled {
					if err := contract.evaluate(progress.Snapshot()); err != nil {
						content += "\nCompletion evidence: " + PresentIncompleteResult(err).Reason
					}
				}
			}
		}
		if c.cfg.StepJournal == nil && state.firstIndex+index == state.batchSize-1 && (c.effectiveMaxModelRequests() > 0 || c.cfg.MaxCostUSD > 0) {
			snap := progress.Snapshot()
			maxReq := c.effectiveMaxModelRequests()
			mutationExpected := false
			if contract, enabled := c.completionContract(); enabled && contract.RequireObservableChange {
				mutationExpected = true
			}
			content += formatBudgetFooter(c.totals.modelRequests, maxReq, c.totals.toolCalls+index+1, c.totals.costUSD, c.cfg.MaxCostUSD, snap.StateChangedCalls, snap.LastVerificationPassed)
			content += formatBudgetPacingNudge(c.totals.modelRequests, maxReq, snap.StateChangedCalls, snap.LastVerificationPassed, mutationExpected)
		}
		if c.cfg.History != nil {
			c.cfg.History.Append(model.Message{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Function.Name,
				Content:    content,
			})
		}
		if decision.Stop && !stopDecision.Stop {
			stopDecision = decision
		}
	}
	return stopDecision, errors.Join(observerErrs...)
}

func mergeGovernorDecisions(current, effect Decision) Decision {
	if effect.Stop {
		return effect
	}
	if current.Stop {
		return current
	}
	if strings.TrimSpace(effect.Nudge) == "" {
		return current
	}
	if strings.TrimSpace(current.Nudge) != "" {
		effect.Nudge = current.Nudge + "\n\n" + effect.Nudge
	}
	return effect
}

// consultProgress runs the section-20 progress policy at the end of one
// tool round, records the decision with its trace, and reports whether
// the turn must stop (an applied stop_safety). Every other decision is
// shadow-recorded only; routing them is goal-loop scope.
func (c *Controller) consultProgress(ctx context.Context, result *Result, usage model.Usage, contextWindow int, started time.Time) bool {
	if c.cfg.Progress == nil {
		return false
	}

	state := ProgressState{
		Repetition:                c.cfg.Governor.RepetitionPressure(),
		ToolCalls:                 result.Progress.ToolCalls,
		SuccessfulToolCalls:       result.Progress.SuccessfulToolCalls,
		FailedToolCalls:           result.Progress.FailedToolCalls,
		YieldObservedCalls:        result.Progress.YieldObservedCalls,
		ZeroYieldCalls:            result.Progress.ZeroYieldCalls,
		ConsecutiveZeroYieldCalls: result.Progress.ConsecutiveZeroYieldCalls,
	}
	if c.cfg.MaxCostUSD > 0 {
		state.BudgetSet = true
		state.BudgetRemaining = (c.cfg.MaxCostUSD - result.CostUSD) / c.cfg.MaxCostUSD
	}
	state.EvidenceNovelty, state.EvidenceObserved = c.cfg.Governor.EvidenceNovelty()
	if contextWindow > 0 && usage.PromptTokens > 0 {
		state.Pressure = float64(usage.PromptTokens) / float64(contextWindow)
	}

	decision := c.cfg.Progress.Decide(state, FuseCounters{
		ModelRequests:  result.ModelRequests,
		ToolExecutions: result.ToolCalls,
		Elapsed:        time.Since(started),
		SpentUSD:       result.CostUSD,
	})

	applied := decision.Apply && decision.Decision == DecideStopSafety
	trace := make([]map[string]any, 0, len(decision.Trace))
	for _, step := range decision.Trace {
		trace = append(trace, map[string]any{"rule": step.Rule, "fired": step.Fired})
	}
	c.recordEvent(ctx, runledger.EventControllerDecision, map[string]any{
		"kind":     "progress_policy",
		"decision": string(decision.Decision),
		"reason":   decision.Reason,
		"mode":     c.cfg.Progress.Mode,
		"applied":  applied,
		"trace":    trace,
		"progress": result.Progress,
	})

	if !applied {
		return false
	}
	result.FinishReason = FinishReasonLoopGuard
	result.GuardDecision = Decision{Stop: true, Kind: "emergency_fuse", Reason: decision.Reason}
	result.Content = GuardStopMessage(decision.Reason)
	return true
}

func (c *Controller) recordEvent(ctx context.Context, eventType string, payload map[string]any) {
	c.recordEventWithEvidence(ctx, eventType, payload, nil)
}

func (c *Controller) recordEventWithEvidence(ctx context.Context, eventType string, payload map[string]any, evidenceIDs []string) {
	if c == nil || (c.cfg.RunLedger == nil && c.cfg.LifecycleObserver == nil) {
		return
	}
	payload = normalizedDurableEventPayload(payload)
	timestamp := time.Now().UTC()
	if c.cfg.LifecycleObserver != nil {
		c.emitLifecycle(lifecycleEventFromLedger(eventType, timestamp, payload, evidenceIDs))
	}
	if c.cfg.RunLedger == nil {
		return
	}
	event := runledger.Event{
		Type:        eventType,
		Timestamp:   timestamp,
		SessionID:   c.cfg.SessionID,
		RunID:       c.cfg.RunID,
		TaskID:      c.cfg.TaskID,
		EvidenceIDs: evidenceIDs,
		Payload:     payload,
	}
	if payload != nil {
		event.ModelID, _ = payloadExactString(payload, "model")
		event.ProviderID, _ = payloadExactString(payload, "provider_id")
	}
	_, _ = c.cfg.RunLedger.Append(ctx, event)
}

func normalizedDurableEventPayload(payload map[string]any) map[string]any {
	if payload == nil {
		return nil
	}
	out := make(map[string]any, len(payload))
	for key, value := range payload {
		out[key] = value
	}
	var previous, normalized string
	for _, key := range []string{"error", "stderr", "provider_error", "pricing_error", "reason"} {
		if value, ok := out[key].(string); ok {
			if value == "" || value != previous {
				previous, normalized = value, modelstep.NormalizeErrorText(value)
			}
			out[key] = normalized
		}
	}
	return out
}

func (c *Controller) emitLifecycle(event LifecycleEvent) {
	if c == nil || c.cfg.LifecycleObserver == nil {
		return
	}
	c.lifecycleSeq++
	event.Sequence = c.lifecycleSeq
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	event.RunID = c.cfg.RunID
	event.SessionID = c.cfg.SessionID
	event.TaskID = c.cfg.TaskID
	event.TurnID = c.cfg.TurnID
	event.EvidenceIDs = append([]string(nil), event.EvidenceIDs...)
	observer := c.cfg.LifecycleObserver
	// An observer is a live projection, not a part of the turn's correctness
	// path. Contain both observer panics and accidental mutation of the event
	// value so telemetry cannot alter the next transition.
	func() {
		defer func() { _ = recover() }()
		observer(event)
	}()
}

func lifecycleEventFromLedger(eventType string, timestamp time.Time, payload map[string]any, evidenceIDs []string) LifecycleEvent {
	event := LifecycleEvent{
		Type:        lifecycle.TypeForLedger(eventType),
		Timestamp:   timestamp,
		EvidenceIDs: evidenceIDs,
	}
	if payload == nil {
		return event
	}
	event.StepID, _ = payloadString(payload, "step_id")
	event.Phase, _ = payloadString(payload, "phase")
	event.ModelID, _ = payloadString(payload, "model")
	event.ProviderID, _ = payloadString(payload, "provider_id")
	event.RequestedModel, _ = payloadString(payload, "requested_model")
	event.SelectedModel, _ = payloadString(payload, "selected_model")
	event.ResponseModel, _ = payloadString(payload, "response_model")
	event.ResponseID, _ = payloadString(payload, "response_id")
	event.ExecutionIdentityConflicted = payloadBool(payload, "execution_identity_conflicted")
	event.ToolName, _ = payloadString(payload, "tool")
	event.ToolCallID, _ = payloadString(payload, "call_id")
	if event.ToolName == "" {
		if steps, ok := payload["call_steps"].([]map[string]any); ok && len(steps) > 0 {
			event.ToolName, _ = payloadString(steps[0], "tool")
			event.ToolCallID, _ = payloadString(steps[0], "call_id")
		}
	}
	event.Error, _ = payloadString(payload, "error")
	event.Stderr, _ = payloadString(payload, "stderr")
	if event.Error == "" {
		event.Error, _ = payloadString(payload, "pricing_error")
	}
	if event.Error == "" {
		event.Error, _ = payloadString(payload, "provider_error")
	}
	// Controller decision reasons are intentionally free-form and can embed
	// provider failures or finalization causes. The live lifecycle contract
	// carries only the categorical decision kind; durable ledger records and
	// the normal result/error path retain the reason.
	event.StopReason, _ = payloadString(payload, "kind")
	event.Round = payloadInt(payload, "round")
	event.Attempt = payloadInt(payload, "attempt")
	event.Replayed = payloadBool(payload, "replayed")
	if success, ok := payload["success"].(bool); ok {
		event.Success = &success
	}
	event.Usage.PromptTokens = payloadInt(payload, "prompt_tokens")
	event.Usage.CompletionTokens = payloadInt(payload, "completion_tokens")
	event.Usage.EstimatedPromptTokens = payloadInt(payload, "estimated_prompt_tokens")
	event.Usage.ToolSchemaCount = payloadInt(payload, "tool_schema_count")
	event.Usage.CachedPromptTokens = payloadInt(payload, "cached_prompt_tokens")
	event.Usage.CacheWriteTokens = payloadInt(payload, "cache_write_tokens")
	event.Usage.ReasoningTokens = payloadInt(payload, "reasoning_tokens")
	event.Usage.TotalTokens = event.Usage.PromptTokens + event.Usage.CompletionTokens
	event.Usage.Estimated = payloadBool(payload, "usage_estimated")
	if event.CostUSD, _ = payloadFloat(payload, modelResponseCostMetadataKey); event.CostUSD < 0 {
		event.CostUSD = 0
	}
	return event
}

func payloadString(payload map[string]any, key string) (string, bool) {
	value, ok := payload[key].(string)
	return strings.TrimSpace(value), ok
}

func payloadExactString(payload map[string]any, key string) (string, bool) {
	value, ok := payload[key].(string)
	return value, ok
}

func payloadInt(payload map[string]any, key string) int {
	switch value := payload[key].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		return 0
	}
}

func payloadBool(payload map[string]any, key string) bool {
	value, _ := payload[key].(bool)
	return value
}

func payloadFloat(payload map[string]any, key string) (float64, bool) {
	value, ok := payload[key].(float64)
	if ok {
		return value, true
	}
	switch typed := payload[key].(type) {
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	default:
		return 0, false
	}
}

func (c *Controller) recordDecision(ctx context.Context, kind, reason string) {
	c.recordEvent(ctx, runledger.EventControllerDecision, map[string]any{
		// "kind" is the categorical decision kind consumed by the live
		// lifecycle contract (see decodeEvent's StopReason mapping earlier
		// in this file).
		// "decision" mirrors it under the key name the durable audit
		// renderer (`buckley goal audit`, cmd/buckley/goal.go) reads for its
		// `decide <decision> <reason>` line; without it every Controller
		// decision line has always printed "decide %!s(<nil>) <reason>".
		"kind":     kind,
		"decision": kind,
		"reason":   modelstep.NormalizeErrorText(reason),
	})
}

// BackfillToolCallIDs assigns a stable positional ID ("tool-1", "tool-2",
// ...) to any tool call the provider returned without one. Several callers
// duplicated this exact loop before the shared engine existed; it stays
// exported so pkg/toolrunner and future callers outside the Controller can
// share it too.
func BackfillToolCallIDs(calls []model.ToolCall) []model.ToolCall {
	for i := range calls {
		if calls[i].ID == "" {
			calls[i].ID = fmt.Sprintf("tool-%d", i+1)
		}
	}
	return calls
}

// GuardStopMessage formats a Governor stop Decision.Reason into the prose
// Controller returns as Result.Content. Exported so callers that render
// their own completion text (and pkg/toolrunner, which predates the shared
// engine) produce identical wording.
func GuardStopMessage(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "the harness detected repeated tool activity without new evidence"
	}
	return fmt.Sprintf("Buckley stopped the tool loop because %s. Existing tool results remain available; use a different strategy or a narrower follow-up before continuing.", strings.TrimSuffix(reason, "."))
}

// ProjectForContinuation applies conversation.ProjectModelMessagesForRequestPinned
// to req.Messages, with continuation-aware pin support (decision 0001): when
// useContinuation is set and coordinator is non-nil, it restores the
// coordinator against req.Messages, pins the represented prefix, and -- if
// the pinned projection still overflows its budget -- resets the
// coordinator and recompiles once unpinned (the epoch rule: one full
// recompiled request instead of a mid-turn fingerprint mismatch). It is
// exported so a caller with its own tested request-building path (for
// example, a caller whose continuation wiring predates the shared engine)
// can share this exact logic without routing through Controller.Run.
func ProjectForContinuation(req model.ChatRequest, contextWindow int, coordinator *model.ContinuationCoordinator, providerID string, useContinuation bool) model.ChatRequest {
	projected, _ := ProjectForContinuationWithStats(req, contextWindow, coordinator, providerID, useContinuation)
	return projected
}

// ProjectForContinuationWithStats projects the request and returns the stats
// for the final projection pass. If a pinned projection exceeds its budget,
// the coordinator is reset and stats describe the unpinned fallback instead.
func ProjectForContinuationWithStats(req model.ChatRequest, contextWindow int, coordinator *model.ContinuationCoordinator, providerID string, useContinuation bool) (model.ChatRequest, conversation.ContextProjectionStats) {
	rawMessages := req.Messages
	pinnedFromIndex := 0
	if useContinuation && coordinator != nil {
		coordinator.Restore(providerID, req.Model, rawMessages)
		pinnedFromIndex = coordinator.PinnedFromIndex()
	}
	projected, stats := conversation.ProjectModelMessagesForRequestPinned(rawMessages, req, contextWindow, 1, pinnedFromIndex)
	if pinnedFromIndex > 0 && stats.ProjectedTokens > stats.BudgetTokens {
		coordinator.Reset()
		projected, stats = conversation.ProjectModelMessagesForRequestPinned(rawMessages, req, contextWindow, 1, 0)
	}
	req.Messages = projected
	return req, stats
}
