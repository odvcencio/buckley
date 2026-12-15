package builtin

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"
)

// WorkspaceVerificationTool runs foreground checks through the session's
// configured shell, including its sandbox, work directory, and time limits.
// The check runs in the live workspace, so it sees every edit made so far.
type WorkspaceVerificationTool struct {
	*ShellCommandTool
	mu              sync.RWMutex
	declaredCommand string
	wrapper         string
}

func NewWorkspaceVerificationTool(shell *ShellCommandTool) *WorkspaceVerificationTool {
	tool := &WorkspaceVerificationTool{ShellCommandTool: shell}
	envWrapper := strings.TrimSpace(os.Getenv("BUCKLEY_VERIFICATION_WRAPPER"))
	if envWrapper != "" && ValidateVerificationWrapper(envWrapper) == nil {
		tool.wrapper = envWrapper
	}
	return tool
}

// SetDeclaredCommand records the coordinator-declared workspace command
// (for example a scripts/ check) that this tool additionally accepts when
// it also passes CoordinatorVerificationCommandRejection.
func (t *WorkspaceVerificationTool) SetDeclaredCommand(cmd string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.declaredCommand = strings.TrimSpace(cmd)
}

// SetWrapper sets the verification wrapper (see ValidateVerificationWrapper)
// prepended to accepted commands that do not already carry it. An empty
// wrapper clears it.
func (t *WorkspaceVerificationTool) SetWrapper(wrapper string) error {
	if err := ValidateVerificationWrapper(wrapper); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.wrapper = strings.TrimSpace(wrapper)
	return nil
}

// AcceptsCommand reports whether command is an accepted verification
// command or exactly the declared coordinator command.
func (t *WorkspaceVerificationTool) AcceptsCommand(command string) bool {
	if VerificationCommandRejection(command) == "" {
		return true
	}
	t.mu.RLock()
	declared := t.declaredCommand
	t.mu.RUnlock()
	return declared != "" && strings.TrimSpace(command) == declared && CoordinatorVerificationCommandRejection(command) == ""
}

// wrapperTokensAlreadyApplied reports whether command's leading fields
// already carry wrapper, or a local-heavy wrapper of their own.
func wrapperTokensAlreadyApplied(wrapper, command string) bool {
	wrapperFields := strings.Fields(wrapper)
	if len(wrapperFields) == 0 {
		return false
	}
	fields := strings.Fields(command)
	if len(fields) >= len(wrapperFields) {
		matches := true
		for i := range wrapperFields {
			if fields[i] != wrapperFields[i] {
				matches = false
				break
			}
		}
		if matches {
			return true
		}
	}
	stripped := stripVerificationWrappers(fields)
	if len(stripped) == 0 {
		return false
	}
	return hasLocalHeavyWrapper(fields[:len(fields)-len(stripped)])
}

func (t *WorkspaceVerificationTool) Name() string { return "run_verification" }
func (t *WorkspaceVerificationTool) Description() string {
	return "Run one build, test, vet, or lint command in the current workspace, with your latest edits in place, and record its exit status as verification. Call it after your last change. " +
		VerificationCommandHelp() +
		" Other commands are not verification: use run_shell for them. If the workspace has no test or build command, do not call this tool; say in your final answer that the change is unverified and why."
}
func (t *WorkspaceVerificationTool) TrustedVerification() bool { return true }
func (t *WorkspaceVerificationTool) Parameters() ParameterSchema {
	schema := t.ShellCommandTool.Parameters()
	delete(schema.Properties, "interactive")
	command := schema.Properties["command"]
	command.Description = "One accepted check in plain words, for example `go test ./...`, `go vet ./...`, `make check`, `npm test`, `cargo test`, or `pytest`. See the tool description for the full list."
	schema.Properties["command"] = command
	return schema
}

// wrappedCommand prepends the configured wrapper to command unless it is
// unset or already applied; otherwise it returns the trimmed command.
func (t *WorkspaceVerificationTool) wrappedCommand(command string) string {
	t.mu.RLock()
	wrapper := t.wrapper
	t.mu.RUnlock()
	trimmed := strings.TrimSpace(command)
	if wrapper != "" && !wrapperTokensAlreadyApplied(wrapper, trimmed) {
		return wrapper + " " + trimmed
	}
	return trimmed
}

