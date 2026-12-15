package builtin

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/sandbox"
)

const maxShellProgressBytes = 32 * 1024

type shellOutputSinkKey struct{}

// ShellOutputSink receives bounded live output from a shell invocation.
type ShellOutputSink func(stream, text string)

// WithShellOutputSink attaches a live-output receiver to a shell context.
func WithShellOutputSink(ctx context.Context, sink ShellOutputSink) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, shellOutputSinkKey{}, sink)
}

type shellProgressWriter struct {
	mu        *sync.Mutex
	sink      ShellOutputSink
	stream    string
	remaining int
}

func wrapSerializedShellSink(sink ShellOutputSink) ShellOutputSink {
	if sink == nil {
		return nil
	}
	var mu sync.Mutex
	return func(stream, text string) {
		mu.Lock()
		defer mu.Unlock()
		sink(stream, text)
	}
}

func newShellProgressWriter(ctx context.Context, stream string) *shellProgressWriter {
	sink, _ := ctx.Value(shellOutputSinkKey{}).(ShellOutputSink)
	return &shellProgressWriter{mu: &sync.Mutex{}, sink: sink, stream: stream, remaining: maxShellProgressBytes}
}

func (w *shellProgressWriter) Write(p []byte) (int, error) {
	written := len(p)
	if w == nil || w.sink == nil || len(p) == 0 {
		return written, nil
	}
	if w.mu != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
	}
	if w.remaining <= 0 {
		return written, nil
	}
	visible := p
	if len(visible) > w.remaining {
		visible = visible[:w.remaining]
	}
	w.remaining -= len(visible)
	w.sink(w.stream, string(visible))
	return written, nil
}

const (
	interactiveTerminalEnv  = "BUCKLEY_INTERACTIVE_TERMINAL"
	shellDefaultTimeoutEnv  = "BUCKLEY_SHELL_TIMEOUT_SECONDS"
	tmuxWindowName          = "Buckley interactive"
	defaultShellTimeoutSecs = 120
	maxShellTimeoutSecs     = 600
)

// ShellCommandTool runs bash commands (assumed to be sandboxed in container)
type ShellCommandTool struct {
	workDirAware
	shellMu          sync.RWMutex
	containerEnabled bool
	composeFile      string
	containerService string
	containerWorkDir string
	sandboxConfig    sandbox.Config
	sandboxEnabled   bool
	outputEvidence   evidence.Store
	outputSessionID  string
	commandWrapper   func(bin string, args []string) (string, []string, string)
	commandExecutor  func(ctx context.Context, command, dir string, env []string, stdout, stderr io.Writer) (int, error)
}

type shellExecSnapshot struct {
	containerEnabled bool
	composeFile      string
	containerService string
	sandboxConfig    sandbox.Config
	sandboxEnabled   bool
	outputEvidence   evidence.Store
	outputSessionID  string
	commandWrapper   func(bin string, args []string) (string, []string, string)
	commandExecutor  func(ctx context.Context, command, dir string, env []string, stdout, stderr io.Writer) (int, error)
	workDir          string
	env              map[string]string
	maxOutputBytes   int
}

func (t *ShellCommandTool) snapshotExecConfig() shellExecSnapshot {
	t.shellMu.RLock()
	snap := shellExecSnapshot{
		containerEnabled: t.containerEnabled,
		composeFile:      t.composeFile,
		containerService: t.containerService,
		sandboxConfig:    t.sandboxConfig,
		sandboxEnabled:   t.sandboxEnabled,
		outputEvidence:   t.outputEvidence,
		outputSessionID:  t.outputSessionID,
		commandWrapper:   t.commandWrapper,
		commandExecutor:  t.commandExecutor,
	}
	t.shellMu.RUnlock()
	snap.workDir = strings.TrimSpace(t.currentWorkDir())
	snap.env = t.currentEnv()
	snap.maxOutputBytes = t.currentMaxOutputBytes()
	return snap
}

