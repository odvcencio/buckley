package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestBuckleyCLIHelperProcess is the subprocess entrypoint used by the
// TestBuckleyCLI* tests below via os.Args[0]. When BUCKLEY_CLI_HELPER_MODE
// is unset it is a no-op (as when the parent suite's -run TestBuckleyCLI
// pattern also matches this function); otherwise it acts as a fake Buckley
// binary with behavior selected by that variable.
func TestBuckleyCLIHelperProcess(t *testing.T) {
	mode := os.Getenv("BUCKLEY_CLI_HELPER_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "ok":
		_, _ = os.Stdout.WriteString("helper stdout\n")
	case "json":
		_, _ = os.Stdout.WriteString(`{"ok":true,"count":2,"name":"buckley"}` + "\n")
	case "fail":
		_, _ = os.Stderr.WriteString("fatal: helper boom\n")
		os.Exit(3)
	case "hang":
		time.Sleep(2 * time.Minute)
	default:
		_, _ = os.Stderr.WriteString("unknown helper mode: " + mode + "\n")
		os.Exit(2)
	}
	os.Exit(0)
}

func buckleyCLIHelperRun(t *testing.T, mode string, mutate func(*buckleyCLIRunOptions)) (*Result, error) {
	t.Helper()
	opts := buckleyCLIRunOptions{
		Executable: os.Args[0],
		WorkDir:    t.TempDir(),
		Timeout:    10 * time.Second,
		Args:       []string{"-test.run=TestBuckleyCLIHelperProcess$"},
		Env:        map[string]string{"BUCKLEY_CLI_HELPER_MODE": mode},
	}
	if mutate != nil {
		mutate(&opts)
	}
	return runBuckleyCLI(context.Background(), opts)
}

func TestBuckleyCLI_SuccessCapturesStdoutAndExitCode(t *testing.T) {
	result, err := buckleyCLIHelperRun(t, "ok", nil)
	if err != nil {
		t.Fatalf("runBuckleyCLI returned error: %v", err)
	}
	if !result.Success {
		t.Fatalf("result failed: %s (data=%v)", result.Error, result.Data)
	}
	if got := result.Data["exit_code"]; got != 0 {
		t.Errorf("exit_code = %v, want 0", got)
	}
	stdout, _ := result.Data["stdout"].(string)
	if !strings.Contains(stdout, "helper stdout") {
		t.Errorf("stdout = %q, want helper output", stdout)
	}
	if _, ok := result.Data["stderr"]; !ok {
		t.Error("stderr key missing from data")
	}
	if got := result.Data["command"]; got != os.Args[0] {
		t.Errorf("command = %v, want %q", got, os.Args[0])
	}
	args, _ := result.Data["args"].([]string)
	if len(args) != 1 || args[0] != "-test.run=TestBuckleyCLIHelperProcess$" {
		t.Errorf("args = %v, want helper -run argument", args)
	}
	if result.Data["stdout_bytes"] == nil || result.Data["stderr_bytes"] == nil {
		t.Errorf("byte counts missing: %v", result.Data)
	}
	// Without ParseJSON, stdout must not be decoded.
	if _, ok := result.Data["json"]; ok {
		t.Error("json key present without ParseJSON")
	}
}

func TestBuckleyCLI_ParseJSONDecodesStdout(t *testing.T) {
	result, err := buckleyCLIHelperRun(t, "json", func(o *buckleyCLIRunOptions) {
		o.ParseJSON = true
	})
	if err != nil {
		t.Fatalf("runBuckleyCLI returned error: %v", err)
	}
	if !result.Success {
		t.Fatalf("result failed: %s (data=%v)", result.Error, result.Data)
	}
	parsed, ok := result.Data["json"].(map[string]any)
	if !ok {
		t.Fatalf("data[json] = %T %v, want decoded object", result.Data["json"], result.Data["json"])
	}
	if parsed["ok"] != true || parsed["name"] != "buckley" {
		t.Errorf("parsed json = %v, want ok/name fields", parsed)
	}
	if parsed["count"] != float64(2) {
		t.Errorf("parsed count = %v, want 2", parsed["count"])
	}
}

