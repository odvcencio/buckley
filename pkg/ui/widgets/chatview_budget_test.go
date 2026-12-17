package widgets

import (
	"strings"
	"testing"
)

func TestChatView_MemoryBudgetBoundedAndRetainedBytes(t *testing.T) {
	for _, budget := range []int{0, 64, 4096, 128 << 10, 8 << 20} {
		view := NewChatView()
		view.SetMemoryBudget(budget)

		tailBudget := max(0, budget/16)
		cacheBudget := view.markdownCacheLimit()
		bufBudget := view.buffer.MaxBytes()
		if bufBudget+tailBudget+cacheBudget > budget {
			t.Fatalf("budget %d overshot: buf=%d tail=%d cache=%d sum=%d",
				budget, bufBudget, tailBudget, cacheBudget, bufBudget+tailBudget+cacheBudget)
		}
	}

	view := NewChatView()
	view.SetMemoryBudget(4096)
	view.AddMessage(strings.Repeat("hello world ", 200), "assistant")
	if retained := view.RetainedBytes(); retained <= 0 {
		t.Fatalf("expected positive RetainedBytes after adding message, got %d", retained)
	}
}
