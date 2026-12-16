package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"m31labs.dev/buckley/internal/commandoutput"
)

// resolveBuckleyExecutable (defined in swarm_commit.go) selects the binary
// used for governed CLI runs: a trimmed override first, then the running
// os.Executable(), then a PATH lookup for "buckley".

// validateWorkDirRelativePath resolves raw against workDir (or the process
// working directory when workDir is empty) and returns the cleaned absolute
// path. Paths escaping that boundary — via "..", an absolute path outside
// the workdir, or a symlink — are rejected. Unlike the legacy resolvePath
// behavior for an empty workDir, absolute paths outside the cwd are always
// rejected here: governed CLI scopes must stay inside the active workdir.
func validateWorkDirRelativePath(workDir, raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("path cannot be empty")
	}
	if strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("path %q cannot contain NUL", raw)
	}
	base := strings.TrimSpace(workDir)
	if base == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve working directory: %w", err)
		}
		base = cwd
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return "", fmt.Errorf("invalid workdir: %w", err)
	}
	// Passing a non-empty base keeps resolvePath's containment and symlink
	// checks strict in both the configured and cwd-bound cases.
	return resolvePath(filepath.Clean(absBase), raw)
}

// buckleyCLIRunOptions describes one governed Buckley CLI invocation.
type buckleyCLIRunOptions struct {
	// Executable overrides the Buckley binary; empty resolves the running
	// binary (os.Executable) or a PATH lookup for "buckley".
	Executable string
	// WorkDir is the child process working directory; empty inherits cwd.
	WorkDir string
	// Env holds extra environment variables merged over os.Environ().
	Env map[string]string
	// Timeout bounds the invocation; <= 0 defaults to 2 minutes.
	Timeout time.Duration
	// MaxOutputBytes bounds each captured stream; <= 0 defaults to
	// commandoutput.DefaultCaptureBytes.
	MaxOutputBytes int
	// Args is the required non-empty argv passed to the executable
	// (excluding argv[0]).
	Args []string
	// ParseJSON decodes stdout into data["json"] when it is valid JSON.
	ParseJSON bool
}

const defaultBuckleyCLITimeout = 2 * time.Minute

// runBuckleyCLI executes the Buckley CLI directly (never through a shell)
// with bounded stdout/stderr capture. Timeouts and non-zero exits are
// reported as a failed Result carrying the captured data, mirroring
// CommitChangesTool; a nil error therefore does not imply success — check
// Result.Success. Validation failures (empty Args, unresolvable
// executable) return both a failed Result and a non-nil error.
func runBuckleyCLI(ctx context.Context, opts buckleyCLIRunOptions) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(opts.Args) == 0 {
		err := fmt.Errorf("buckley CLI args required: provide a non-empty argv")
		return &Result{Success: false, Error: err.Error()}, err
	}

	executable := strings.TrimSpace(resolveBuckleyExecutable(opts.Executable))
	if executable == "" {
		err := fmt.Errorf("buckley executable not found. Ensure buckley is built or in PATH")
		return &Result{Success: false, Error: err.Error()}, err
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultBuckleyCLITimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxOutput := opts.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = commandoutput.DefaultCaptureBytes
	}

	// Direct exec, no shell: argv[0] plus arguments only — injection-proof
	// regardless of what the arguments contain.
	cmd := exec.CommandContext(ctx, executable, opts.Args...)
	if dir := strings.TrimSpace(opts.WorkDir); dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = mergeEnv(nil, opts.Env)
	stdout := commandoutput.NewCapture(maxOutput)
	stderr := commandoutput.NewCapture(maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()

	stdoutText, stdoutTruncated := stdout.Finish()
	stderrText, stderrTruncated := stderr.Finish()

	exitCode := -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}

	argsCopy := append([]string(nil), opts.Args...)
	data := map[string]any{
		"command":      executable,
		"args":         argsCopy,
		"stdout":       stdoutText,
		"stderr":       stderrText,
		"stdout_bytes": stdout.TotalBytes(),
		"stderr_bytes": stderr.TotalBytes(),
		"exit_code":    exitCode,
	}
	if stdoutTruncated {
		data["stdout_truncated"] = true
	}
	if stderrTruncated {
		data["stderr_truncated"] = true
	}

	if opts.ParseJSON {
		var parsed any
		if jsonErr := json.Unmarshal([]byte(stdoutText), &parsed); jsonErr == nil {
			data["json"] = parsed
		}
	}

	abridge := stdoutTruncated || stderrTruncated

	if ctx.Err() == context.DeadlineExceeded {
		return &Result{
			Success:       false,
			Error:         fmt.Sprintf("buckley %s timed out after %s", opts.Args[0], timeout),
			Data:          data,
			ShouldAbridge: abridge,
		}, nil
	}

	if runErr != nil {
		detail := strings.TrimSpace(stderrText)
		stream := "stderr"
		if detail == "" {
			detail = strings.TrimSpace(stdoutText)
			stream = "stdout"
		}
		message := fmt.Sprintf("buckley %s failed: %v", opts.Args[0], runErr)
		if len(detail) > 512 {
			message += "; see " + stream + " for bounded diagnostic output"
		} else if detail != "" {
			message += ": " + detail
		}
		return &Result{
			Success:       false,
			Error:         message,
			Data:          data,
			ShouldAbridge: abridge,
		}, nil
	}

	return &Result{
		Success:       true,
		Data:          data,
		ShouldAbridge: abridge,
	}, nil
}
