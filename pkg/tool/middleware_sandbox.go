package tool

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/tool/builtin"
)

// sandboxedTools are tool names that should be routed through the Docker sandbox.
var sandboxedTools = map[string]bool{
	"run_shell": true,
	"run_code":  true,
	"run_tests": true,
}

// DockerSandboxMiddleware intercepts shell-executing tools and routes them
// through the provided SandboxExecutor. Read-only tools pass through untouched.
func DockerSandboxMiddleware(sandbox SandboxExecutor, kindLookup func(string) string) Middleware {
	return func(next Executor) Executor {
		return func(ctx *ExecutionContext) (*builtin.Result, error) {
			if sandbox == nil || ctx == nil {
				return next(ctx)
			}

			toolName := strings.TrimSpace(ctx.ToolName)
			if !sandboxedTools[toolName] {
				return next(ctx)
			}

			command, err := extractCommand(toolName, ctx.Params)
			if err != nil {
				return &builtin.Result{
					Success: false,
					Error:   fmt.Sprintf("docker sandbox: %v", err),
				}, nil
			}
			if command == "" {
				return next(ctx)
			}

			execCtx := ctx.Context
			if execCtx == nil {
				execCtx = context.Background()
			}

			req := SandboxRequest{
				Command:  command,
				ToolName: toolName,
			}
			if workDir, ok := ctx.Params["working_directory"].(string); ok && workDir != "" {
				req.WorkDir = workDir
			}
			if timeout := extractSandboxTimeout(ctx.Params); timeout > 0 {
				req.Timeout = timeout
			}

			result, err := sandbox.Execute(execCtx, req)
			if err != nil {
				return &builtin.Result{
					Success: false,
					Error:   fmt.Sprintf("docker sandbox: %v", err),
				}, nil
			}

			return sandboxResultToBuiltin(result), nil
		}
	}
}

func extractSandboxTimeout(params map[string]any) time.Duration {
	if params == nil {
		return 0
	}
	for _, key := range []string{"timeout", "timeout_seconds"} {
		switch v := params[key].(type) {
		case float64:
			if v > 0 {
				return time.Duration(v) * time.Second
			}
		case int:
			if v > 0 {
				return time.Duration(v) * time.Second
			}
		case int64:
			if v > 0 {
				return time.Duration(v) * time.Second
			}
		}
	}
	return 0
}

func extractCommand(toolName string, params map[string]any) (string, error) {
	switch toolName {
	case "run_shell":
		if params == nil {
			return "", nil
		}
		if cmd, ok := params["command"].(string); ok {
			return strings.TrimSpace(cmd), nil
		}
		return "", nil
	case "run_tests":
		if params != nil {
			if cmd, ok := params["command"].(string); ok && strings.TrimSpace(cmd) != "" {
				return strings.TrimSpace(cmd), nil
			}
		}
		return synthesizeRunTestsCommand(params)
	case "run_code":
		command, err := builtin.DynamicCodeCommand(params)
		if err != nil {
			return "", fmt.Errorf("unable to build sandboxed run_code command: %w", err)
		}
		if strings.TrimSpace(command) == "" {
			return "", fmt.Errorf("empty sandboxed run_code command")
		}
		return command, nil
	}
	return "", nil
}