func (t *ShellCommandTool) SetCommandWrapper(fn func(bin string, args []string) (string, []string, string)) {
	if t != nil {
		t.shellMu.Lock()
		t.commandWrapper = fn
		t.shellMu.Unlock()
	}
}

func (t *ShellCommandTool) SetCommandExecutor(fn func(ctx context.Context, command, dir string, env []string, stdout, stderr io.Writer) (int, error)) {
	if t != nil {
		t.shellMu.Lock()
		t.commandExecutor = fn
		t.shellMu.Unlock()
	}
}

// SetOutputEvidence configures durable capture for shell output beyond the preview.
func (t *ShellCommandTool) SetOutputEvidence(store evidence.Store, sessionID string) {
	if t == nil {
		return
	}
	t.shellMu.Lock()
	t.outputEvidence = store
	t.outputSessionID = sessionID
	t.shellMu.Unlock()
}

// ConfigureContainerMode enables docker compose execution for commands.
func (t *ShellCommandTool) ConfigureContainerMode(composeFile, service, workDir string) {
	if t == nil {
		return
	}
	t.shellMu.Lock()
	defer t.shellMu.Unlock()
	if composeFile == "" {
		t.containerEnabled = false
		t.composeFile = ""
		t.containerService = ""
		t.containerWorkDir = ""
		return
	}
	t.containerEnabled = true
	t.composeFile = composeFile
	t.containerService = service
	if t.containerService == "" {
		t.containerService = "dev"
	}
	t.containerWorkDir = workDir
}

func (t *ShellCommandTool) Name() string {
	return "run_shell"
}

func (t *ShellCommandTool) Description() string {
	return "Execute a shell command and return stdout, stderr, and exit code."
}

func (t *ShellCommandTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"command": {
				Type:        "string",
				Description: "Shell command to execute",
			},
			"timeout_seconds": {
				Type:        "integer",
				Description: "Timeout in seconds (default 120, max 600)",
				Default:     defaultShellTimeoutSeconds(),
			},
			"interactive": {
				Type:        "boolean",
				Description: "Run in interactive terminal mode",
				Default:     false,
			},
		},
		Required: []string{"command"},
	}
}

func defaultShellTimeoutSeconds() int {
	if raw := strings.TrimSpace(os.Getenv(shellDefaultTimeoutEnv)); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			if parsed > maxShellTimeoutSecs {
				return maxShellTimeoutSecs
			}
			if parsed > 0 {
				return parsed
			}
		}
	}
	return defaultShellTimeoutSecs
}

// SetSandboxConfig configures command sandboxing.
// Accepts any value and type-asserts to sandbox.Config so that the
// registry can pass the config without importing the sandbox package.
func (t *ShellCommandTool) SetSandboxConfig(cfg any) {
	if t == nil {
		return
	}
	sc, ok := cfg.(sandbox.Config)
	if !ok {
		return
	}
	t.shellMu.Lock()
	t.sandboxConfig = sc
	t.sandboxEnabled = true
	t.shellMu.Unlock()
}

