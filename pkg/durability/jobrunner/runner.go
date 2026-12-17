package jobrunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// DefaultJobTimeout is applied when a JobDocument leaves TimeoutSeconds unset.
	DefaultJobTimeout = 15 * time.Minute

	exitCodeSuccess  = 0
	exitCodeFailed   = 1
	exitCodeTimedOut = 124
	exitCodeCanceled = 130
)

var (
	// ErrAlreadyExecuted is returned when Execute is called more than once on an
	// ephemeral Executor instance.
	ErrAlreadyExecuted = errors.New("ephemeral executor has already executed a job")

	// ErrHandlerNotRegistered indicates no JobHandler is registered for the job kind.
	ErrHandlerNotRegistered = errors.New("job handler not registered")
)

// JobOutput carries the summary and artifact paths produced by a JobHandler.
type JobOutput struct {
	Summary   string
	Artifacts []string
}

// JobHandler executes a single validated JobDocument.
type JobHandler interface {
	Handle(ctx context.Context, doc JobDocument) (JobOutput, error)
}

// JobHandlerFunc adapts a function to the JobHandler interface.
type JobHandlerFunc func(ctx context.Context, doc JobDocument) (JobOutput, error)

// Handle invokes f(ctx, doc).
func (f JobHandlerFunc) Handle(ctx context.Context, doc JobDocument) (JobOutput, error) {
	return f(ctx, doc)
}

// ExecutorOption configures an Executor.
type ExecutorOption func(*Executor)

// WithDefaultTimeout overrides the default per-job execution timeout.
func WithDefaultTimeout(d time.Duration) ExecutorOption {
	return func(e *Executor) {
		if d > 0 {
			e.defaultTimeout = d
		}
	}
}

// WithResultPath configures an atomic JSON JobResult manifest path written
// before Execute returns.
func WithResultPath(path string) ExecutorOption {
	return func(e *Executor) {
		e.resultPath = strings.TrimSpace(path)
	}
}

// WithDSN attaches a runner database DSN that Execute validates against the
// configured RolePolicy before invoking any handler.
func WithDSN(dsn string) ExecutorOption {
	return func(e *Executor) {
		e.dsn = dsn
	}
}

// Executor runs at most one validated job with timeout enforcement, panic
// recovery, DSN least-privilege validation, and atomic JSON result emission.
type Executor struct {
	mu             sync.RWMutex
	handlers       map[JobKind]JobHandler
	defaultTimeout time.Duration
	now            func() time.Time
	resultPath     string
	rolePolicy     RolePolicy
	dsn            string
	executed       atomic.Bool
}

// NewExecutor constructs an ephemeral single-execution job Executor.
func NewExecutor(opts ...ExecutorOption) *Executor {
	e := &Executor{
		handlers:       make(map[JobKind]JobHandler),
		defaultTimeout: DefaultJobTimeout,
		now:            func() time.Time { return time.Now().UTC() },
		rolePolicy:     DefaultRolePolicy(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(e)
		}
	}
	return e
}