func (t *WorkspaceVerificationTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}
func (t *WorkspaceVerificationTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	command, _ := params["command"].(string)
	if parseBoolParam(params["interactive"], false) {
		return rejectedVerification("an interactive terminal is not a foreground check"), nil
	}
	if !t.AcceptsCommand(command) {
		reason := VerificationCommandRejection(command)
		if reason == "" {
			reason = "unrecognized verification command"
		}
		return rejectedVerification(reason), nil
	}
	rewritten := t.wrappedCommand(command)
	var (
		res     *Result
		execErr error
	)
	if rewritten != command && rewritten != strings.TrimSpace(command) {
		paramsCopy := maps.Clone(params)
		if paramsCopy == nil {
			paramsCopy = map[string]any{}
		}
		paramsCopy["command"] = rewritten
		res, execErr = t.ShellCommandTool.ExecuteWithContext(ctx, paramsCopy)
	} else {
		res, execErr = t.ShellCommandTool.ExecuteWithContext(ctx, params)
	}
	compactVerificationOutput(res)
	return res, execErr
}

func compactVerificationOutput(res *Result) {
	if res == nil || res.Success || res.Data == nil {
		return
	}
	stdout, _ := res.Data["stdout"].(string)
	if stdout == "" {
		return
	}
	lines := strings.Split(stdout, "\n")
	if len(lines) <= 40 {
		return
	}
	passNoiseCount := 0
	hasFailure := false
	for _, line := range lines {
		if isGoTestPassNoiseLine(line) {
			passNoiseCount++
		}
		if strings.Contains(line, "--- FAIL:") || strings.HasPrefix(line, "FAIL\t") || strings.HasPrefix(line, "FAIL ") || strings.Contains(line, ".go:") {
			hasFailure = true
		}
	}
	if passNoiseCount < 5 || !hasFailure {
		return
	}

	out := make([]string, 0, len(lines))
	var pendingNoise []string
	flushNoise := func(beforeFailure bool) {
		if len(pendingNoise) == 0 {
			return
		}
		var trailing []string
		if beforeFailure {
			for len(pendingNoise) > 0 {
				trimmed := strings.TrimSpace(pendingNoise[len(pendingNoise)-1])
				if strings.HasPrefix(trimmed, "=== RUN ") || strings.HasPrefix(trimmed, "=== CONT ") {
					trailing = append(trailing, pendingNoise[len(pendingNoise)-1])
					pendingNoise = pendingNoise[:len(pendingNoise)-1]
					continue
				}
				break
			}
		}
		switch len(pendingNoise) {
		case 0:
		case 1:
			out = append(out, pendingNoise[0])
		default:
			out = append(out, fmt.Sprintf("[... %d passing test lines omitted ...]", len(pendingNoise)))
		}
		for i := len(trailing) - 1; i >= 0; i-- {
			out = append(out, trailing[i])
		}
		pendingNoise = pendingNoise[:0]
	}
	for _, line := range lines {
		if isGoTestPassNoiseLine(line) {
			pendingNoise = append(pendingNoise, line)
			continue
		}
		flushNoise(true)
		out = append(out, line)
	}
	flushNoise(false)

	compacted := strings.Join(out, "\n")
	res.Data["stdout"] = compacted
	if res.DisplayData != nil {
		res.DisplayData["stdout"] = compacted
	}
}

func isGoTestPassNoiseLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "=== RUN ") ||
		strings.HasPrefix(trimmed, "=== PAUSE ") ||
		strings.HasPrefix(trimmed, "=== CONT ") ||
		strings.HasPrefix(trimmed, "--- PASS:") ||
		strings.HasPrefix(trimmed, "ok  \t") ||
		strings.HasPrefix(trimmed, "ok\t") ||
		strings.HasPrefix(trimmed, "?   \t") ||
		strings.HasPrefix(trimmed, "?\t")
}

// rejectedVerification reports a call refused before launch. It is marked as
// not run, so the completion contract records an unavailable check instead of
// a failed one, and the message says how to fix the call.
func rejectedVerification(reason string) *Result {
	return &Result{
		Success: false,
		Error:   "run_verification did not run and nothing was executed: " + reason + ". This is not a test failure. " + VerificationCommandHelp(),
		Data:    verificationNotRun(VerificationStatusRejected, reason),
	}
}