func (t *ShellCommandTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *ShellCommandTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	cmd, ok := params["command"].(string)
	if !ok || strings.TrimSpace(cmd) == "" {
		return &Result{Success: false, Error: "command parameter must be a non-empty string"}, nil
	}

	defaultTimeout := defaultShellTimeoutSeconds()
	timeout := parseInt(params["timeout_seconds"], defaultTimeout)
	explicitTimeout := params["timeout_seconds"] != nil
	if timeout <= 0 || timeout > maxShellTimeoutSecs {
		timeout = defaultTimeout
	}

	interactive := parseBoolParam(params["interactive"], false)
	if interactive && !explicitTimeout {
		timeout = 0 // allow long-lived interactive sessions unless user overrides
	}

	snap := t.snapshotExecConfig()
	if snap.sandboxEnabled && !snap.containerEnabled {
		sandboxCfg := sandboxConfigFromSnapshot(snap)
		if err := sandbox.New(sandboxCfg).Validate(cmd); err != nil {
			return &Result{Success: false, Error: "sandbox blocked command: " + err.Error()}, nil
		}
	}

	if interactive {
		if snap.containerEnabled {
			return &Result{
				Success: false,
				Error:   "interactive shell sessions are not supported when container execution is enabled",
			}, nil
		}
		if ctx == nil {
			ctx = context.Background()
		}
		info, err := t.runInteractiveCommand(ctx, cmd, timeout)
		if err != nil {
			return &Result{
				Success: false,
				Error:   fmt.Sprintf("failed to run interactive command: %v", err),
			}, nil
		}
		note := info.Note
		data := map[string]any{
			"command":     cmd,
			"interactive": true,
			"note":        note,
			"tmux":        info.UsedTmux,
			"launcher":    info.Launcher,
		}
		return &Result{
			Success:       true,
			Data:          data,
			DisplayData:   map[string]any{"message": note},
			ShouldAbridge: true,
		}, nil
	}

	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := timeoutContext(ctx, timeout)
	defer cancel()

	if sink, ok := ctx.Value(shellOutputSinkKey{}).(ShellOutputSink); ok && sink != nil {
		ctx = WithShellOutputSink(ctx, wrapSerializedShellSink(sink))
	}
	scope := evidence.CommandOutputScopeFromContext(ctx)
	if scope.Store == nil {
		scope = evidence.CommandOutputScope{Store: snap.outputEvidence, SessionID: snap.outputSessionID}
	}
	previewBytes := snap.maxOutputBytes
	if scope.Store != nil && (previewBytes <= 0 || previewBytes > maxShellEvidencePreviewBytes) {
		previewBytes = maxShellEvidencePreviewBytes
	}
	stdout := shellOutputCapture{preview: newLimitedBuffer(previewBytes), retain: scope.Store != nil}
	stderr := shellOutputCapture{preview: newLimitedBuffer(previewBytes), retain: scope.Store != nil}
	defer stdout.close()
	defer stderr.close()
	out := io.MultiWriter(&stdout, newShellProgressWriter(ctx, "stdout"))
	diagnostic := io.MultiWriter(&stderr, newShellProgressWriter(ctx, "stderr"))
	var err error
	var remote containerCommandState
	var execExitCode int
	var hasExecCode bool
	if snap.containerEnabled {
		remote, err = runContainerCommandWithConfig(ctx, snap, cmd, out, diagnostic)
	} else if snap.commandExecutor != nil {
		execExitCode, err = snap.commandExecutor(ctx, cmd, snap.workDir, mergeEnv(nil, snap.env), out, diagnostic)
		hasExecCode = true
	} else {
		bin, args := "bash", []string{"-lc", cmd}
		dir := snap.workDir
		if snap.commandWrapper != nil {
			wBin, wArgs, wDir := snap.commandWrapper(bin, args)
			if wBin != "" {
				bin = wBin
				args = wArgs
			}
			if wDir != "" {
				dir = wDir
			}
		}
		command := exec.CommandContext(ctx, bin, args...)
		command.Dir = dir
		configureCommandCancellation(command)
		command.Env = mergeEnv(command.Env, snap.env)
		command.Stdout, command.Stderr = out, diagnostic
		err = command.Run()
	}
	cause := ctx.Err()
	if snap.containerEnabled && remote.complete && remote.accepted {
		cause = nil
	}
	if snap.containerEnabled && cause != nil && err == nil {
		err = cause
	}

	exitCode := 0
	executionError := ""
	if hasExecCode && err == nil && execExitCode != 0 {
		exitCode = execExitCode
		executionError = fmt.Sprintf("command exited with code %d", exitCode)
	}
	if err != nil {
		exitCode = -1
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else if hasExecCode && execExitCode >= 0 {
			exitCode = execExitCode
		}
		switch cause {
		case context.Canceled:
			executionError = "command interrupted by user"
		case context.DeadlineExceeded:
			executionError = "command timed out (deadline exceeded)"
		default:
			if exitCode >= 0 {
				executionError = fmt.Sprintf("command exited with code %d", exitCode)
			} else {
				executionError = fmt.Sprintf("command failed: %v", err)
			}
		}
	}

	succeeded := err == nil && (!hasExecCode || execExitCode == 0)

	stdoutStr := strings.TrimRight(stdout.preview.String(), "\n")
	stderrStr := strings.TrimRight(stderr.preview.String(), "\n")
	data := map[string]any{
		"command":   cmd,
		"stdout":    stdoutStr,
		"stderr":    stderrStr,
		"exit_code": exitCode,
	}
	if err != nil && cause == context.Canceled {
		data["canceled"] = true
	}
	if err != nil && cause == context.DeadlineExceeded {
		data["timed_out"] = true
	}
	if snap.containerEnabled && remote.attempted && (cause != nil || !remote.complete) {
		data["remote_stopped"] = remote.stopped
		data["outcome_unknown"] = true
		if !remote.stopped {
			executionError += "; remote termination could not be verified, inspect before retrying"
		}
	}
	if stdout.preview.Truncated() || stderr.preview.Truncated() {
		retainCtx, retainCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer retainCancel()
		stdout.record(retainCtx, scope, "stdout", data)
		stderr.record(retainCtx, scope, "stderr", data)
	}

	result := &Result{
		Success: succeeded,
		Data:    data,
		Error:   executionError,
	}
	if stdout.preview.Truncated() || stderr.preview.Truncated() {
		result.ShouldAbridge = true
		result.DisplayData = maps.Clone(data)
	}

	return result, nil
}

