package agentloop

import "sync"

// RequestBudget is a shared, transient all-in model-request allowance.
// A nil *RequestBudget is unlimited; callers check for nil before acquiring.
type RequestBudget struct {
	mu        sync.Mutex
	remaining int
}

func NewRequestBudget(limit int) *RequestBudget {
	if limit <= 0 {
		return nil
	}
	return &RequestBudget{remaining: limit}
}

func (b *RequestBudget) acquire() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.remaining <= 0 {
		return false
	}
	b.remaining--
	return true
}

func (b *RequestBudget) release() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.remaining++
}

func (b *RequestBudget) Remaining() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.remaining
}
