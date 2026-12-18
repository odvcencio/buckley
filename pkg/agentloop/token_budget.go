package agentloop

import (
	"fmt"
	"math"
	"sync"

	"m31labs.dev/buckley/internal/jsonsize"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
)

// TokenBudget tracks input and completion allowances across model requests.
// An ambiguous response consumes its full reservation.
type TokenBudget struct {
	shared *tokenBudgetShared
	output int
}

// tokenBudgetShared holds the single input balance and mutex shared by a
// parent budget and the children produced by SplitOutput. Each budget owns
// only its output balance, so a child cannot borrow another child's output.
type tokenBudgetShared struct {
	mu    sync.Mutex
	input int
}

type requestTokens struct {
	input, output int
}

const (
	tokenBudgetSynthesisReserve    = 2048
	tokenBudgetMinInspectionOutput = 512
)

// synthesisReserve returns the output held back for final synthesis and the
// minimum inspection output required in addition to that reserve.
func synthesisReserve(maxRequestedOutput int) (reserve, minInspection int) {
	if maxRequestedOutput <= 0 {
		maxRequestedOutput = tokenBudgetSynthesisReserve
	}
	reserve = min(maxRequestedOutput, tokenBudgetSynthesisReserve)
	return reserve, min(reserve, tokenBudgetMinInspectionOutput)
}

func NewTokenBudget(input, output int) *TokenBudget {
	return &TokenBudget{
		shared: &tokenBudgetShared{input: input},
		output: output,
	}
}

// SplitOutput partitions the current output capacity evenly among count
// child budgets, including true zero-capacity children when count exceeds
// the available output. The removed output is no longer available to the
// parent. All children share the parent's single input balance and mutex.
func (b *TokenBudget) SplitOutput(count int) []*TokenBudget {
	if b == nil || b.shared == nil || count <= 0 {
		return nil
	}
	b.shared.mu.Lock()
	defer b.shared.mu.Unlock()
	perChild := b.output / count
	extra := b.output % count
	children := make([]*TokenBudget, count)
	for i := range children {
		output := perChild
		if i < extra {
			output++
		}
		children[i] = &TokenBudget{shared: b.shared, output: output}
	}
	b.output -= perChild*count + extra
	return children
}

// ReserveShare allocates a fraction of the remaining output, proportionally
// to weight/totalWeight, to a new child sharing the input balance. The
// allocation is rounded up to at least one token when output is available
// and clamped to the remaining output. Invalid weights yield a real
// zero-capacity child sharing the same input balance.
func (b *TokenBudget) ReserveShare(weight, totalWeight float64) *TokenBudget {
	if b == nil || b.shared == nil {
		return &TokenBudget{}
	}
	if weight > 0 && weight == totalWeight {
		return b.SplitOutput(1)[0]
	}
	b.shared.mu.Lock()
	defer b.shared.mu.Unlock()
	alloc := 0
	if weight > 0 && totalWeight > 0 && weight <= totalWeight && b.output > 0 {
		alloc = int(math.Ceil(float64(b.output) * weight / totalWeight))
		if alloc < 1 {
			alloc = 1
		}
		if alloc > b.output {
			alloc = b.output
		}
	}
	b.output -= alloc
	return &TokenBudget{shared: b.shared, output: alloc}
}

// ReturnUnusedTo transfers the child's remaining unused output balance to
// parent, exactly once, and zeroes the child. Charged reservations are not
// restored. Invalid inputs or a parent from another budget are ignored.
func (b *TokenBudget) ReturnUnusedTo(parent *TokenBudget) {
	if b == nil || b.shared == nil || parent == nil || parent.shared == nil || parent == b || parent.shared != b.shared {
		return
	}
	b.shared.mu.Lock()
	defer b.shared.mu.Unlock()
	if b.output <= 0 {
		b.output = 0
		return
	}
	parent.output += b.output
	b.output = 0
}

// ShouldSynthesize reports whether the remaining output no longer leaves
// the synthesis reserve plus the minimum inspection output. It is nil-safe.
func (b *TokenBudget) ShouldSynthesize(maxRequestedOutput int) bool {
	if b == nil {
		return false
	}
	reserve, minInspection := synthesisReserve(maxRequestedOutput)
	if b.shared == nil {
		return b.output < reserve+minInspection
	}
	b.shared.mu.Lock()
	defer b.shared.mu.Unlock()
	return b.output < reserve+minInspection
}

func (c *Controller) reserveRequestTokens(req model.ChatRequest) (model.ChatRequest, requestTokens, error) {
	b := c.cfg.TokenBudget
	if b == nil {
		return req, requestTokens{}, nil
	}
	b.shared.mu.Lock()
	inputAvail, outputAvail := b.shared.input, b.output
	b.shared.mu.Unlock()
	for {
		normalized, reserved, err := c.prepareRequestTokens(req, inputAvail, outputAvail)
		b.shared.mu.Lock()
		if err != nil {
			if b.shared.input > inputAvail || b.output > outputAvail {
				inputAvail, outputAvail = b.shared.input, b.output
				b.shared.mu.Unlock()
				continue
			}
			b.shared.mu.Unlock()
			return req, requestTokens{}, err
		}
		if b.output != outputAvail || b.shared.input < inputAvail {
			inputAvail, outputAvail = b.shared.input, b.output
			b.shared.mu.Unlock()
			continue
		}
		b.shared.input -= reserved.input
		b.output -= reserved.output
		b.shared.mu.Unlock()
		// Use the caller's qualified model ID to preserve its bound route.
		normalized.Model = req.Model
		return normalized, reserved, nil
	}
}