func sandboxConfigFromSnapshot(snap shellExecSnapshot) sandbox.Config {
	cfg := snap.sandboxConfig
	cfg.AllowedPaths = append([]string{}, cfg.AllowedPaths...)
	cfg.DeniedPaths = append([]string{}, cfg.DeniedPaths...)
	cfg.AllowedCommands = append([]string{}, cfg.AllowedCommands...)
	cfg.DeniedCommands = append([]string{}, cfg.DeniedCommands...)

	workDir := strings.TrimSpace(snap.workDir)
	if cfg.WorkspacePath == "" && workDir != "" {
		cfg.WorkspacePath = workDir
	}
	if workDir != "" {
		if len(cfg.AllowedPaths) == 0 {
			cfg.AllowedPaths = []string{workDir}
		} else if !containsPath(cfg.AllowedPaths, workDir) {
			cfg.AllowedPaths = append(cfg.AllowedPaths, workDir)
		}
	}

	return cfg
}

func containsPath(paths []string, target string) bool {
	for _, path := range paths {
		if strings.TrimSpace(path) == target {
			return true
		}
	}
	return false
}

type interactiveLaunchResult struct {
	Note         string
	UsedExternal bool
	UsedTmux     bool
	Launcher     string
}

func (t *ShellCommandTool) runInteractiveCommand(ctx context.Context, cmd string, timeout int) (*interactiveLaunchResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	wrapped := wrapInteractiveCommand(cmd)

	if inTmux() {
		if err := runTmuxInteractive(ctx, wrapped, timeout); err == nil {
			return &interactiveLaunchResult{
				Note:         fmt.Sprintf("Interactive shell running in tmux window \"%s\".", tmuxWindowName),
				UsedExternal: true,
				UsedTmux:     true,
				Launcher:     "tmux",
			}, nil
		}
	}

	if launcher := findTerminalLauncher(); launcher != nil {
		if err := launcher.run(ctx, wrapped, timeout); err == nil {
			return &interactiveLaunchResult{
				Note:         fmt.Sprintf("Interactive session opened via %s.", launcher.name),
				UsedExternal: true,
				Launcher:     launcher.name,
			}, nil
		}
	}

	if err := runAttachedInteractive(ctx, wrapped, timeout); err != nil {
		return nil, err
	}
	return &interactiveLaunchResult{
		Note:     "Running interactive session in current terminal.",
		Launcher: "current_terminal",
	}, nil
}

