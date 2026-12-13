package tool

import (
	"context"
	"errors"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestValidationMiddleware_AllowsValid(t *testing.T) {
	called := false
	mw := Validation(ValidationConfig{
		Rules: []ValidationRule{
			{Tool: "echo", Param: "path", Validate: nonEmptyTestValidator},
		},
	}, nil)

	exec := mw(func(ctx *ExecutionContext) (*builtin.Result, error) {
		called = true
		return &builtin.Result{Success: true}, nil
	})

	res, err := exec(&ExecutionContext{
		Context:  context.Background(),
		ToolName: "echo",
		Params:   map[string]any{"path": "ok.txt"},
		Metadata: map[string]any{},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res == nil || !res.Success {
		t.Fatalf("expected success result, got %#v", res)
	}
	if !called {
		t.Fatal("expected base executor to be called")
	}
}

func TestValidationMiddleware_BlocksInvalid(t *testing.T) {
	called := false
	var gotTool, gotParam, gotMsg string
	mw := Validation(ValidationConfig{
		Rules: []ValidationRule{
			{Tool: "write_file", Param: "path", Validate: nonEmptyTestValidator},
		},
	}, func(tool, param, msg string) {
		gotTool = tool
		gotParam = param
		gotMsg = msg
	})

	exec := mw(func(ctx *ExecutionContext) (*builtin.Result, error) {
		called = true
		return &builtin.Result{Success: true}, nil
	})

	res, err := exec(&ExecutionContext{
		Context:  context.Background(),
		ToolName: "write_file",
		Params:   map[string]any{"path": ""},
		Metadata: map[string]any{},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if called {
		t.Fatal("expected base executor to be skipped")
	}
	if res == nil || res.Success {
		t.Fatalf("expected failure result, got %#v", res)
	}
	if gotTool != "write_file" || gotParam != "path" || gotMsg == "" {
		t.Fatalf("unexpected callback values: tool=%q param=%q msg=%q", gotTool, gotParam, gotMsg)
	}
}

func nonEmptyTestValidator(value any) error {
	switch v := value.(type) {
	case nil:
		return errors.New("value required")
	case string:
		if strings.TrimSpace(v) == "" {
			return errors.New("value required")
		}
	case []string:
		if len(v) == 0 {
			return errors.New("value required")
		}
	case []any:
		if len(v) == 0 {
			return errors.New("value required")
		}
	}
	return nil
}
