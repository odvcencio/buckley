package builtin

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRunTestsDetectPythonFile(t *testing.T) {
	root := t.TempDir()
	tool := &RunTestsTool{}
	for _, tc := range []struct{ name, want string }{
		{"test_sample.py", "pytest"},
		{"sample_test.py", "pytest"},
		{"explicit checks.py", "pytest"},
		{"sample.pyc", "unknown"},
		{"sample.txt", "unknown"},
	} {
		path := filepath.Join(root, tc.name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if got := tool.detectTestFramework(path); got != tc.want {
			t.Errorf("detect(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, name := range []string{"missing.py", "directory.py"} {
		path := filepath.Join(root, name)
		if name == "directory.py" {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if got := tool.detectTestFramework(path); got != "unknown" {
			t.Errorf("detect(%q) = %q, want unknown", name, got)
		}
	}
}

func TestRunTestsPythonFileScope(t *testing.T) {
	if _, err := exec.LookPath("pytest"); err != nil {
		t.Skip("pytest not installed")
	}
	t.Setenv("PYTEST_ADDOPTS", "")
	baseRoot := t.TempDir()
	files := map[string]string{
		"selected tests/checks.py":         "import pytest\ndef test_pass():\n    assert True\ndef test_fail():\n    assert False\n@pytest.mark.skip\ndef test_skip():\n    pass\n",
		"selected tests/test_unrelated.py": "raise RuntimeError('unrequested sibling collected')\n",
		"test_unrelated.py":                "raise RuntimeError('unrequested root collected')\n",
		"empty.py":                         "value = 42\n",
	}
	cases := []struct {
		name, path, pattern     string
		absolute                bool
		passed, failed, skipped int
		success                 bool
	}{
		{name: "relative passing file", path: "selected tests/checks.py", pattern: "test_pass", passed: 1, success: true},
		{name: "absolute passing file", path: "selected tests/checks.py", absolute: true, pattern: "test_pass", passed: 1, success: true},
		{name: "failed test", path: "selected tests/checks.py", pattern: "test_fail", failed: 1},
		{name: "all skipped", path: "selected tests/checks.py", pattern: "test_skip", skipped: 1},
		{name: "empty selection", path: "selected tests/checks.py", pattern: "test_missing"},
		{name: "empty file", path: "empty.py"},
	}
	type outcome struct {
		result *Result
		err    error
	}
	outcomes := make([]outcome, len(cases))
	var wg sync.WaitGroup
	for i, tc := range cases {
		root := filepath.Join(baseRoot, fmt.Sprintf("case-%d", i))
		dir := filepath.Join(root, "selected tests")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		targetPath := tc.path
		if tc.absolute {
			targetPath = filepath.Join(root, tc.path)
		}
		wg.Add(1)
		go func(idx int, workDir, path, pattern string) {
			defer wg.Done()
			tool := &RunTestsTool{}
			tool.SetWorkDir(workDir)
			res, err := tool.Execute(map[string]any{"path": path, "pattern": pattern, "timeout_seconds": float64(30)})
			outcomes[idx] = outcome{result: res, err: err}
		}(i, root, targetPath, tc.pattern)
	}
	wg.Wait()
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := outcomes[i].result, outcomes[i].err
			if err != nil || result == nil {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if result.Success != tc.success || result.Data["framework"] != "pytest" || result.Data["passed"] != tc.passed || result.Data["failed"] != tc.failed || result.Data["skipped"] != tc.skipped {
				t.Fatalf("unexpected report: %+v", result)
			}
			if !tc.success && result.Error == "" {
				t.Fatal("missing verification error")
			}
			if strings.Contains(result.Data["output"].(string), "unrequested") {
				t.Fatalf("file request widened to unrelated tests: %+v", result)
			}
		})
	}
}
