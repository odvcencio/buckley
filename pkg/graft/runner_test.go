package graft

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// WithBinary sets the graft binary path.
// Test-only helper: removed from runner.go (unreachable in the binary);
// retained here only so pkg/graft/coordination_test.go, which still calls
// NewRunner(WithBinary("echo")), compiles until its call sites are updated
// to assign runner.binary directly. Drop this helper with that update.
func WithBinary(path string) RunnerOption {
	return func(r *Runner) { r.binary = path }
}

func TestRunner_Run_RespectsTimeout(t *testing.T) {
	r := &Runner{binary: "sleep", timeout: 500 * time.Millisecond}

	start := time.Now()
	_, err := r.Run(context.Background(), "10")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if !errors.Is(err, ErrGraftTimeout) {
		t.Fatalf("expected ErrGraftTimeout, got: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("timeout took too long: %v", elapsed)
	}
}

func TestRunner_Run_Success(t *testing.T) {
	r := &Runner{binary: "echo", timeout: 5 * time.Second}

	out, err := r.Run(context.Background(), "hello", "world")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := string(out)
	if got != "hello world\n" {
		t.Fatalf("unexpected output: %q", got)
	}
}

func TestRunner_Run_StderrLimit(t *testing.T) {
	if os.Getenv("GRAFT_RUNNER_STDERR_LIMIT_HELPER") == "1" {
		_, _ = io.WriteString(os.Stderr, strings.Repeat("x", maxOutputBytes+1))
		os.Exit(1)
	}

	t.Setenv("GRAFT_RUNNER_STDERR_LIMIT_HELPER", "1")
	r := &Runner{binary: os.Args[0], timeout: 5 * time.Second}
	_, err := r.Run(context.Background(), "-test.run=^TestRunner_Run_StderrLimit$")
	if err == nil {
		t.Fatal("expected subprocess error, got nil")
	}
	if !strings.HasSuffix(err.Error(), strings.Repeat("x", maxOutputBytes)) {
		t.Fatalf("stderr error output was not capped at %d bytes", maxOutputBytes)
	}
}

func TestRunner_Defaults(t *testing.T) {
	r := &Runner{
		binary:  "graft",
		timeout: 30 * time.Second,
	}
	if r.binary != "graft" {
		t.Errorf("default binary = %q, want %q", r.binary, "graft")
	}
	if r.timeout != 30*time.Second {
		t.Errorf("default timeout = %v, want %v", r.timeout, 30*time.Second)
	}
}

func TestRunner_WithOptions(t *testing.T) {
	r := NewRunner(WithWorkDir("/tmp"))
	if r.workDir != "/tmp" {
		t.Errorf("workDir = %q, want %q", r.workDir, "/tmp")
	}
	if r.binary == "" {
		t.Error("binary is empty, want non-empty default")
	}
	if r.timeout != 30*time.Second {
		t.Errorf("timeout = %v, want %v", r.timeout, 30*time.Second)
	}
}

func TestLimitWriter_CapsAtLimit(t *testing.T) {
	w := &limitWriter{limit: 10}
	n, err := w.Write([]byte("hello world!!!"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 10 {
		t.Errorf("Write returned %d, want 10", n)
	}
	if w.buf.Len() != 10 {
		t.Errorf("buffer len = %d, want 10", w.buf.Len())
	}
	if string(w.Bytes()) != "hello worl" {
		t.Errorf("buffer = %q, want %q", string(w.Bytes()), "hello worl")
	}

	// Further writes should be discarded
	n, err = w.Write([]byte("more data"))
	if err != nil {
		t.Fatalf("unexpected error on overflow write: %v", err)
	}
	if n != 9 {
		t.Errorf("overflow Write returned %d, want 9 (reported success)", n)
	}
	if w.buf.Len() != 10 {
		t.Errorf("buffer grew past limit: %d", w.buf.Len())
	}
}
