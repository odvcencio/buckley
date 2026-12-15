// Package agentloop provides shared safety and progress detection for model/tool loops.
package agentloop

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
)

// DefaultEvidenceWindow bounds in-memory repeat evidence per detector. Larger
// configured repeat thresholds extend the window so they remain reachable.
const DefaultEvidenceWindow = 4096

// Config controls bounded agent-loop execution and stagnation detection.
type Config struct {
	MaxRounds    int
	MaxToolCalls int
	// ReadOnlyWarningAt, ReadOnlyActionAt, and MaxReadOnlyCalls form an
	// escalation ladder for discovery that produces evidence but never changes
	// state. Zero MaxReadOnlyCalls disables this fuse.
	ReadOnlyWarningAt  int
	ReadOnlyActionAt   int
	MaxReadOnlyCalls   int
	ExactRepeatLimit   int
	OutcomeRepeatLimit int
	CycleMaxLength     int
	CycleRepeats       int
	// WarnOnSuccessfulRepeats lets unattended mutation work recheck stable
	// evidence. Failed repeats and explicit execution budgets still stop it.
	WarnOnSuccessfulRepeats bool
}

// DefaultConfig sets no round or tool-call ceiling: a zero MaxRounds or
// MaxToolCalls means unlimited, and a caller opts in to a cap by setting one
// (the --max-tool-calls flag, oneshot.max_tool_calls, or the emergency fuse).
// The repeat and cycle detectors stay on: they stop a loop that makes no
// progress, which is a safety property and not a budget.
func DefaultConfig() Config {
	return Config{
		ExactRepeatLimit:   3,
		OutcomeRepeatLimit: 5,
		CycleMaxLength:     4,
		CycleRepeats:       3,
	}
}

// Decision describes a loop-governor intervention.
type Decision struct {
	Stop   bool
	Kind   string
	Reason string
	Nudge  string
	Count  int
}

// Governor tracks tool-loop progress independently of any model provider.
// Safe for concurrent use: all mutable fields are guarded by mu.
type Governor struct {
	mu sync.Mutex

	config Config

	rounds         int
	toolCalls      int
	lastFailedCall int

	exactCounts        repeatWindow
	outcomeCounts      repeatWindow
	actionHistory      []string
	verificationCounts repeatWindow

	maxExactCount        int
	maxOutcomeCount      int
	maxVerificationCount int
	readOnlyCalls        int
}

// ObserveEffect tracks whether tool work is advancing beyond discovery.
// It is separate from Observe so callers that do not classify effects retain
// the existing governor behavior.
func (g *Governor) ObserveEffect(effectClass string, success bool) Decision {
	return g.ObserveProgress(effectClass, success, false, false)
}

