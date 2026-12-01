package tool

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

// mockSandboxExecutor implements SandboxExecutor for testing.
type mockSandboxExecutor struct {
	execFunc func(ctx context.Context, req SandboxRequest) (*SandboxResult, error)
	readyErr error
	closed   bool
}

func (m *mockSandboxExecutor) Execute(ctx context.Context, req SandboxRequest) (*SandboxResult, error) {
	if m.execFunc != nil {
		return m.execFunc(ctx, req)
	}
	return &SandboxResult{ExitCode: 0, Stdout: "ok"}, nil
}

func (m *mockSandboxExecutor) Ready(ctx context.Context) error {
	return m.readyErr
}

func (m *mockSandboxExecutor) Close() error {
	m.closed = true
	return nil
}

func TestDockerSandboxMiddleware_RunShell(t *testing.T) {
	executor := &mockSandboxExecutor{
		execFunc: func(_ context.Context, req SandboxRequest) (*SandboxResult, error) {
			if req.Command != "echo hello" {
				t.Errorf("expected command 'echo hello', got %q", req.Command)
			}
			if req.ToolName != "run_shell" {
				t.Errorf("expected tool name 'run_shell', got %q", req.ToolName)
			}
			return &SandboxResult{
				ExitCode: 0,
				Stdout:   "hello\n",
				Duration: 100 * time.Millisecond,
			}, nil
		},
	}

	nextCalled := false
	next := func(ctx *ExecutionContext) (*builtin.Result, error) {
		nextCalled = true
		return &builtin.Result{Success: true}, nil
	}

	mw := DockerSandboxMiddleware(executor, func(string) string { return "execute" })
	handler := mw(next)

	result, err := handler(&ExecutionContext{
		Context:  context.Background(),
		ToolName: "run_shell",
		Params:   map[string]any{"command": "echo hello"},
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Success {
		t.Errorf("expected success, got error: %s", result.Error)
	}
	if result.Data["stdout"] != "hello\n" {
		t.Errorf("expected stdout 'hello\\n', got %v", result.Data["stdout"])
	}
	if nextCalled {
		t.Error("next should not be called when sandbox intercepts")
	}
}

func TestDockerSandboxMiddleware_ReadOnlyPassthrough(t *testing.T) {
	executor := &mockSandboxExecutor{}
	nextCalled := false
	next := func(ctx *ExecutionContext) (*builtin.Result, error) {
		nextCalled = true
		return &builtin.Result{Success: true}, nil
	}

	mw := DockerSandboxMiddleware(executor, func(string) string { return "read" })
	handler := mw(next)

	result, err := handler(&ExecutionContext{
		Context:  context.Background(),
		ToolName: "read_file",
		Params:   map[string]any{"path": "/tmp/test.go"},
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Success {
		t.Errorf("expected success")
	}
	if !nextCalled {
		t.Error("next should be called for non-sandboxed tools")
	}
}

func TestDockerSandboxMiddleware_NilSandbox(t *testing.T) {
	nextCalled := false
	next := func(ctx *ExecutionContext) (*builtin.Result, error) {
		nextCalled = true
		return &builtin.Result{Success: true}, nil
	}

	mw := DockerSandboxMiddleware(nil, func(string) string { return "" })
	handler := mw(next)

	_, err := handler(&ExecutionContext{
		Context:  context.Background(),
		ToolName: "run_shell",
		Params:   map[string]any{"command": "echo test"},
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !nextCalled {
		t.Error("next should be called when sandbox is nil")
	}
}

func TestDockerSandboxMiddleware_NonZeroExit(t *testing.T) {
	executor := &mockSandboxExecutor{
		execFunc: func(_ context.Context, req SandboxRequest) (*SandboxResult, error) {
			return &SandboxResult{
				ExitCode: 1,
				Stderr:   "error: something failed",
			}, nil
		},
	}

	next := func(ctx *ExecutionContext) (*builtin.Result, error) {
		t.Error("next should not be called")
		return nil, nil
	}

	mw := DockerSandboxMiddleware(executor, func(string) string { return "execute" })
	handler := mw(next)

	result, err := handler(&ExecutionContext{
		Context:  context.Background(),
		ToolName: "run_shell",
		Params:   map[string]any{"command": "false"},
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Success {
		t.Error("expected failure for non-zero exit")
	}
	if result.Data["exit_code"] != 1 {
		t.Errorf("expected exit code 1, got %v", result.Data["exit_code"])
	}
}

func TestDockerSandboxMiddleware_ExecuteError(t *testing.T) {
	executor := &mockSandboxExecutor{
		execFunc: func(_ context.Context, req SandboxRequest) (*SandboxResult, error) {
			return nil, fmt.Errorf("connection refused")
		},
	}

	mw := DockerSandboxMiddleware(executor, func(string) string { return "execute" })
	handler := mw(func(ctx *ExecutionContext) (*builtin.Result, error) {
		return nil, nil
	})

	result, err := handler(&ExecutionContext{
		Context:  context.Background(),
		ToolName: "run_shell",
		Params:   map[string]any{"command": "echo test"},
	})

	if err != nil {
		t.Fatalf("unexpected error (should be in result): %v", err)
	}
	if result.Success {
		t.Error("expected failure")
	}
	if result.Error == "" {
		t.Error("expected error message in result")
	}
}

func TestDockerSandboxMiddleware_RunTests(t *testing.T) {
	executor := &mockSandboxExecutor{
		execFunc: func(_ context.Context, req SandboxRequest) (*SandboxResult, error) {
			if req.ToolName != "run_tests" {
				t.Errorf("expected run_tests, got %s", req.ToolName)
			}
			return &SandboxResult{ExitCode: 0, Stdout: "PASS"}, nil
		},
	}

	mw := DockerSandboxMiddleware(executor, func(string) string { return "execute" })
	handler := mw(func(ctx *ExecutionContext) (*builtin.Result, error) {
		t.Error("next should not be called")
		return nil, nil
	})

	result, err := handler(&ExecutionContext{
		Context:  context.Background(),
		ToolName: "run_tests",
		Params:   map[string]any{"command": "go test ./..."},
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Success {
		t.Errorf("expected success, got: %s", result.Error)
	}
}

func TestDockerSandboxMiddleware_EmptyCommand(t *testing.T) {
	executor := &mockSandboxExecutor{}
	nextCalled := false
	next := func(ctx *ExecutionContext) (*builtin.Result, error) {
		nextCalled = true
		return &builtin.Result{Success: true}, nil
	}

	mw := DockerSandboxMiddleware(executor, func(string) string { return "execute" })
	handler := mw(next)

	_, _ = handler(&ExecutionContext{
		Context:  context.Background(),
		ToolName: "run_shell",
		Params:   map[string]any{"command": ""},
	})

	if !nextCalled {
		t.Error("next should be called when command is empty (passthrough)")
	}
}

func TestDockerSandboxMiddleware_RunTestsStructuredParams(t *testing.T) {
	var captured SandboxRequest
	executor := &mockSandboxExecutor{
		execFunc: func(_ context.Context, req SandboxRequest) (*SandboxResult, error) {
			captured = req
			return &SandboxResult{ExitCode: 0, Stdout: "PASS"}, nil
		},
	}

	nextCalled := false
	mw := DockerSandboxMiddleware(executor, func(string) string { return "execute" })
	handler := mw(func(ctx *ExecutionContext) (*builtin.Result, error) {
		nextCalled = true
		return &builtin.Result{Success: true}, nil
	})

	result, err := handler(&ExecutionContext{
		Context:  context.Background(),
		ToolName: "run_tests",
		Params: map[string]any{
			"path":            "pkg/tool",
			"pattern":         "TestFoo'; touch /tmp/pwn",
			"coverage":        true,
			"verbose":         true,
			"timeout_seconds": float64(45),
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if nextCalled {
		t.Fatal("run_tests fell back to host execution despite active Docker sandbox")
	}
	if !result.Success {
		t.Fatalf("expected success, got error: %s", result.Error)
	}
	if captured.ToolName != "run_tests" {
		t.Errorf("ToolName = %q, want run_tests", captured.ToolName)
	}
	if captured.Timeout != 45*time.Second {
		t.Errorf("Timeout = %v, want 45s", captured.Timeout)
	}
	if !strings.Contains(captured.Command, "go test -cover -v -run 'TestFoo'\\''") {
		t.Errorf("expected safely single-quoted pattern in synthesized command, got %q", captured.Command)
	}
	if !strings.Contains(captured.Command, "'./pkg/tool'") {
		t.Errorf("expected workspace test path in synthesized command, got %q", captured.Command)
	}
}

func TestDockerSandboxMiddleware_RunTestsEmptyAndUnsafeParamsNeverFallback(t *testing.T) {
	t.Run("empty params route to sandbox", func(t *testing.T) {
		calledSandbox := false
		executor := &mockSandboxExecutor{
			execFunc: func(_ context.Context, req SandboxRequest) (*SandboxResult, error) {
				calledSandbox = true
				if req.Command == "" {
					t.Error("expected synthesized command for empty run_tests params")
				}
				return &SandboxResult{ExitCode: 0, Stdout: "ok"}, nil
			},
		}
		nextCalled := false
		handler := DockerSandboxMiddleware(executor, nil)(func(ctx *ExecutionContext) (*builtin.Result, error) {
			nextCalled = true
			return &builtin.Result{Success: true}, nil
		})
		res, err := handler(&ExecutionContext{
			Context:  context.Background(),
			ToolName: "run_tests",
			Params:   map[string]any{},
		})
		if err != nil || !res.Success || !calledSandbox || nextCalled {
			t.Fatalf("empty run_tests params: res=%+v err=%v calledSandbox=%v nextCalled=%v", res, err, calledSandbox, nextCalled)
		}
	})

	t.Run("escaping path fails closed", func(t *testing.T) {
		nextCalled := false
		handler := DockerSandboxMiddleware(&mockSandboxExecutor{}, nil)(func(ctx *ExecutionContext) (*builtin.Result, error) {
			nextCalled = true
			return &builtin.Result{Success: true}, nil
		})
		res, err := handler(&ExecutionContext{
			Context:  context.Background(),
			ToolName: "run_tests",
			Params:   map[string]any{"path": "../../etc"},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if nextCalled || res.Success {
			t.Fatalf("expected fail-closed result for escaping path, got nextCalled=%v res=%+v", nextCalled, res)
		}
	})

	t.Run("invalid run_code fails closed", func(t *testing.T) {
		nextCalled := false
		handler := DockerSandboxMiddleware(&mockSandboxExecutor{}, nil)(func(ctx *ExecutionContext) (*builtin.Result, error) {
			nextCalled = true
			return &builtin.Result{Success: true}, nil
		})
		res, err := handler(&ExecutionContext{
			Context:  context.Background(),
			ToolName: "run_code",
			Params:   map[string]any{},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if nextCalled || res.Success {
			t.Fatalf("expected fail-closed result for invalid run_code, got nextCalled=%v res=%+v", nextCalled, res)
		}
	})
}

func TestConfigureDockerSandbox_FailsClosedWhenUnavailable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	reg := NewEmptyRegistry()
	hostCalled := false
	reg.Register(&stubTool{
		name: "run_shell",
		exec: func(map[string]any) (*builtin.Result, error) {
			hostCalled = true
			return &builtin.Result{Success: true}, nil
		},
	})
	reg.Register(&stubTool{
		name: "run_tests",
		exec: func(map[string]any) (*builtin.Result, error) {
			hostCalled = true
			return &builtin.Result{Success: true}, nil
		},
	})

	cfg := config.DefaultConfig()
	cfg.Sandbox.DockerSandbox.Enabled = true
	cfg.Sandbox.DockerSandbox.Image = "ubuntu:24.04"

	err := reg.ConfigureDockerSandbox(cfg, t.TempDir())
	if err == nil {
		t.Fatal("expected ConfigureDockerSandbox to return error when docker is unavailable")
	}

	for _, call := range []struct {
		name   string
		params map[string]any
	}{
		{"run_shell", map[string]any{"command": "echo should-not-run"}},
		{"run_tests", map[string]any{"path": "."}},
	} {
		res, execErr := reg.ExecuteWithContext(context.Background(), call.name, call.params)
		if execErr != nil {
			t.Fatalf("%s returned error: %v", call.name, execErr)
		}
		if res.Success || !strings.Contains(res.Error, "docker sandbox") {
			t.Fatalf("%s expected fail-closed docker sandbox error, got %+v", call.name, res)
		}
	}
	if hostCalled {
		t.Fatal("tool executed on host after Docker sandbox failed to initialize")
	}
}

type stubTool struct {
	name string
	exec func(map[string]any) (*builtin.Result, error)
}

func (s *stubTool) Name() string                                        { return s.name }
func (s *stubTool) Description() string                                 { return "stub" }
func (s *stubTool) Parameters() builtin.ParameterSchema                 { return builtin.ParameterSchema{Type: "object"} }
func (s *stubTool) Execute(params map[string]any) (*builtin.Result, error) { return s.exec(params) }
