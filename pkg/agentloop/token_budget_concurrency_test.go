package agentloop

import (
	"strings"
	"sync"
	"testing"

	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
)

func TestTokenBudget_ConcurrentInspectionRespectsSynthesisFloor(t *testing.T) {
	toolReq := testToolRequest(model.ChatRequest{
		Model: "openrouter/example:free", MaxTokens: 512,
		Messages: []model.Message{
			{Role: "user", Content: strings.Repeat("evidence ", 300)},
			{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "inspection"}}},
			{Role: "tool", ToolCallID: "inspection", Content: strings.Repeat("result ", 400)},
		},
	}, "inspect")

	boundOf := func(r model.ChatRequest) int {
		r.Messages, _ = conversation.ProjectToolResultMessages(r.Messages, 1024)
		b, err := conservativeRequestInputTokenBound(r)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	synthFloor := boundOf(withLowReasoningEffort((&Controller{}).prepareFinalizationRequest(toolReq, "the review budget leaves one final synthesis request", nil)))
	inspBound := boundOf(toolReq)
	if inspBound <= 0 || synthFloor <= 0 {
		t.Fatalf("bounds synthesis=%d inspection=%d", synthFloor, inspBound)
	}

	// Exactly one inspection fits alongside the reserved final synthesis:
	// either request alone is affordable, but both together would leave
	// less than synthFloor input tokens for synthesis.
	tightInput := synthFloor + inspBound
	budget := NewTokenBudget(tightInput, 5000)
	ctrlA := &Controller{cfg: ControllerConfig{TokenBudget: budget, FinalizeOnStop: true}}
	ctrlB := &Controller{cfg: ControllerConfig{TokenBudget: budget, FinalizeOnStop: true}}

	type result struct {
		reserved requestTokens
		err      error
	}
	start := make(chan struct{})
	results := make([]result, 2)
	var wg sync.WaitGroup
	for i, ctrl := range []*Controller{ctrlA, ctrlB} {
		wg.Add(1)
		go func(i int, c *Controller) {
			defer wg.Done()
			<-start
			_, reserved, err := c.reserveRequestTokens(toolReq)
			results[i] = result{reserved: reserved, err: err}
		}(i, ctrl)
	}
	close(start)
	wg.Wait()

	successes, failures := 0, 0
	var winnerReserved requestTokens
	for _, r := range results {
		if r.err == nil {
			successes++
			winnerReserved = r.reserved
			if r.reserved.input <= 0 {
				t.Fatalf("successful reservation debited no input: %+v", r.reserved)
			}
		} else {
			failures++
			if !strings.Contains(r.err.Error(), "reserved synthesis input") {
				t.Fatalf("losing inspection err = %v, want reserved synthesis input rejection", r.err)
			}
		}
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("concurrent inspections successes=%d failures=%d results=%+v, want exactly one admission", successes, failures, results)
	}
	budget.shared.mu.Lock()
	remaining := budget.shared.input
	budget.shared.mu.Unlock()
	if remaining+winnerReserved.input != tightInput {
		t.Fatalf("accounting mismatch remaining=%d reserved=%d want total %d", remaining, winnerReserved.input, tightInput)
	}
	if remaining < synthFloor {
		t.Fatalf("over-admission breached synthesis floor: remaining=%d synthesisFloor=%d", remaining, synthFloor)
	}
	// The remaining balance must still fund the final synthesis request.
	finReq := ctrlA.prepareFinalizationRequest(toolReq, "the review budget leaves one final synthesis request", nil)
	if _, _, err := ctrlA.reserveRequestTokens(finReq); err != nil {
		t.Fatalf("reserved synthesis after concurrent inspection rejected: %v (remaining=%d floor=%d)", err, remaining, synthFloor)
	}
}