type terminalLauncher struct {
	name           string
	binary         string
	args           []string
	requireDisplay bool
	runFn          func(ctx context.Context, shellCmd string, timeout int) error
}

func (tl *terminalLauncher) run(ctx context.Context, shellCmd string, timeout int) error {
	if tl == nil {
		return fmt.Errorf("no launcher configured")
	}
	if tl.runFn != nil {
		return tl.runFn(ctx, shellCmd, timeout)
	}
	if tl.requireDisplay && !hasGUIEnvironment() {
		return fmt.Errorf("display not available")
	}
	if _, err := exec.LookPath(tl.binary); err != nil {
		return err
	}
	args := make([]string, 0, len(tl.args))
	placeholderFound := false
	for _, arg := range tl.args {
		if arg == "%s" {
			args = append(args, shellCmd)
			placeholderFound = true
		} else {
			args = append(args, arg)
		}
	}
	if !placeholderFound {
		args = append(args, shellCmd)
	}

	ctx, cancel := timeoutContext(ctx, timeout)
	defer cancel()

	command := exec.CommandContext(ctx, tl.binary, args...)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	command.Stdin = os.Stdin
	return command.Run()
}

func findTerminalLauncher() *terminalLauncher {
	if custom := strings.TrimSpace(os.Getenv(interactiveTerminalEnv)); custom != "" {
		if launcher := parseCustomLauncher(custom); launcher != nil {
			return launcher
		}
	}

	switch runtime.GOOS {
	case "linux", "freebsd", "openbsd":
		for _, candidate := range linuxTerminalCandidates() {
			if _, err := exec.LookPath(candidate.binary); err == nil {
				return candidate
			}
		}
	case "darwin":
		if _, err := exec.LookPath("osascript"); err == nil {
			return &terminalLauncher{
				name:   "mac_osascript_terminal",
				binary: "osascript",
				runFn:  runAppleScriptTerminal,
			}
		}
	}
	return nil
}

func linuxTerminalCandidates() []*terminalLauncher {
	return []*terminalLauncher{
		{
			name:           "x-terminal-emulator",
			binary:         "x-terminal-emulator",
			requireDisplay: true,
			args:           []string{"-T", "Buckley Interactive", "-e", "bash", "-lc", "%s"},
		},
		{
			name:           "gnome-terminal",
			binary:         "gnome-terminal",
			requireDisplay: true,
			args:           []string{"--title", "Buckley Interactive", "--", "bash", "-lc", "%s"},
		},
		{
			name:           "konsole",
			binary:         "konsole",
			requireDisplay: true,
			args:           []string{"-e", "bash", "-lc", "%s"},
		},
		{
			name:           "xfce4-terminal",
			binary:         "xfce4-terminal",
			requireDisplay: true,
			args:           []string{"-T", "Buckley Interactive", "-e", "bash", "-lc", "%s"},
		},
		{
			name:           "kitty",
			binary:         "kitty",
			requireDisplay: true,
			args:           []string{"bash", "-lc", "%s"},
		},
		{
			name:           "alacritty",
			binary:         "alacritty",
			requireDisplay: true,
			args:           []string{"-e", "bash", "-lc", "%s"},
		},
		{
			name:           "wezterm",
			binary:         "wezterm",
			requireDisplay: true,
			args:           []string{"start", "--", "bash", "-lc", "%s"},
		},
		{
			name:           "xterm",
			binary:         "xterm",
			requireDisplay: true,
			args:           []string{"-T", "Buckley Interactive", "-e", "bash", "-lc", "%s"},
		},
	}
}

