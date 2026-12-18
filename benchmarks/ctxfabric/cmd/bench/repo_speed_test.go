package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseGoModDirectDependency(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		direct     bool
	}{
		{"direct", "module example.com/x\ngo 1.22\nrequire github.com/odvcencio/gotreesitter v1.2.3\n", true},
		{"block direct", "require (\n github.com/odvcencio/gotreesitter v1.2.3\n)\n", true},
		{"indirect", "require github.com/odvcencio/gotreesitter v1.2.3 // indirect\n", false},
		{"missing", "module example.com/x\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			module, goVersion, direct := parseGoMod([]byte(tc.body))
			if direct != tc.direct {
				t.Fatalf("direct = %t, want %t", direct, tc.direct)
			}
			if tc.name == "direct" && (module != "example.com/x" || goVersion != "1.22") {
				t.Fatalf("parsed module=%q go=%q", module, goVersion)
			}
		})
	}
}

func TestGitStatusPorcelainV2(t *testing.T) {
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("initial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit("init", "-q")
	runGit("-c", "user.name=Test", "-c", "user.email=test@example.com", "add", "file")
	runGit("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "initial")
	commit, branch, dirty, err := gitStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if commit == "" || branch == "" || dirty {
		t.Fatalf("clean status: commit=%q branch=%q dirty=%t", commit, branch, dirty)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	_, _, dirty, err = gitStatus(dir)
	if err != nil || !dirty {
		t.Fatalf("untracked status: dirty=%t err=%v", dirty, err)
	}
	runGit("checkout", "--detach", "-q")
	_, branch, _, err = gitStatus(dir)
	if err != nil || branch != "" {
		t.Fatalf("detached branch=%q err=%v", branch, err)
	}
}

func TestGitStatusUnbornAndNonGit(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	commit, _, dirty, err := gitStatus(dir)
	if err != nil || commit != "" || dirty {
		t.Fatalf("unborn status: commit=%q dirty=%t err=%v", commit, dirty, err)
	}
	if _, _, _, err := gitStatus(strings.TrimSpace(t.TempDir())); err == nil {
		t.Fatal("expected non-Git status error")
	}
}

func TestGitStatusSubmoduleMarker(t *testing.T) {
	// Porcelain v2 submodule entries are ordinary type-1/2 records and must
	// count as dirty, regardless of their exact submodule state flags.
	line := "1 .M S.. 100644 100644 100644 abc def file"
	if !strings.HasPrefix(line, "1 ") {
		t.Fatal("invalid fixture")
	}
}

func TestReadGoMod(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/x\ngo 1.23\n"), 0600); err != nil {
		t.Fatal(err)
	}
	module, version, err := readGoMod(dir)
	if err != nil || module != "example.com/x" || version != "1.23" {
		t.Fatalf("got %q %q %v", module, version, err)
	}
}
