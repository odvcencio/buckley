package builtin

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/debugadapter"
)

// DebugTool owns one local Delve session. The launch token scopes subsequent
// requests even when the registry is shared between conversations.
type DebugTool struct {
	workDirAware
	mu      sync.Mutex
	session *debugadapter.Session
	token   string
	root    string
	cancel  context.CancelFunc
	idle    *time.Timer
}

func (*DebugTool) Name() string { return "debug" }

func (*DebugTool) Description() string {
	return "Requires BUCKLEY_ENABLE_DEBUG=1. Launch and debug a workspace Go package with Delve. Launch builds and executes local code. Use the returned session for subsequent actions. Set breakpoints, then configure to stop on entry. Use wait to read events, threads to find thread IDs, stack for frame IDs, scopes for variable references, and close to terminate. Idle sessions close after five minutes."
}

func (*DebugTool) Parameters() ParameterSchema {
	return ParameterSchema{Type: "object", Required: []string{"action"}, Properties: map[string]PropertySchema{
		"action":    {Type: "string", Enum: []string{"launch", "breakpoints", "configure", "wait", "continue", "pause", "next", "stepIn", "stepOut", "threads", "stack", "scopes", "variables", "close"}},
		"session":   {Type: "string", Description: "Session token returned by launch"},
		"path":      {Type: "string", Description: "Workspace package directory for launch or Go source path for breakpoints"},
		"lines":     {Type: "array", Items: &PropertySchema{Type: "integer"}, Description: "1-based breakpoints in path. An empty array clears them."},
		"thread":    {Type: "integer", Description: "Thread ID for continue, pause, stepping or stack"},
		"frame":     {Type: "integer", Description: "Frame ID for scopes"},
		"reference": {Type: "integer", Description: "Variable reference for variables"},
	}}
}

func (t *DebugTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *DebugTool) ExecuteWithContext(parent context.Context, params map[string]any) (*Result, error) {
	outer, stop := t.execContextWithParent(parent)
	defer stop()
	ctx, cancel := context.WithTimeout(outer, 45*time.Second)
	defer cancel()

	t.mu.Lock()
	defer t.mu.Unlock()
	action, _ := params["action"].(string)
	data, err := t.run(ctx, action, params)
	if err == nil {
		var result *Result
		result, err = boundedToolData(action, data, t.currentMaxOutputBytes())
		if err == nil {
			return result, nil
		}
		if action == "launch" {
			_ = t.closeLocked()
		}
	}
	return &Result{Error: err.Error()}, nil
}

func (t *DebugTool) run(ctx context.Context, action string, params map[string]any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if action != "close" && os.Getenv("BUCKLEY_ENABLE_DEBUG") != "1" {
		return nil, errors.New("debug is disabled. Set BUCKLEY_ENABLE_DEBUG=1 to enable it")
	}
	if t.currentOverlaySession() != nil {
		return nil, errors.New("debug requires a live workspace")
	}
	root, err := filepath.Abs(t.currentWorkDir())
	if err != nil {
		return nil, err
	}
	root = evalSymlinksFallback(root)
	path, _ := params["path"].(string)
	if action == "launch" {
		if t.session != nil {
			return nil, errors.New("close the existing debug session first")
		}
		for key := range params {
			if key != "path" && key != "action" {
				return nil, fmt.Errorf("unsupported launch parameter %q", key)
			}
		}
		target, err := resolvePath(root, path)
		if err != nil {
			return nil, err
		}
		if err := t.readDeniedError(target); err != nil {
			return nil, err
		}
		return t.launch(ctx, root, target)
	}
	if t.session == nil || t.root != root || params["session"] != t.token {
		return nil, errors.New("no matching debug session in this workspace")
	}
	t.resetIdle()
	s := t.session
	switch action {
	case "breakpoints":
		file, err := resolvePath(root, path)
		if err != nil {
			return nil, err
		}
		if filepath.Ext(file) != ".go" {
			return nil, errors.New("breakpoints require a Go source file")
		}
		if err := t.readDeniedError(file); err != nil {
			return nil, err
		}
		lines, err := debugLines(params["lines"])
		if err != nil {
			return nil, err
		}
		return s.SetBreakpoints(ctx, file, lines)
	case "configure":
		return true, s.ConfigurationDone(ctx)
	case "wait":
		select {
		case event, ok := <-s.Client.Events():
			if !ok || event.Event == "terminated" {
				_ = t.closeLocked()
			}
			if !ok {
				return nil, errors.New("debug adapter disconnected")
			}
			return map[string]any{"event": event.Event, "body": event.Body}, nil
		case <-time.After(5 * time.Second):
			return map[string]any{"timeout": true}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	case "threads":
		return s.Threads(ctx)
	case "scopes":
		frame, err := positiveIntParameter("frame", params["frame"])
		if err != nil {
			return nil, err
		}
		return s.Scopes(ctx, frame)
	case "variables":
		ref, err := positiveIntParameter("reference", params["reference"])
		if err != nil {
			return nil, err
		}
		return s.Variables(ctx, ref)
	case "continue", "pause", "next", "stepIn", "stepOut", "stack":
		thread, err := positiveIntParameter("thread", params["thread"])
		if err != nil {
			return nil, err
		}
		switch action {
		case "continue":
			return s.Continue(ctx, thread)
		case "pause":
			return s.Pause(ctx, thread)
		case "stack":
			return s.StackTrace(ctx, thread, 0, 32)
		default:
			return s.Step(ctx, action, thread)
		}
	case "close":
		return true, t.closeLocked()
	default:
		return nil, fmt.Errorf("unsupported debug action %q", action)
	}
}

func debugLines(raw any) ([]int, error) {
	var lines []int
	switch values := raw.(type) {
	case []int:
		lines = values
	case []any:
		for _, n := range values {
			line, err := positiveIntParameter("line", n)
			if err != nil {
				return nil, err
			}
			lines = append(lines, line)
		}
	default:
		return nil, errors.New("lines must be an array of line numbers")
	}
	if len(lines) > 256 {
		return nil, errors.New("at most 256 breakpoints are supported per file")
	}
	return lines, nil
}

func (t *DebugTool) launch(ctx context.Context, root, target string) (any, error) {
	// Launch observes caller cancellation until ownership transfers to the tool.
	lifetime, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(ctx, cancel)
	s, err := debugadapter.Start(lifetime, debugadapter.Config{
		Workspace: root, Package: target, RequestTimeout: 30 * time.Second,
		Environment: []string{"GOPROXY=off", "GONOPROXY=none", "GOVCS=*:off"},
	})
	stopped := stop()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("launch Delve: %w", err)
	}
	if !stopped || ctx.Err() != nil {
		_ = s.Close()
		cancel()
		return nil, ctx.Err()
	}
	t.session, t.cancel, t.token, t.root = s, cancel, rand.Text(), root
	t.resetIdle()
	return map[string]any{"session": t.token}, nil
}

func (t *DebugTool) resetIdle() {
	if t.idle != nil {
		t.idle.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(5*time.Minute, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.idle == timer {
			_ = t.closeLocked()
		}
	})
	t.idle = timer
}

func (t *DebugTool) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closeLocked()
}

func (t *DebugTool) closeLocked() error {
	if t.session == nil {
		return nil
	}
	t.idle.Stop()
	err := t.session.Close()
	t.cancel()
	t.session, t.cancel, t.idle, t.token, t.root = nil, nil, nil, "", ""
	return err
}
