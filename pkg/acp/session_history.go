package acp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/oklog/ulid/v2"
)

// SessionHistory lets a host opt into durable ACP sessions. Open returns nil
// for unknown sessions and for IDs outside the requested workspace.
type SessionHistory interface {
	Create(ctx context.Context, session *AgentSession, forkFrom string) error
	Open(ctx context.Context, params LoadSessionParams) (*AgentSession, error)
	Replay(ctx context.Context, session *AgentSession, stream StreamFunc) error
	List(ctx context.Context, cwd string) ([]SessionInfo, error)
	SetMode(id, mode string) error
}

type SessionInfo struct {
	SessionID string    `json:"sessionId"`
	Cwd       string    `json:"cwd"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type ListSessionsParams struct {
	Cwd string `json:"cwd,omitempty"`
}

type ListSessionsResult struct {
	Sessions []SessionInfo `json:"sessions"`
}

func (a *Agent) handleSessionList(ctx context.Context, req *Request) {
	if a.handlers.History == nil {
		_ = a.transport.SendError(req.ID, ErrCodeMethodNotFound, "Method not found", req.Method)
		return
	}
	var params ListSessionsParams
	if len(req.Params) > 0 && json.Unmarshal(req.Params, &params) != nil {
		_ = a.transport.SendError(req.ID, ErrCodeInvalidParams, "Invalid params", nil)
		return
	}
	sessions, err := a.handlers.History.List(ctx, params.Cwd)
	if err != nil {
		_ = a.transport.SendError(req.ID, ErrCodeInternal, "Unable to list sessions", nil)
		return
	}
	if sessions == nil {
		sessions = []SessionInfo{}
	}
	_ = a.transport.SendResponse(req.ID, ListSessionsResult{Sessions: sessions})
}

func (a *Agent) configureSession(ctx context.Context, session *AgentSession) {
	if fn := a.handlers.OnSessionModes; fn != nil {
		if modes, err := fn(ctx, session); err == nil && modes != nil {
			session.Modes = modes
			for _, mode := range modes.AvailableModes {
				if mode.ID == session.Mode {
					modes.CurrentModeID = session.Mode
					break
				}
			}
			if modes.CurrentModeID != "" {
				session.Mode = modes.CurrentModeID
			}
		}
	}
	if fn := a.handlers.OnSessionConfigOptions; fn != nil {
		if options, err := fn(ctx, session); err == nil {
			session.ConfigOptions = options
		}
	}
}

func (a *Agent) createSession(ctx context.Context, req *Request, session *AgentSession, forkFrom string) {
	a.configureSession(ctx, session)
	if history := a.handlers.History; history != nil {
		if err := history.Create(ctx, session, forkFrom); err != nil {
			_ = a.transport.SendError(req.ID, ErrCodeInternal, "Unable to create session", nil)
			return
		}
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	a.sessionsMu.Lock()
	a.sessions[session.ID] = session
	a.sessionsMu.Unlock()
	_ = a.transport.SendResponse(req.ID, NewSessionResult{SessionID: session.ID, Modes: session.Modes, ConfigOptions: session.ConfigOptions})
	a.notifyCommands(ctx, session)
}

func (a *Agent) notifyCommands(ctx context.Context, session *AgentSession) {
	if fn := a.handlers.OnSessionCommands; fn != nil {
		if commands, err := fn(ctx, session); err == nil && len(commands) > 0 {
			_ = a.transport.SendNotification("session/update", SessionUpdateNotification{
				SessionID: session.ID, Update: NewAvailableCommandsUpdate(commands),
			})
		}
	}
}

func (a *Agent) restoreSession(ctx context.Context, req *Request, params LoadSessionParams) {
	session, err := a.handlers.History.Open(ctx, params)
	if err != nil {
		_ = a.transport.SendError(req.ID, ErrCodeInternal, "Unable to open session", nil)
		return
	}
	if session == nil {
		_ = a.transport.SendError(req.ID, ErrCodeSessionNotFound, "Session not found", params.SessionID)
		return
	}

	if req.Method == "session/fork" {
		session.ID, session.CreatedAt = ulid.Make().String(), time.Now()
		a.createSession(ctx, req, session, params.SessionID)
		return
	}
	a.configureSession(ctx, session)
	if req.Method == "session/load" {
		err = a.handlers.History.Replay(ctx, session, func(update SessionUpdate) error {
			return a.transport.SendNotification("session/update", SessionUpdateNotification{SessionID: session.ID, Update: update})
		})
		if err != nil {
			_ = a.transport.SendError(req.ID, ErrCodeInternal, "Unable to replay session", nil)
			return
		}
	}

	a.sessionsMu.Lock()
	if live := a.sessions[session.ID]; live != nil {
		session = live
	} else {
		a.sessions[session.ID] = session
	}
	a.sessionsMu.Unlock()
	session.mu.Lock()
	defer session.mu.Unlock()
	result := LoadSessionResult{Modes: session.Modes, ConfigOptions: session.ConfigOptions}
	_ = a.transport.SendResponse(req.ID, result)
	a.notifyCommands(ctx, session)
}
