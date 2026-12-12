package agentloop

import (
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestTokenBudget_ConcurrentSplitChildrenAdmitExactlyThree(t *testing.T) {
	req := model.ChatRequest{
		Model:     "openrouter/example:free",
		MaxTokens: 64,
		Messages:  []model.Message{{Role: "user", Content: strings.Repeat("x", 1000)}},
	}
	probe := &Controller{cfg: ControllerConfig{TokenBudget: NewTokenBudget(1<<20, 1<<20)}}
	_, first, err := probe.reserveRequestTokens(req)
	if err != nil || first.input <= 0 {
		t.Fatalf("probe reservation = %+v, error = %v", first, err)
	}
	parent := NewTokenBudget(3*first.input, 4096*32)
	const children = 32
	childBudgets := parent.SplitOutput(children)
	start := make(chan struct{})
	var admitted atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < children; i++ {
		child := childBudgets[i]
		ctrl := &Controller{cfg: ControllerConfig{TokenBudget: child}}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, reserved, err := ctrl.reserveRequestTokens(req)
			if err == nil {
				if reserved.input != first.input {
					t.Errorf("reserved input = %d, want %d", reserved.input, first.input)
				}
				admitted.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := admitted.Load(); got != 3 {
		t.Fatalf("admitted = %d, want exactly 3", got)
	}
	parent.shared.mu.Lock()
	remaining := parent.shared.input
	parent.shared.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("shared input remaining = %d, want 0 (never negative, no double charge)", remaining)
	}
}

func BenchmarkTokenBudgetParallel(b *testing.B) {
	toolText := strings.Repeat("result ", 3000*runtime.GOMAXPROCS(0))
	req := model.ChatRequest{
		Model:     "openrouter/example:free",
		MaxTokens: 128,
		Messages: []model.Message{
			{Role: "user", Content: "Review this diff"},
			{Role: "assistant", ToolCalls: []model.ToolCall{{ID: "inspection"}}},
			{Role: "tool", ToolCallID: "inspection", Content: toolText},
		},
	}
	shared := &tokenBudgetShared{input: runtime.GOMAXPROCS(0) * 12000}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		child := &TokenBudget{shared: shared, output: 4096}
		ctrl := &Controller{cfg: ControllerConfig{TokenBudget: child}}
		for pb.Next() {
			_, reserved, err := ctrl.reserveRequestTokens(req)
			if err != nil {
				b.Error(err)
				return
			}
			ctrl.cfg.TokenBudget.release(reserved)
		}
	})
}
