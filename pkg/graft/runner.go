package graft

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"
)

const maxOutputBytes = 16 * 1024 * 1024 // 16MB

var (
	ErrGraftTimeout = errors.New("graft: process timed out")
	ErrGraftKilled  = errors.New("graft: process killed")
)

// Runner executes graft commands with timeouts and process isolation.
type Runner struct {
	binary  string
	workDir string
	timeout time.Duration
}

// RunnerOption configures a Runner.
type RunnerOption func(*Runner)

// WithWorkDir sets the working directory for graft commands.
func WithWorkDir(dir string) RunnerOption {
	return func(r *Runner) { r.workDir = dir }
}

// NewRunner creates a Runner with the given options.
// Defaults: binary auto-detected via LookPath("graft"), timeout=30s.
func NewRunner(opts ...RunnerOption) *Runner {
	binary := "graft"
	if p, err := exec.LookPath("graft"); err == nil {
		binary = p
	}
	return newRunner(binary, opts...)
}

func newRunner(binary string, opts ...RunnerOption) *Runner {
	r := &Runner{
		binary:  binary,
		timeout: 30 * time.Second,
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Run executes a graft command with the configured guards.
// Output is capped at maxOutputBytes. On timeout, ErrGraftTimeout is returned.
func (r *Runner) Run(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, r.binary, args...)

	if r.workDir != "" {
		cmd.Dir = r.workDir
	}

	cmd.SysProcAttr = sysProcAttr()

	var stdout limitWriter
	stdout.limit = maxOutputBytes
	var stderr limitWriter
	stderr.limit = maxOutputBytes

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		return stdout.Bytes(), r.classifyError(ctx, err, stderr.Bytes())
	}
	return stdout.Bytes(), nil
}

func (r *Runner) classifyError(ctx context.Context, err error, stderrOut []byte) error {
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("%w: %s", ErrGraftTimeout, string(stderrOut))
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && isKillSignal(exitErr) {
		return fmt.Errorf("%w: %s", ErrGraftKilled, string(stderrOut))
	}

	return fmt.Errorf("graft: %w: %s", err, string(stderrOut))
}

// limitWriter is an io.Writer that caps total bytes written.
type limitWriter struct {
	buf   bytes.Buffer
	limit int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	remaining := w.limit - w.buf.Len()
	if remaining <= 0 {
		return len(p), nil // discard but report success
	}
	if len(p) > remaining {
		p = p[:remaining]
	}
	return w.buf.Write(p)
}

func (w *limitWriter) Bytes() []byte {
	return w.buf.Bytes()
}

var _ io.Writer = (*limitWriter)(nil)