func parseCustomLauncher(def string) *terminalLauncher {
	parts := strings.Fields(def)
	if len(parts) == 0 {
		return nil
	}
	return &terminalLauncher{
		name:   "custom",
		binary: parts[0],
		args: func() []string {
			args := make([]string, len(parts)-1)
			for i := 1; i < len(parts); i++ {
				if parts[i] == "{{cmd}}" {
					args[i-1] = "%s"
				} else {
					args[i-1] = parts[i]
				}
			}
			return args
		}(),
		requireDisplay: false,
	}
}

func inTmux() bool {
	return strings.TrimSpace(os.Getenv("TMUX")) != ""
}

func runTmuxInteractive(ctx context.Context, shellCmd string, timeout int) error {
	token := fmt.Sprintf("buckley-interactive-%d", time.Now().UnixNano())
	windowCmd := fmt.Sprintf("trap 'tmux wait-for -S %[1]s' EXIT; %s", token, shellCmd)

	ctx, cancel := timeoutContext(ctx, timeout)
	defer cancel()

	newWindow := exec.CommandContext(ctx, "tmux", "new-window", "-dn", tmuxWindowName, "bash", "-lc", windowCmd)
	newWindow.Stdout = os.Stdout
	newWindow.Stderr = os.Stderr
	newWindow.Stdin = os.Stdin
	if err := newWindow.Run(); err != nil {
		return err
	}

	waitCmd := exec.CommandContext(ctx, "tmux", "wait-for", token)
	waitCmd.Stdout = os.Stdout
	waitCmd.Stderr = os.Stderr
	waitCmd.Stdin = os.Stdin
	return waitCmd.Run()
}

func runAppleScriptTerminal(ctx context.Context, shellCmd string, timeout int) error {
	escaped := escapeAppleScript(shellCmd)
	script := fmt.Sprintf(`tell application "Terminal"
	activate
	set newTab to do script "%s"
	delay 0.5
	repeat
		try
			if busy of newTab is false then exit repeat
		on error
			exit repeat
		end try
		delay 1
	end repeat
end tell`, escaped)

	ctx, cancel := timeoutContext(ctx, timeout)
	defer cancel()

	command := exec.CommandContext(ctx, "osascript", "-e", script)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	return command.Run()
}

func runAttachedInteractive(ctx context.Context, shellCmd string, timeout int) error {
	ctx, cancel := timeoutContext(ctx, timeout)
	defer cancel()

	fmt.Println("No GUI terminal detected. Running interactive command in current terminal...")
	command := exec.CommandContext(ctx, "bash", "-lc", shellCmd)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	command.Stdin = os.Stdin
	return command.Run()
}

func wrapInteractiveCommand(cmd string) string {
	wd, err := os.Getwd()
	if err != nil {
		wd = "."
	}
	prompt := `printf '\nCommand finished. Close this window or press Enter to exit...\n'; read -r _`
	return fmt.Sprintf("cd %s && %s; %s", shellEscapeSingleQuotes(wd), cmd, prompt)
}

func shellEscapeSingleQuotes(input string) string {
	return "'" + strings.ReplaceAll(input, "'", `'\''`) + "'"
}

func escapeAppleScript(cmd string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		"\n", `\n`,
		"\r", `\r`,
		"\t", `\t`,
	)
	return replacer.Replace(cmd)
}

func hasGUIEnvironment() bool {
	if runtime.GOOS == "darwin" {
		return true
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "freebsd" || runtime.GOOS == "openbsd" {
		if os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" {
			return true
		}
	}
	return false
}

func parseBoolParam(value any, defaultVal bool) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		default:
			return defaultVal
		}
	default:
		return defaultVal
	}
}

func timeoutContext(parent context.Context, timeout int) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if timeout <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, time.Duration(timeout)*time.Second)
}
