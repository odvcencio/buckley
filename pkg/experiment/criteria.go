package experiment

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// maxCommandOutputBytes bounds stdout/stderr captured from experiment
	// child processes so a runaway command cannot exhaust memory.
	maxCommandOutputBytes = 2 << 20 // 2 MiB
	// defaultCriterionCommandTimeout bounds a criterion command when the
	// caller supplied no deadline.
	defaultCriterionCommandTimeout = 2 * time.Minute
	// defaultGitDiffTimeout bounds `git diff --numstat` when collecting
	// worktree diff stats.
	defaultGitDiffTimeout = 30 * time.Second
)

// cappedWriter is an io.Writer that retains at most limit bytes and silently
// discards the remainder (reporting all input consumed) so a child process
// neither blocks on a full pipe nor grows memory without bound.
type cappedWriter struct {
	mu        sync.Mutex
	buf       []byte
	limit     int
	truncated bool
}

func newCappedWriter(limit int) *cappedWriter {
	if limit < 0 {
		limit = 0
	}
	return &cappedWriter{limit: limit}
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if remaining := w.limit - len(w.buf); remaining > 0 {
		n := len(p)
		if n > remaining {
			n = remaining
		}
		w.buf = append(w.buf, p[:n]...)
		if n < len(p) {
			w.truncated = true
		}
	} else if len(p) > 0 {
		w.truncated = true
	}
	return len(p), nil
}

func (w *cappedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.buf)
}

func (w *cappedWriter) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.buf...)
}

func (w *cappedWriter) Truncated() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.truncated
}

// withDefaultTimeout applies timeout only when ctx carries no deadline, so
// an explicit caller deadline (shorter or longer) is always preserved.
func withDefaultTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

// EvaluateCriteria evaluates success criteria for a run and returns evaluations.
// Trusted commands receive the model output verbatim on stdin; it is never interpolated into commands, arguments, environment, or paths.
func EvaluateCriteria(ctx context.Context, worktreePath string, workingDir string, output string, criteria []SuccessCriterion) []CriterionEvaluation {
	worktreePath = strings.TrimSpace(worktreePath)
	if worktreePath == "" || len(criteria) == 0 {
		return nil
	}

	if ctx == nil {
		ctx = context.Background()
	}

	workDir := resolveWorkingDir(worktreePath, workingDir)
	evals := make([]CriterionEvaluation, 0, len(criteria))

	for _, crit := range criteria {
		if crit.ID == 0 {
			continue
		}
		if crit.Type == CriterionManual {
			evals = append(evals, CriterionEvaluation{
				CriterionID: crit.ID,
				Passed:      false,
				Score:       0,
				Details:     "manual check required",
				EvaluatedAt: time.Now(),
			})
			continue
		}

		passed, details := evaluateCriterion(ctx, workDir, output, crit)
		score := 0.0
		if passed {
			score = 1.0
		}
		evals = append(evals, CriterionEvaluation{
			CriterionID: crit.ID,
			Passed:      passed,
			Score:       score,
			Details:     details,
			EvaluatedAt: time.Now(),
		})
	}

	return evals
}

func evaluateCriterion(ctx context.Context, workDir string, output string, crit SuccessCriterion) (bool, string) {
	switch crit.Type {
	case CriterionContains:
		if crit.Target == "" {
			return false, "empty criterion target"
		}
		return strings.Contains(output, crit.Target), ""
	case CriterionFileExists:
		if crit.Target == "" {
			return false, "empty criterion target"
		}
		path := crit.Target
		if !filepath.IsAbs(path) {
			path = filepath.Join(workDir, path)
		}
		_, err := os.Stat(path)
		if err != nil {
			return false, err.Error()
		}
		return true, ""
	case CriterionCommand, CriterionTestPass:
		return runCriterionCommand(ctx, workDir, crit.Target, output)
	default:
		return false, fmt.Sprintf("unsupported criterion type: %s", crit.Type)
	}
}

func runCriterionCommand(ctx context.Context, workDir string, command string, modelOutput string) (bool, string) {
	command = strings.TrimSpace(command)
	if command == "" {
		return false, "empty command"
	}

	ctx, cancel := withDefaultTimeout(ctx, defaultCriterionCommandTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = workDir
	cmd.Stdin = strings.NewReader(modelOutput)
	// Bound draining of inherited stdin/stdout pipes: if descendants keep them
	// open after the verifier exits or its context expires, WaitDelay stops the
	// wait from blocking indefinitely. This does not terminate every descendant.
	cmd.WaitDelay = 250 * time.Millisecond
	captured := newCappedWriter(maxCommandOutputBytes)
	cmd.Stdout = captured
	cmd.Stderr = captured
	err := cmd.Run()
	details := strings.TrimSpace(captured.String())
	if captured.Truncated() {
		details += "\n[output truncated]"
	}
	if err != nil {
		if details == "" {
			details = err.Error()
		} else {
			details = fmt.Sprintf("%s\n%v", details, err)
		}
		return false, truncateDetails(details, 800)
	}
	return true, truncateDetails(details, 800)
}

func resolveWorkingDir(worktreePath string, workingDir string) string {
	workingDir = strings.TrimSpace(workingDir)
	if workingDir == "" {
		return worktreePath
	}
	if filepath.IsAbs(workingDir) {
		return workingDir
	}
	return filepath.Join(worktreePath, workingDir)
}

func truncateDetails(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}