func TestBuckleyCLI_NonZeroExitReportsStderr(t *testing.T) {
	result, err := buckleyCLIHelperRun(t, "fail", nil)
	if err != nil {
		t.Fatalf("runBuckleyCLI returned error (want nil, failure in Result): %v", err)
	}
	if result.Success {
		t.Fatalf("result succeeded, want failure: %+v", result)
	}
	if got := result.Data["exit_code"]; got != 3 {
		t.Errorf("exit_code = %v, want 3", got)
	}
	if !strings.Contains(result.Error, "failed") {
		t.Errorf("Error = %q, want failure indication", result.Error)
	}
	if !strings.Contains(result.Error, "helper boom") {
		t.Errorf("Error = %q, want stderr preview %q", result.Error, "helper boom")
	}
	stderr, _ := result.Data["stderr"].(string)
	if !strings.Contains(stderr, "helper boom") {
		t.Errorf("stderr = %q, want captured stderr", stderr)
	}
}

func TestBuckleyCLITimeout_ReportsTimeout(t *testing.T) {
	result, err := buckleyCLIHelperRun(t, "hang", func(o *buckleyCLIRunOptions) {
		o.Timeout = 200 * time.Millisecond
	})
	if err != nil {
		t.Fatalf("runBuckleyCLI returned error (want nil, failure in Result): %v", err)
	}
	if result.Success {
		t.Fatalf("result succeeded, want timeout failure: %+v", result)
	}
	if !strings.Contains(result.Error, "timed out") {
		t.Errorf("Error = %q, want timeout indication", result.Error)
	}
	if _, ok := result.Data["exit_code"]; !ok {
		t.Errorf("exit_code missing on timeout data: %v", result.Data)
	}
}

func TestBuckleyCLI_EmptyArgsRejected(t *testing.T) {
	result, err := runBuckleyCLI(context.Background(), buckleyCLIRunOptions{
		Executable: os.Args[0],
	})
	if err == nil {
		t.Fatal("runBuckleyCLI with empty Args returned nil error")
	}
	if result == nil || result.Success {
		t.Fatalf("result = %+v, want failed Result", result)
	}
}

func TestBuckleyCLI_ResolveExecutableOverride(t *testing.T) {
	got := resolveBuckleyExecutable("  /opt/buckley/bin  ")
	if got != "/opt/buckley/bin" {
		t.Errorf("override = %q, want trimmed %q", got, "/opt/buckley/bin")
	}
	got = resolveBuckleyExecutable("")
	if strings.TrimSpace(got) == "" {
		t.Error("empty override resolved to empty executable")
	}
}

func TestBuckleyCLI_ValidateWorkDirRelativePath(t *testing.T) {
	workDir := t.TempDir()

	t.Run("valid relative", func(t *testing.T) {
		got, err := validateWorkDirRelativePath(workDir, "sub/file.txt")
		if err != nil {
			t.Fatalf("valid path rejected: %v", err)
		}
		want := filepath.Join(workDir, "sub", "file.txt")
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("valid absolute inside", func(t *testing.T) {
		abs := filepath.Join(workDir, "a.go")
		got, err := validateWorkDirRelativePath(workDir, abs)
		if err != nil {
			t.Fatalf("absolute inside path rejected: %v", err)
		}
		if got != abs {
			t.Errorf("got %q, want %q", got, abs)
		}
	})

	for name, raw := range map[string]string{
		"dotdot traversal": filepath.Join("..", "outside.txt"),
		"nested traversal": filepath.Join("sub", "..", "..", "outside.txt"),
		"absolute outside": filepath.Join(filepath.Dir(workDir), "outside.txt"),
		"empty":            "",
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := validateWorkDirRelativePath(workDir, raw); err == nil {
				t.Errorf("path %q accepted as %q, want rejection", raw, got)
			}
		})
	}

	t.Run("symlink escape", func(t *testing.T) {
		outside := t.TempDir()
		link := filepath.Join(workDir, "link")
		if err := os.Symlink(outside, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if got, err := validateWorkDirRelativePath(workDir, filepath.Join("link", "secret.txt")); err == nil {
			t.Errorf("symlink escape accepted as %q, want rejection", got)
		}
	})

	t.Run("empty workDir binds to cwd", func(t *testing.T) {
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatalf("os.Getwd: %v", err)
		}
		got, err := validateWorkDirRelativePath("", "buckley_cli_runner_test.go")
		if err != nil {
			t.Fatalf("cwd-relative path rejected: %v", err)
		}
		if want := filepath.Join(cwd, "buckley_cli_runner_test.go"); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if _, err := validateWorkDirRelativePath("", filepath.Join(filepath.Dir(cwd), "outside.txt")); err == nil {
			t.Error("absolute path outside cwd accepted with empty workDir")
		}
	})
}
