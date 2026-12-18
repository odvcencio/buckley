package execprogram

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/runledger"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

const (
	maxProgramSessions = 8
	programSessionTTL  = 30 * time.Minute
)

var sessionNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// Only successful stdout is carried across calls. Every invocation gets a new
// sandbox, capability broker and token, and its own evidence chain.
type programSessions struct {
	mu      sync.Mutex
	entries map[string]programSession
}

type programSession struct {
	stdout, outputID string
	expires          time.Time
	busy             bool
}

func (s *programSessions) acquire(name string, now time.Time) (programSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]programSession)
	}
	for key, item := range s.entries {
		if !item.busy && !now.Before(item.expires) {
			delete(s.entries, key)
		}
	}
	entry, exists := s.entries[name]
	if entry.busy {
		return programSession{}, fmt.Errorf("session %q is in use. Retry after it finishes", name)
	}
	if !exists && len(s.entries) >= maxProgramSessions {
		return programSession{}, fmt.Errorf("session limit reached. Reset one of the %d active names", maxProgramSessions)
	}
	entry.busy = true
	s.entries[name] = entry
	return entry, nil
}

func (s *programSessions) release(name string, entry programSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry.outputID == "" {
		delete(s.entries, name)
		return
	}
	entry.busy = false
	s.entries[name] = entry
}

func (t *ProgramTool) resetSession(ctx context.Context, name string) (*builtin.Result, error) {
	prior, err := t.sessions.acquire(name, time.Now())
	if err != nil {
		return &builtin.Result{Error: "exec_program: " + err.Error()}, nil
	}
	event := runledger.Event{
		Type: "exec_program.session_reset", SessionID: t.sessionID, RunID: t.runID,
		Payload: map[string]any{"session": name},
	}
	if prior.outputID != "" {
		event.EvidenceIDs = []string{prior.outputID}
	}
	if _, err = t.ledger.Append(ctx, event); err != nil {
		t.sessions.release(name, prior)
		return nil, fmt.Errorf("exec_program: record session reset: %w", err)
	}
	t.sessions.release(name, programSession{})
	return &builtin.Result{Success: true, Data: map[string]any{"session": name, "reset_session": true}}, nil
}
