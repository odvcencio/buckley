package errors

import (
	"errors"
	"strings"
	"testing"
)

func TestWithContext(t *testing.T) {
	err := &Error{Code: ErrCodeToolExecution, Message: "tool failed"}
	err.WithContext("tool", "go_test")
	err.WithContext("exit_code", 1)

	if err.Context["tool"] != "go_test" {
		t.Error("Context should contain 'tool' key")
	}

	if err.Context["exit_code"] != 1 {
		t.Error("Context should contain 'exit_code' key")
	}

	// Check that context appears in error string
	errStr := err.Error()
	if !strings.Contains(errStr, "tool") || !strings.Contains(errStr, "go_test") {
		t.Error("Error string should include context")
	}
}

func TestWithRetryable(t *testing.T) {
	err := &Error{Code: ErrCodeModelTimeout, Message: "request timed out"}
	err.WithRetryable(true)

	if !err.Retryable {
		t.Error("WithRetryable should set Retryable to true")
	}

	if !err.IsRetryable() {
		t.Error("IsRetryable should return true")
	}
}

func TestError_String(t *testing.T) {
	err := &Error{Code: ErrCodeConfigInvalid, Message: "invalid config value"}
	errStr := err.Error()

	// Should contain code
	if !strings.Contains(errStr, string(ErrCodeConfigInvalid)) {
		t.Error("Error string should contain error code")
	}

	// Should contain message
	if !strings.Contains(errStr, "invalid config value") {
		t.Error("Error string should contain message")
	}
}

func TestError_WithUnderlying(t *testing.T) {
	underlying := errors.New("file not found")
	err := &Error{Code: ErrCodeStorageRead, Message: "failed to read", Underlying: underlying}

	errStr := err.Error()

	if !strings.Contains(errStr, "file not found") {
		t.Error("Error string should include underlying error")
	}

	if !strings.Contains(errStr, "STORAGE_READ") {
		t.Error("Error string should include error code")
	}
}

func TestUnwrap(t *testing.T) {
	underlying := errors.New("underlying")
	err := &Error{Code: ErrCodeInternal, Message: "wrapped", Underlying: underlying}

	unwrapped := err.Unwrap()

	if unwrapped != underlying {
		t.Error("Unwrap should return underlying error")
	}
}

func TestStackTrace(t *testing.T) {
	err := &Error{
		Code:    ErrCodeInternal,
		Message: "test error",
		Stack: []Frame{
			{Function: "m31labs.dev/buckley/pkg/errors.TestStackTrace", File: "types_test.go", Line: 42},
		},
	}

	trace := err.StackTrace()

	if trace == "" {
		t.Error("StackTrace should return non-empty string")
	}

	if !strings.Contains(trace, "Stack trace:") {
		t.Error("StackTrace should contain header")
	}

	// Should contain at least one frame
	if len(err.Stack) == 0 {
		t.Error("Stack should have frames")
	}
}

func TestFrame_String(t *testing.T) {
	frame := Frame{
		Function: "m31labs.dev/buckley/pkg/errors.TestFunc",
		File:     "/path/to/file.go",
		Line:     42,
	}

	str := frame.String()

	if str != frame.Function {
		t.Errorf("Frame.String() = %v, want %v", str, frame.Function)
	}
}

func TestMultipleContext(t *testing.T) {
	err := &Error{Code: ErrCodeTaskFailed, Message: "task execution failed"}
	err.WithContext("task_id", "123")
	err.WithContext("attempt", 2)
	err.WithContext("reason", "timeout")

	if len(err.Context) != 3 {
		t.Errorf("Context should have 3 entries, got %d", len(err.Context))
	}

	errStr := err.Error()
	for _, key := range []string{"task_id", "attempt", "reason"} {
		if !strings.Contains(errStr, key) {
			t.Errorf("Error string should contain context key %q", key)
		}
	}
}

func TestChaining(t *testing.T) {
	// Test method chaining
	err := (&Error{Code: ErrCodeModelAPIError, Message: "API failed"}).
		WithContext("model", "gpt-4").
		WithContext("status_code", 429).
		WithRetryable(true)

	if err.Code != ErrCodeModelAPIError {
		t.Error("Chaining should preserve code")
	}

	if len(err.Context) != 2 {
		t.Error("Chaining should add all context")
	}

	if !err.Retryable {
		t.Error("Chaining should set retryable")
	}
}

func TestErrorCodes_Defined(t *testing.T) {
	// Ensure all error codes are non-empty
	codes := []ErrorCode{
		ErrCodeConfigLoad,
		ErrCodeConfigParse,
		ErrCodeConfigInvalid,
		ErrCodeModelNotFound,
		ErrCodeModelInvalid,
		ErrCodeModelAPIError,
		ErrCodeModelTimeout,
		ErrCodeModelRateLimit,
		ErrCodeStorageRead,
		ErrCodeStorageWrite,
		ErrCodeStorageCorrupt,
		ErrCodeToolNotFound,
		ErrCodeToolExecution,
		ErrCodeToolTimeout,
		ErrCodePlanInvalid,
		ErrCodeTaskFailed,
		ErrCodeSelfHealFailed,
		ErrCodeBudgetExceeded,
		ErrCodeCostTracking,
		ErrCodeInternal,
		ErrCodeInvalidInput,
		ErrCodeNotImplemented,
	}

	for _, code := range codes {
		if code == "" {
			t.Error("Error code should not be empty")
		}
	}
}
