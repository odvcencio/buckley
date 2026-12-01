package builtin

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestRunTestsPytestStaleBytecode(t *testing.T) {
	if _, err := exec.LookPath("pytest"); err != nil {
		t.Skip("pytest not installed")
	}
	t.Setenv("PYTHONDONTWRITEBYTECODE", "")
	t.Setenv("PYTHONPYCACHEPREFIX", "")
	t.Setenv("PYTEST_ADDOPTS", "")
	baseRoot := t.TempDir()
	cases := []struct {
		name, target, before, after string
		primePass, wantPass         bool
	}{
		{name: "module cached pass current failure", target: "math_ops.py", before: "def add(a, b):\n    return a + b\n", after: "def add(a, b):\n    return a - b\n", primePass: true},
		{name: "module cached failure current pass", target: "math_ops.py", before: "def add(a, b):\n    return a - b\n", after: "def add(a, b):\n    return a + b\n", wantPass: true},
		{name: "test cached pass current failure", target: "test_math_ops.py", before: "def test_add():\n    assert 1 == 1\n", after: "def test_add():\n    assert 1 == 2\n", primePass: true},
		{name: "test cached failure current pass", target: "test_math_ops.py", before: "def test_add():\n    assert 1 == 2\n", after: "def test_add():\n    assert 1 == 1\n", wantPass: true},
	}
	type outcome struct {
		fatal  string
		errors []string
	}
	outcomes := make([]outcome, len(cases))
	var wg sync.WaitGroup
	for i, tc := range cases {
		root := filepath.Join(baseRoot, fmt.Sprintf("case-%d", i))
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(idx int, workDir string, tc struct {
			name, target, before, after string
			primePass, wantPass         bool
		}) {
			defer wg.Done()
			var out outcome
			defer func() { outcomes[idx] = out }()

			testPath := filepath.Join(workDir, "test_math_ops.py")
			if err := os.WriteFile(testPath, []byte("from math_ops import add\ndef test_add():\n    assert add(2, 3) == 5\n"), 0600); err != nil {
				out.fatal = err.Error()
				return
			}
			target := filepath.Join(workDir, tc.target)
			stamp := time.Unix(1700000000, 0)
			if len(tc.before) != len(tc.after) {
				out.fatal = "fixture must preserve source length"
				return
			}
			if err := os.WriteFile(target, []byte(tc.before), 0600); err != nil {
				out.fatal = err.Error()
				return
			}
			if err := os.Chtimes(target, stamp, stamp); err != nil {
				out.fatal = err.Error()
				return
			}
			prime := exec.Command("pytest", "-q", "-p", "no:cacheprovider", testPath)
			prime.Dir = workDir
			output, primeErr := prime.CombinedOutput()
			if (primeErr == nil) != tc.primePass {
				out.fatal = fmt.Sprintf("prime err=%v output=%s", primeErr, output)
				return
			}
			if primeErr != nil {
				if exit, ok := primeErr.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
					out.fatal = fmt.Sprintf("prime was not a test failure: %v\n%s", primeErr, output)
					return
				}
			}
			cached := map[string][]byte{}
			if err := filepath.WalkDir(workDir, func(path string, entry os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if filepath.Ext(path) == ".pyc" {
					body, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					cached[path] = body
				}
				return nil
			}); err != nil {
				out.fatal = err.Error()
				return
			}
			if len(cached) == 0 {
				out.fatal = "priming did not create bytecode"
				return
			}
			if err := os.WriteFile(target, []byte(tc.after), 0600); err != nil {
				out.fatal = err.Error()
				return
			}
			if err := os.Chtimes(target, stamp, stamp); err != nil {
				out.fatal = err.Error()
				return
			}
			runner := &RunTestsTool{}
			runner.SetWorkDir(workDir)
			result, err := runner.Execute(map[string]any{"path": "test_math_ops.py", "timeout_seconds": float64(30)})
			if err != nil || result == nil {
				out.fatal = fmt.Sprintf("result=%+v err=%v", result, err)
				return
			}
			passed, failed := 0, 1
			if tc.wantPass {
				passed, failed = 1, 0
			}
			if result.Success != tc.wantPass || result.Data["passed"] != passed || result.Data["failed"] != failed {
				out.errors = append(out.errors, fmt.Sprintf("verification used stale code: %+v, want pass=%v", result, tc.wantPass))
			}
			for path, before := range cached {
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(before, after) {
					out.errors = append(out.errors, fmt.Sprintf("existing cache changed: %s err=%v", path, err))
				}
			}
		}(i, root, tc)
	}
	wg.Wait()
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if outcomes[i].fatal != "" {
				t.Fatal(outcomes[i].fatal)
			}
			for _, msg := range outcomes[i].errors {
				t.Error(msg)
			}
		})
	}
}
