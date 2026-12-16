package browser

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type blockingRuntime struct {
	started  chan struct{}
	release  chan struct{}
	session  BrowserSession
	closeMu  sync.Mutex
	closeCnt int
}

func (r *blockingRuntime) NewSession(context.Context, SessionConfig) (BrowserSession, error) {
	close(r.started)
	<-r.release
	return r.session, nil
}

func (r *blockingRuntime) Close() error {
	r.closeMu.Lock()
	r.closeCnt++
	r.closeMu.Unlock()
	return nil
}

type closeTrackingSession struct {
	id       string
	closeMu  sync.Mutex
	closeCnt int
}

func (s *closeTrackingSession) ID() string { return s.id }
func (s *closeTrackingSession) Navigate(context.Context, string) (*Observation, error) {
	return nil, nil
}
func (s *closeTrackingSession) Observe(context.Context, ObserveOptions) (*Observation, error) {
	return nil, nil
}
func (s *closeTrackingSession) Act(context.Context, Action) (*ActionResult, error) {
	return nil, nil
}
func (s *closeTrackingSession) Stream(context.Context, StreamOptions) (<-chan StreamEvent, error) {
	return nil, nil
}
func (s *closeTrackingSession) Close() error {
	s.closeMu.Lock()
	s.closeCnt++
	s.closeMu.Unlock()
	return nil
}

func TestCreateSessionConcurrentWithClose(t *testing.T) {
	session := &closeTrackingSession{id: "session-1"}
	runtime := &blockingRuntime{
		started: make(chan struct{}),
		release: make(chan struct{}),
		session: session,
	}
	manager := NewManager(runtime)

	createResult := make(chan error, 1)
	go func() {
		_, err := manager.CreateSession(context.Background(), SessionConfig{SessionID: session.id})
		createResult <- err
	}()
	<-runtime.started

	if err := manager.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	close(runtime.release)

	if err := <-createResult; !errors.Is(err, ErrUnavailable) {
		t.Fatalf("CreateSession() error = %v, want %v", err, ErrUnavailable)
	}
	if session.closeCnt != 1 {
		t.Errorf("session Close() called %d times, want 1", session.closeCnt)
	}
	if _, ok := manager.GetSession(session.id); ok {
		t.Error("session was added after manager closed")
	}
}