// synthesizeRunTestsCommand builds a POSIX shell command to execute inside the
// Docker sandbox for RunTestsTool's structured parameters (path, pattern,
// coverage, verbose) so run_tests never falls back to host execution.
func synthesizeRunTestsCommand(params map[string]any) (string, error) {
	testPath := "."
	pattern := ""
	coverage := false
	verbose := false
	if params != nil {
		if raw, exists := params["path"]; exists && raw != nil {
			p, ok := raw.(string)
			if !ok {
				return "", fmt.Errorf("run_tests path must be a string")
			}
			p = strings.TrimSpace(p)
			if p != "" {
				testPath = p
			}
		}
		if raw, exists := params["pattern"]; exists && raw != nil {
			pat, ok := raw.(string)
			if !ok {
				return "", fmt.Errorf("run_tests pattern must be a string")
			}
			pattern = pat
		}
		if cov, ok := params["coverage"].(bool); ok {
			coverage = cov
		}
		if v, ok := params["verbose"].(bool); ok {
			verbose = v
		}
	}

	if strings.ContainsRune(testPath, '\x00') || strings.ContainsRune(pattern, '\x00') {
		return "", fmt.Errorf("run_tests parameters must not contain NUL bytes")
	}
	cleanPath := filepath.ToSlash(filepath.Clean(testPath))
	if filepath.IsAbs(testPath) || cleanPath == ".." || strings.HasPrefix(cleanPath, "../") {
		return "", fmt.Errorf("run_tests path %q escapes workspace", testPath)
	}

	goPath := cleanPath
	if goPath == "." {
		goPath = "./..."
	} else if !strings.HasPrefix(goPath, ".") {
		goPath = "./" + goPath
	}

	goArgs := []string{"go", "test"}
	if coverage {
		goArgs = append(goArgs, "-cover")
	}
	if verbose {
		goArgs = append(goArgs, "-v")
	}
	if pattern != "" {
		goArgs = append(goArgs, "-run", shellSingleQuote(pattern))
	}
	goArgs = append(goArgs, shellSingleQuote(goPath))

	pytestArgs := []string{"pytest"}
	if coverage {
		pytestArgs = append(pytestArgs, "--cov")
	}
	if verbose {
		pytestArgs = append(pytestArgs, "-v")
	}
	if pattern != "" {
		pytestArgs = append(pytestArgs, "-k", shellSingleQuote(pattern))
	}
	pytestArgs = append(pytestArgs, shellSingleQuote(cleanPath))

	jestArgs := []string{"npm", "test", "--"}
	if coverage {
		jestArgs = append(jestArgs, "--coverage")
	}
	if verbose {
		jestArgs = append(jestArgs, "--verbose")
	}
	if pattern != "" {
		jestArgs = append(jestArgs, "-t", shellSingleQuote(pattern))
	}
	if cleanPath != "." {
		jestArgs = append(jestArgs, shellSingleQuote(cleanPath))
	}

	cargoArgs := []string{"cargo", "test", "--manifest-path", shellSingleQuote(filepath.ToSlash(filepath.Join(cleanPath, "Cargo.toml")))}
	if pattern != "" {
		cargoArgs = append(cargoArgs, shellSingleQuote(pattern))
	}

	quotedTarget := shellSingleQuote(cleanPath)
	return fmt.Sprintf(
		`target=%s; `+
			`if [ -f "$target" ]; then `+
			`case "$target" in `+
			`*.go) %s ;; `+
			`*.py) %s ;; `+
			`*.js|*.jsx|*.ts|*.tsx|*.cjs|*.mjs) %s ;; `+
			`*) echo "unsupported test file: $target" >&2; exit 1 ;; `+
			`esac; `+
			`elif [ -f "$target/go.mod" ] || [ -f go.mod ]; then %s; `+
			`elif [ -f "$target/Cargo.toml" ]; then %s; `+
			`elif [ -f "$target/pytest.ini" ] || [ -f "$target/setup.py" ] || [ -f "$target/pyproject.toml" ]; then %s; `+
			`elif [ -f "$target/package.json" ]; then %s; `+
			`else echo "unsupported test framework for $target" >&2; exit 1; fi`,
		quotedTarget,
		strings.Join(goArgs, " "),
		strings.Join(pytestArgs, " "),
		strings.Join(jestArgs, " "),
		strings.Join(goArgs, " "),
		strings.Join(cargoArgs, " "),
		strings.Join(pytestArgs, " "),
		strings.Join(jestArgs, " "),
	), nil
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func sandboxResultToBuiltin(r *SandboxResult) *builtin.Result {
	if r == nil {
		return &builtin.Result{Success: false, Error: "nil sandbox result"}
	}

	data := map[string]any{
		"exit_code": r.ExitCode,
		"stdout":    r.Stdout,
		"stderr":    r.Stderr,
	}
	if r.Killed {
		data["killed"] = true
	}
	if r.OutputTruncated {
		data["output_truncated"] = true
	}

	success := r.ExitCode == 0
	result := &builtin.Result{
		Success: success,
		Data:    data,
	}
	if !success {
		result.Error = fmt.Sprintf("command exited with code %d", r.ExitCode)
	}
	return result
}