// prepareRequestTokens performs the costly normalization, conservative
// estimation and tool-result projection for a snapshot of the available
// balances, without holding the budget lock.
func (c *Controller) prepareRequestTokens(req model.ChatRequest, inputAvail, outputAvail int) (model.ChatRequest, requestTokens, error) {
	if inputAvail <= 0 || outputAvail <= 0 {
		return req, requestTokens{}, &costCeilingError{reason: "review token budget exhausted before model dispatch"}
	}
	requestedOutput := requestOutputAllowance(req, 0, 0)
	allowance := min(outputAvail, requestedOutput)
	if requestOffersTools(req) {
		// Hold back the synthesis reserve from inspection requests while
		// conservatively clamping tiny first passes. Tools-disabled
		// synthesis requests keep the full remaining shard allowance.
		reserve, _ := synthesisReserve(requestedOutput)
		allowance = min(allowance, max(outputAvail-reserve, 0))
		if allowance <= 0 {
			return req, requestTokens{}, &costCeilingError{reason: "review token budget exhausted: output reserved for synthesis"}
		}
	}
	req.RetryMode = model.RequestRetryAccounted
	normalized, err := c.normalizeCostBoundedOutput(req, allowance)
	if err != nil {
		return req, requestTokens{}, err
	}
	if requestContainsUnpricedImageContent(normalized) {
		return req, requestTokens{}, &costCeilingError{reason: "review token budget cannot bound image input"}
	}
	bound, err := measureRequestInput(normalized)
	if err != nil {
		return req, requestTokens{}, &costCeilingError{reason: fmt.Sprintf("review token budget cannot bound model input: %v", err)}
	}
	reserved := requestTokens{input: bound.tokens(), output: explicitRequestOutputAllowance(normalized)}
	inspectionAvail := inputAvail
	synthesisFloor := 0
	if c.cfg.FinalizeOnStop && requestOffersTools(req) {
		synthesis := withLowReasoningEffort(c.prepareFinalizationRequest(req, "the review budget leaves one final synthesis request", nil))
		synthesis.Messages, _ = conversation.ProjectToolResultMessages(synthesis.Messages, 1024)
		floor, ferr := conservativeRequestInputTokenBound(synthesis)
		if ferr != nil {
			return req, requestTokens{}, &costCeilingError{reason: fmt.Sprintf("review token budget cannot bound reserved synthesis input: %v", ferr)}
		}
		synthesisFloor = floor
		inspectionAvail = inputAvail - synthesisFloor
		if inspectionAvail <= 0 {
			return req, requestTokens{}, &costCeilingError{synthesis: true, reason: fmt.Sprintf("review token budget exhausted: %d input tokens remain but reserved synthesis input requires %d input tokens", inputAvail, synthesisFloor)}
		}
	}
	sourceMessages := normalized.Messages
	for limit := 8 << 10; reserved.input > inspectionAvail && limit >= 1<<10; limit /= 2 {
		projected, changed := conversation.ProjectToolResultMessages(sourceMessages, limit)
		if !changed {
			continue
		}
		bound.applyToolProjection(normalized.Messages, projected)
		normalized.Messages = projected
		reserved.input = bound.tokens()
	}
	if reserved.input > inspectionAvail {
		if synthesisFloor > 0 {
			return req, requestTokens{}, &costCeilingError{synthesis: true, reason: fmt.Sprintf("review token budget exhausted: request needs up to %d input tokens and %d remain after accounting for reserved synthesis input of %d tokens", reserved.input, inspectionAvail, synthesisFloor)}
		}
		return req, requestTokens{}, &costCeilingError{reason: fmt.Sprintf("review token budget exhausted: request needs up to %d input tokens and %d remain", reserved.input, inputAvail)}
	}
	if reserved.output <= 0 || reserved.output > allowance {
		return req, requestTokens{}, &costCeilingError{reason: "review token budget cannot enforce the model output allowance"}
	}
	return normalized, reserved, nil
}

// ProjectToolResultMessages replaces only strings in tool content. The JSON
// envelope, framing, schemas and every other message stay identical. Keep
// planning bytes unrounded until after applying all deltas.
func (b *requestInputBound) applyToolProjection(previous, projected []model.Message) {
	for i := range projected {
		if projected[i].Role != "tool" {
			continue
		}
		before, ok := previous[i].Content.(string)
		if !ok {
			continue
		}
		after := projected[i].Content.(string)
		if before == after {
			continue
		}
		b.serialized += jsonsize.EscapedLen(after) - jsonsize.EscapedLen(before)
		b.messageBytes += model.EstimateMessageBytes(projected[i]) - model.EstimateMessageBytes(previous[i])
	}
}

func (b *TokenBudget) release(reserved requestTokens) {
	if b == nil || b.shared == nil {
		return
	}
	b.shared.mu.Lock()
	defer b.shared.mu.Unlock()
	b.shared.input += reserved.input
	b.output += reserved.output
}

func (b *TokenBudget) settle(reserved requestTokens, usage model.Usage) error {
	if b == nil || usage.Estimated || usage.PromptTokens <= 0 || usage.CompletionTokens < 0 ||
		usage.TotalTokens != usage.PromptTokens+usage.CompletionTokens {
		return nil
	}
	b.release(requestTokens{input: reserved.input - usage.PromptTokens, output: reserved.output - usage.CompletionTokens})
	if usage.PromptTokens > reserved.input || usage.CompletionTokens > reserved.output {
		return &costCeilingError{reason: "review token budget exceeded the model request reservation"}
	}
	return nil
}

func (c *Controller) shouldKeepMeteredPartial(response *model.ChatResponse) bool {
	return c.cfg.TokenBudget != nil && responseHasMaterial(response)
}