// ObserveProgress tracks convergence using observed workspace change when a
// dispatcher can provide it. Effect metadata remains the conservative
// fallback for adapters that do not yet observe workspace state. Call this
// before Observe so a confirmed change starts a fresh evidence window without
// resetting the run's hard limits.
func (g *Governor) ObserveProgress(effectClass string, success, stateObserved, stateChanged bool) Decision {
	if g == nil {
		return Decision{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if success && stateObserved && stateChanged {
		g.exactCounts.reset()
		g.outcomeCounts.reset()
		g.verificationCounts.reset()
		g.actionHistory = g.actionHistory[:0]
		g.maxExactCount = 0
		g.maxOutcomeCount = 0
		g.maxVerificationCount = 0
		g.readOnlyCalls = 0
		return Decision{}
	}
	if g.config.MaxReadOnlyCalls <= 0 {
		return Decision{}
	}
	effectClass = strings.ToLower(strings.TrimSpace(effectClass))
	if effectClass == "control" || effectClass == "" {
		return Decision{}
	}
	if stateObserved {
		g.readOnlyCalls++
	} else {
		switch effectClass {
		case "readonly":
			g.readOnlyCalls++
		default:
			if success {
				g.readOnlyCalls = 0
				return Decision{}
			}
			g.readOnlyCalls++
		}
	}
	if g.readOnlyCalls >= g.config.MaxReadOnlyCalls {
		reason := fmt.Sprintf("tool loop used %d calls without a successful state-changing action", g.readOnlyCalls)
		return stopDecision("read_only_budget", reason, g.readOnlyCalls)
	}
	if g.config.ReadOnlyWarningAt > 0 && g.readOnlyCalls == g.config.ReadOnlyWarningAt {
		return Decision{
			Kind:  "read_only_budget_warning",
			Count: g.readOnlyCalls,
			Nudge: "Harness checkpoint: discovery is consuming its bounded budget without changing state. Preserve your creative latitude, but now choose and state the smallest viable implementation slice supported by the evidence. Prefer executing that slice over broadening discovery; otherwise complete a read-only task or report a concrete blocker.",
		}
	}
	if g.config.ReadOnlyActionAt > 0 && g.readOnlyCalls == g.config.ReadOnlyActionAt {
		return Decision{
			Kind:  "read_only_action_required",
			Count: g.readOnlyCalls,
			Nudge: "Harness action boundary: the evidence budget is nearly exhausted. The next tool work must make an observable workspace change, complete the task if it is read-only, or report a concrete blocker. Further discovery without action will be parked deterministically.",
		}
	}
	return Decision{}
}

// ResetRepeatWindow clears only repeat-detection state (exact, outcome,
// and verification counts, action history, and their maxima) without
// resetting hard budgets: rounds, toolCalls, and readOnlyCalls stay intact.
func (g *Governor) ResetRepeatWindow() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.exactCounts.reset()
	g.outcomeCounts.reset()
	g.verificationCounts.reset()
	g.actionHistory = g.actionHistory[:0]
	g.maxExactCount = 0
	g.maxOutcomeCount = 0
	g.maxVerificationCount = 0
}

// New constructs a progress-aware loop governor.
func New(config Config) *Governor {
	config = normalizedConfig(config)
	window := max(DefaultEvidenceWindow, config.ExactRepeatLimit, config.OutcomeRepeatLimit)
	return &Governor{
		config:             config,
		exactCounts:        newRepeatWindow(window),
		outcomeCounts:      newRepeatWindow(window),
		verificationCounts: newRepeatWindow(window),
		actionHistory:      make([]string, 0, config.CycleMaxLength*config.CycleRepeats*2),
	}
}

// BeginRound records the start of a model round and enforces the hard ceiling.
func (g *Governor) BeginRound() Decision {
	if g == nil {
		return Decision{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rounds++
	if g.config.MaxRounds <= 0 || g.rounds <= g.config.MaxRounds {
		return Decision{}
	}
	reason := fmt.Sprintf("tool loop exceeded the %d-round harness limit; raise it with the emergency fuse (agent_controller.emergency_fuse.model_requests) or remove it by setting 0", g.config.MaxRounds)
	return stopDecision("round_limit", reason, g.rounds)
}

// Observe records one completed tool action and detects repeated evidence or a
// short action/evidence cycle. Arguments and results are canonicalized as JSON
// when possible so key order and insignificant whitespace do not defeat detection.
func (g *Governor) Observe(name, arguments, result string, success bool) Decision {
	if g == nil {
		return Decision{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	name = strings.TrimSpace(name)
	if name == "" {
		name = "tool"
	}
	arguments = canonicalToolValue(arguments, "{}")
	result = canonicalToolValue(result, "<empty>")

	actionKey := digest(name + "\x00" + arguments)
	exactKey := digest(actionKey + "\x00" + fmt.Sprintf("%t", success) + "\x00" + result)
	// Failed reads of different paths or ranges are distinct attempts. When
	// the tool reports an error kind, volatile details do not create progress.
	failureDetail := ""
	outcomeKey := exactKey
	if !success {
		if kind := outcomeErrorKind(result); kind != "" {
			outcomeKey = digest(actionKey + "\x00false\x00" + kind)
		}
		failureDetail = fmt.Sprintf("; arguments=%s; error=%s", truncateIncompleteNoticeText(arguments, 240), truncateIncompleteNoticeText(result, 240))
	}

	g.toolCalls++
	if !success {
		g.lastFailedCall = g.toolCalls
	}
	exactCount := g.exactCounts.observe(exactKey)
	outcomeCount := g.outcomeCounts.observe(outcomeKey)
	g.maxExactCount = max(g.maxExactCount, exactCount)
	g.maxOutcomeCount = max(g.maxOutcomeCount, outcomeCount)
	// Cycle detection includes the result. Repeating a polling action while its
	// evidence changes is progress; repeating the same action/evidence sequence is not.
	g.appendAction(exactKey)

	if g.config.MaxToolCalls > 0 && g.toolCalls >= g.config.MaxToolCalls {
		reason := fmt.Sprintf("tool loop reached the %d-call harness limit; raise it with --max-tool-calls, oneshot.max_tool_calls or agent_controller.emergency_fuse.tool_executions, or remove it by setting 0", g.config.MaxToolCalls)
		return stopDecision("tool_call_limit", reason, g.toolCalls)
	}

	if exactCount >= g.config.ExactRepeatLimit {
		reason := fmt.Sprintf("%s repeated the same action and received the same result %d times", name, exactCount) + failureDetail
		return g.repeatDecision("exact_repeat", reason, exactCount, success)
	}

	if width, ok := repeatedSuffix(g.actionHistory, g.config.CycleMaxLength, g.config.CycleRepeats); ok {
		reason := fmt.Sprintf("tool actions and evidence entered a repeating %d-step cycle", width)
		cycleSucceeded := g.lastFailedCall <= g.toolCalls-width*g.config.CycleRepeats
		return g.repeatDecision("action_cycle", reason, g.config.CycleRepeats, cycleSucceeded)
	}

	if outcomeCount >= g.config.OutcomeRepeatLimit {
		reason := fmt.Sprintf("%s produced the same outcome %d times despite repeated attempts", name, outcomeCount) + failureDetail
		return g.repeatDecision("outcome_repeat", reason, outcomeCount, success)
	}

	if exactCount == g.config.ExactRepeatLimit-1 {
		return Decision{
			Kind:  "exact_repeat_warning",
			Count: exactCount,
			Nudge: "Harness notice: this exact action produced the same result twice. Do not repeat it again; change strategy, use different evidence, or finish with the information already available.",
		}
	}
	if outcomeCount == g.config.OutcomeRepeatLimit-1 {
		return Decision{
			Kind:  "outcome_repeat_warning",
			Count: outcomeCount,
			Nudge: "Harness notice: this tool keeps producing the same outcome. Reassess the plan before making another tool call.",
		}
	}
	return Decision{}
}

// ObserveVerification detects repeated passing checks on observed unchanged
// workspace state. Timing, cache markers, and other output noise cannot make
// the same verification request count as progress. Call ObserveProgress first
// so a confirmed change starts a fresh window.
func (g *Governor) ObserveVerification(name, arguments string, outcome ToolOutcome) Decision {
	if g == nil || !outcome.VerificationObserved {
		return Decision{}
	}
	key := digest(strings.TrimSpace(name) + "\x00" + canonicalToolValue(arguments, "{}"))
	g.mu.Lock()
	defer g.mu.Unlock()
	if !outcome.Success || !outcome.VerificationPassed {
		g.verificationCounts.forget(key)
		return Decision{}
	}
	if !outcome.StateObserved || outcome.StateObservationFailed {
		g.verificationCounts.forget(key)
		return Decision{}
	}
	count := g.verificationCounts.observe(key)
	g.maxVerificationCount = max(g.maxVerificationCount, count)
	if count >= g.config.ExactRepeatLimit {
		reason := fmt.Sprintf("%s repeated the same passing verification %d times without an observed workspace change", name, count)
		return g.repeatDecision("verification_repeat", reason, count, true)
	}
	if count == g.config.ExactRepeatLimit-1 {
		return Decision{
			Kind:  "verification_repeat_warning",
			Count: count,
			Nudge: "Harness notice: this verification already passed on unchanged workspace state. Reuse that result; choose the tool needed for the remaining task or report a concrete blocker.",
		}
	}
	return Decision{}
}

// Rounds reports the number of model rounds observed.
func (g *Governor) Rounds() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.rounds
}

// ToolCalls reports the number of completed tool calls observed.
func (g *Governor) ToolCalls() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.toolCalls
}

// RemainingToolCalls reports how many additional calls the Governor can
// admit before its hard tool ceiling. Controller uses this before dispatching
// a parallel batch so the last batch cannot overshoot an explicit budget.
func (g *Governor) RemainingToolCalls() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.config.MaxToolCalls <= 0 {
		return math.MaxInt
	}
	return max(g.config.MaxToolCalls-g.toolCalls, 0)
}

// RepetitionPressure reports how close the loop is to a repeat-based stop
// as a 0..1 ratio: the highest observed repeat count relative to its
// configured limit, across the exact-repeat and outcome-repeat detectors.
// It is the ProgressController's repetition signal (the design's
// stagnation nudge, folded into one scalar).
func (g *Governor) RepetitionPressure() float64 {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	pressure := 0.0
	if g.config.ExactRepeatLimit > 0 {
		if p := float64(g.maxExactCount) / float64(g.config.ExactRepeatLimit); p > pressure {
			pressure = p
		}
		if p := float64(g.maxVerificationCount) / float64(g.config.ExactRepeatLimit); p > pressure {
			pressure = p
		}
	}
	if g.config.OutcomeRepeatLimit > 0 {
		if p := float64(g.maxOutcomeCount) / float64(g.config.OutcomeRepeatLimit); p > pressure {
			pressure = p
		}
	}
	if pressure > 1 {
		pressure = 1
	}
	return pressure
}

// evidenceNoveltyMinSamples is the number of observed outcomes below which
// the novelty signal is reported as unobserved: two tool calls that were
// both "new" say nothing about stagnation yet.
const evidenceNoveltyMinSamples = 4

// EvidenceNovelty reports distinct outcomes as a fraction of the recent
// evidence window, cleared by a successful observed workspace change. It also
// reports whether enough outcomes exist for the signal to mean anything.
// Outcome identity uses the repeat detectors' canonicalized evidence hashes.
func (g *Governor) EvidenceNovelty() (float64, bool) {
	if g == nil {
		return 0, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.outcomeCounts.history) == 0 {
		return 0, false
	}
	calls := len(g.outcomeCounts.history)
	novelty := float64(len(g.outcomeCounts.counts)) / float64(calls)
	return novelty, calls >= evidenceNoveltyMinSamples
}

// ActionRequired reports whether discovery has crossed the action boundary.
// Dispatchers can use this signal to narrow capabilities without interpreting
// model prose. A successful observed state change resets the boundary.
func (g *Governor) ActionRequired() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.config.ReadOnlyActionAt > 0 && g.readOnlyCalls >= g.config.ReadOnlyActionAt
}

func normalizedConfig(config Config) Config {
	defaults := DefaultConfig()
	config.MaxRounds = max(config.MaxRounds, 0)
	config.MaxToolCalls = max(config.MaxToolCalls, 0)
	if config.MaxReadOnlyCalls > 0 {
		if config.ReadOnlyWarningAt <= 0 {
			config.ReadOnlyWarningAt = max(config.MaxReadOnlyCalls/2, 1)
		}
		if config.ReadOnlyWarningAt >= config.MaxReadOnlyCalls {
			config.ReadOnlyWarningAt = max(config.MaxReadOnlyCalls-1, 1)
		}
		if config.ReadOnlyActionAt <= config.ReadOnlyWarningAt {
			config.ReadOnlyActionAt = config.MaxReadOnlyCalls - 4
		}
		if config.ReadOnlyActionAt <= config.ReadOnlyWarningAt || config.ReadOnlyActionAt >= config.MaxReadOnlyCalls {
			config.ReadOnlyActionAt = 0
		}
	}
	if config.ExactRepeatLimit < 2 {
		config.ExactRepeatLimit = defaults.ExactRepeatLimit
	}
	if config.OutcomeRepeatLimit < 2 {
		config.OutcomeRepeatLimit = defaults.OutcomeRepeatLimit
	}
	if config.CycleMaxLength <= 0 {
		config.CycleMaxLength = defaults.CycleMaxLength
	}
	if config.CycleRepeats < 2 {
		config.CycleRepeats = defaults.CycleRepeats
	}
	return config
}

func stopDecision(kind, reason string, count int) Decision {
	return Decision{
		Stop:   true,
		Kind:   kind,
		Reason: reason,
		Count:  count,
		Nudge:  "Harness stopped further tool execution because no new progress was being made.",
	}
}

// repeatDecision must be called with g.mu held.
func (g *Governor) repeatDecision(kind, reason string, count int, success bool) Decision {
	if success && g.config.WarnOnSuccessfulRepeats {
		return Decision{Kind: kind + "_warning", Reason: reason, Count: count,
			Nudge: "Harness notice: " + reason + ". Change strategy if this check is not needed to complete the task."}
	}
	return stopDecision(kind, reason, count)
}

// appendAction must be called with g.mu held.
func (g *Governor) appendAction(action string) {
	g.actionHistory = append(g.actionHistory, action)
	maxHistory := g.config.CycleMaxLength * g.config.CycleRepeats * 2
	if maxHistory < 12 {
		maxHistory = 12
	}
	if len(g.actionHistory) > maxHistory {
		copy(g.actionHistory, g.actionHistory[len(g.actionHistory)-maxHistory:])
		g.actionHistory = g.actionHistory[:maxHistory]
	}
}

func repeatedSuffix(actions []string, maxWidth, repeats int) (int, bool) {
	if repeats < 2 || maxWidth <= 0 {
		return 0, false
	}
	for width := 1; width <= maxWidth; width++ {
		required := width * repeats
		if len(actions) < required {
			continue
		}
		start := len(actions) - required
		matches := true
		for block := 1; block < repeats && matches; block++ {
			for offset := 0; offset < width; offset++ {
				if actions[start+offset] != actions[start+block*width+offset] {
					matches = false
					break
				}
			}
		}
		if matches {
			return width, true
		}
	}
	return 0, false
}

func canonicalToolValue(raw, empty string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return empty
	}
	// Reject non-JSON text before copying large tool outputs into a byte slice.
	switch raw[0] {
	case '{', '[', '"', 't', 'f', 'n', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		var value any
		if json.Unmarshal([]byte(raw), &value) == nil {
			if encoded, err := json.Marshal(value); err == nil {
				return string(encoded)
			}
		}
	}
	return strings.Join(strings.Fields(raw), " ")
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

func outcomeErrorKind(result string) string {
	var data struct {
		ErrorKind string `json:"error_kind"`
	}
	if json.Unmarshal([]byte(result), &data) == nil && data.ErrorKind != "" {
		return data.ErrorKind
	}
	for _, kind := range []string{"file_not_found", "file_access", "file_too_large", "binary_file", "line_too_large", "invalid_page"} {
		if strings.Contains(result, "["+kind+"]") {
			return kind
		}
	}
	return ""
}