// Register binds a JobHandler to kind.
func (e *Executor) Register(kind JobKind, handler JobHandler) error {
	if !kind.Valid() {
		return fmt.Errorf("register job handler: invalid kind %q", kind)
	}
	if handler == nil {
		return fmt.Errorf("register job handler for %q: nil handler", kind)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.handlers[kind] = handler
	return nil
}

// RegisterFunc binds a handler function to kind.
func (e *Executor) RegisterFunc(kind JobKind, fn func(ctx context.Context, doc JobDocument) (JobOutput, error)) error {
	if fn == nil {
		return fmt.Errorf("register job handler for %q: nil function", kind)
	}
	return e.Register(kind, JobHandlerFunc(fn))
}

// Execute validates and runs doc exactly once, enforcing timeout, panic
// recovery, and atomic JobResult persistence.
func (e *Executor) Execute(ctx context.Context, doc JobDocument) (JobResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	started := e.now().UTC()
	res := JobResult{
		Schema:    ResultSchemaVersion,
		JobID:     doc.JobID,
		Kind:      doc.Kind,
		Status:    StatusFailed,
		ExitCode:  exitCodeFailed,
		StartedAt: started,
	}

	if !e.executed.CompareAndSwap(false, true) {
		finished := e.now().UTC()
		res.FinishedAt = finished
		res.DurationMS = durationMS(started, finished)
		res.Error = ErrAlreadyExecuted.Error()
		return res, ErrAlreadyExecuted
	}

	var execErr error

	if err := ValidateJobDocument(doc); err != nil {
		execErr = err
		res.Error = err.Error()
		return e.finalize(res, execErr, started)
	}

	if strings.TrimSpace(e.dsn) != "" {
		if err := e.rolePolicy.ValidateRunnerDSN(e.dsn); err != nil {
			execErr = err
			res.Error = err.Error()
			return e.finalize(res, execErr, started)
		}
	}

	e.mu.RLock()
	handler := e.handlers[doc.Kind]
	e.mu.RUnlock()
	if handler == nil {
		execErr = fmt.Errorf("%w: %s", ErrHandlerNotRegistered, doc.Kind)
		res.Error = execErr.Error()
		return e.finalize(res, execErr, started)
	}

	timeout := e.defaultTimeout
	if doc.TimeoutSeconds > 0 {
		timeout = time.Duration(doc.TimeoutSeconds) * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out, handlerErr := invokeHandlerSafely(runCtx, handler, doc)
	res.Summary = out.Summary
	if len(out.Artifacts) > 0 {
		res.Artifacts = append([]string(nil), out.Artifacts...)
	}

	if handlerErr == nil && runCtx.Err() == nil {
		res.Status = StatusSucceeded
		res.ExitCode = exitCodeSuccess
		return e.finalize(res, nil, started)
	}

	execErr = handlerErr
	if execErr == nil {
		execErr = runCtx.Err()
	}

	switch {
	case errors.Is(execErr, context.DeadlineExceeded) || (errors.Is(runCtx.Err(), context.DeadlineExceeded) && !errors.Is(ctx.Err(), context.Canceled)):
		res.Status = StatusTimedOut
		res.ExitCode = exitCodeTimedOut
		res.Error = execErr.Error()
	case errors.Is(execErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		res.Status = StatusCanceled
		res.ExitCode = exitCodeCanceled
		res.Error = execErr.Error()
	default:
		res.Status = StatusFailed
		res.ExitCode = exitCodeFailed
		res.Error = execErr.Error()
	}

	return e.finalize(res, execErr, started)
}

func (e *Executor) finalize(res JobResult, execErr error, started time.Time) (JobResult, error) {
	finished := e.now().UTC()
	res.FinishedAt = finished
	res.DurationMS = durationMS(started, finished)

	if e.resultPath != "" {
		if writeErr := WriteResultAtomic(e.resultPath, res); writeErr != nil {
			if execErr != nil {
				return res, fmt.Errorf("%w (and failed to write result manifest: %v)", execErr, writeErr)
			}
			return res, writeErr
		}
	}
	return res, execErr
}

func invokeHandlerSafely(ctx context.Context, handler JobHandler, doc JobDocument) (out JobOutput, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("job handler panicked: %v", r)
		}
	}()
	return handler.Handle(ctx, doc)
}

func durationMS(start, end time.Time) int64 {
	if end.Before(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}

// WriteResultAtomic marshals res as indented JSON and atomically writes it to
// path via a sibling temp file and rename.
func WriteResultAtomic(path string, res JobResult) error {
	cleaned := strings.TrimSpace(path)
	if cleaned == "" {
		return errors.New("write job result: empty path")
	}
	if strings.ContainsRune(cleaned, '\x00') {
		return errors.New("write job result: path contains NUL byte")
	}

	payload, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal job result: %w", err)
	}
	payload = append(payload, '\n')

	dir := filepath.Dir(cleaned)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create result directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".buckley-job-result-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp result file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp result file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp result file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp result file: %w", err)
	}
	if err := os.Rename(tmpPath, cleaned); err != nil {
		return fmt.Errorf("rename temp result file to %s: %w", cleaned, err)
	}
	cleanup = false
	if err := syncDirectory(dir); err != nil {
		return err
	}
	return nil
}

func syncDirectory(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		if runtime.GOOS == "windows" {
			return nil
		}
		return fmt.Errorf("open result directory %s for sync: %w", dir, err)
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil && runtime.GOOS != "windows" && !errors.Is(syncErr, errors.ErrUnsupported) && !errors.Is(syncErr, syscall.EINVAL) && !strings.Contains(strings.ToLower(syncErr.Error()), "not supported") {
		return fmt.Errorf("sync result directory %s: %w", dir, syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close result directory %s: %w", dir, closeErr)
	}
	return nil
}
