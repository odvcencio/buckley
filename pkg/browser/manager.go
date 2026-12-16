package browser

import (
	"context"
	"fmt"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/telemetry"
)

// Manager tracks active browser sessions for a runtime.
type Manager struct {
	runtime  Runtime
	sessions map[string]BrowserSession
	mu       sync.Mutex
	metrics  *Metrics
	closed   bool
}

// instrumentedSession wraps a BrowserSession to record metrics.
type instrumentedSession struct {
	inner   BrowserSession
	metrics *Metrics
}

func (s *instrumentedSession) ID() string {
	return s.inner.ID()
}

func (s *instrumentedSession) Navigate(ctx context.Context, url string) (*Observation, error) {
	start := time.Now()
	obs, err := s.inner.Navigate(ctx, url)
	if s.metrics != nil {
		s.metrics.RecordNavigate(s.inner.ID(), url, time.Since(start))
	}
	return obs, err
}

func (s *instrumentedSession) Observe(ctx context.Context, opts ObserveOptions) (*Observation, error) {
	start := time.Now()
	obs, err := s.inner.Observe(ctx, opts)
	if s.metrics != nil {
		s.metrics.RecordObserve(s.inner.ID(), time.Since(start), opts)
	}
	return obs, err
}

func (s *instrumentedSession) Act(ctx context.Context, action Action) (*ActionResult, error) {
	start := time.Now()
	result, err := s.inner.Act(ctx, action)
	if s.metrics != nil {
		s.metrics.RecordAction(s.inner.ID(), action.Type, err == nil, time.Since(start))
	}
	return result, err
}

func (s *instrumentedSession) Stream(ctx context.Context, opts StreamOptions) (<-chan StreamEvent, error) {
	return s.inner.Stream(ctx, opts)
}

func (s *instrumentedSession) Close() error {
	return s.inner.Close()
}

// NewManager creates a Manager backed by the provided runtime.
func NewManager(runtime Runtime) *Manager {
	return &Manager{
		runtime:  runtime,
		sessions: make(map[string]BrowserSession),
		metrics:  NewMetrics(),
	}
}

// EnableTelemetry wires the manager to a telemetry hub for metrics reporting.
func (m *Manager) EnableTelemetry(hub *telemetry.Hub, sessionID string) {
	if m == nil || m.metrics == nil {
		return
	}
	m.metrics.EnableTelemetry(hub, sessionID)
}

// Metrics returns the current metrics snapshot.
func (m *Manager) Metrics() MetricsSnapshot {
	if m == nil || m.metrics == nil {
		return MetricsSnapshot{}
	}
	return m.metrics.Snapshot()
}

// CreateSession allocates a new browser session.
func (m *Manager) CreateSession(ctx context.Context, cfg SessionConfig) (BrowserSession, error) {
	if m == nil || m.runtime == nil {
		return nil, ErrUnavailable
	}
	if cfg.SessionID == "" {
		return nil, fmt.Errorf("session_id is required")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrUnavailable
	}
	if _, exists := m.sessions[cfg.SessionID]; exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("session already exists: %s", cfg.SessionID)
	}
	// Insert nil placeholder to reserve the ID while unlocked
	m.sessions[cfg.SessionID] = nil
	m.mu.Unlock()

	sess, err := m.runtime.NewSession(ctx, cfg)
	if err != nil {
		m.mu.Lock()
		if sess, exists := m.sessions[cfg.SessionID]; exists && sess == nil {
			delete(m.sessions, cfg.SessionID)
		}
		m.mu.Unlock()
		return nil, err
	}

	// Wrap the session to record metrics
	wrapped := &instrumentedSession{inner: sess, metrics: m.metrics}

	m.mu.Lock()
	current, exists := m.sessions[cfg.SessionID]
	if m.closed || !exists || current != nil {
		if exists && current == nil {
			delete(m.sessions, cfg.SessionID)
		}
		m.mu.Unlock()
		_ = sess.Close()
		return nil, ErrUnavailable
	}
	m.sessions[cfg.SessionID] = wrapped
	m.mu.Unlock()

	if m.metrics != nil {
		m.metrics.RecordSessionCreated(cfg.SessionID)
	}
	return wrapped, nil
}

// GetSession returns a session by ID.
func (m *Manager) GetSession(sessionID string) (BrowserSession, bool) {
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[sessionID]
	return sess, ok
}

// CloseSession closes and removes a session.
func (m *Manager) CloseSession(sessionID string) error {
	if m == nil {
		return ErrUnavailable
	}
	m.mu.Lock()
	sess, ok := m.sessions[sessionID]
	if ok {
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()
	if !ok || sess == nil {
		return ErrSessionClosed
	}
	err := sess.Close()
	if m.metrics != nil {
		m.metrics.RecordSessionClosed(sessionID)
	}
	return err
}

// Close closes all sessions and releases the runtime.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	m.closed = true
	sessions := make([]BrowserSession, 0, len(m.sessions))
	for _, sess := range m.sessions {
		sessions = append(sessions, sess)
	}
	m.sessions = make(map[string]BrowserSession)
	m.mu.Unlock()

	var lastErr error
	for _, sess := range sessions {
		if sess == nil {
			continue
		}
		if err := sess.Close(); err != nil {
			lastErr = err
		}
	}
	if m.runtime != nil {
		if err := m.runtime.Close(); err != nil {
			lastErr = err
		}
	}
	return lastErr
}
