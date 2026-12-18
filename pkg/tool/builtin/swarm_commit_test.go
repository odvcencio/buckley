package builtin

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestChangedWorkerGitPaths_SingleScopedProbe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix shell")
	}
	root := t.TempDir()
	logFile := filepath.Join(root, "calls")
	t.Setenv("STATUS_CALLS", logFile)
	t.Setenv("PATH", root)
	script := "#!/bin/sh\n" + `printf '%s\n' "$*" >> "$STATUS_CALLS"
[ "$1" = "-C" ] && [ "$3" = "status" ] && [ "$4" = "--porcelain" ] && [ "$5" = "-z" ] && [ "$6" = "--" ] || exit 2
[ "$7" = "a file.go" ] && [ "$8" = "b.go" ] && [ "$#" = "8" ] || exit 2
case "$STATUS_MODE" in
  dirty) printf 'R  b.go\000old file.go\000 M a file.go\000 M a file.go\000' ;;
  outside) exit 128 ;;
esac
`
	if err := os.WriteFile(filepath.Join(root, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	resources := []string{" ", "b.go", "a file.go::decl:Foo", "a file.go", " b.go "}
	if got := changedWorkerGitPaths(ctx, root, []string{"", " "}); len(got) != 0 {
		t.Fatalf("empty input = %v", got)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got := changedWorkerGitPaths(canceled, root, resources); len(got) != 0 {
		t.Fatalf("canceled = %v", got)
	}
	for _, mode := range []string{"clean", "outside", "dirty"} {
		t.Setenv("STATUS_MODE", mode)
		got := changedWorkerGitPaths(ctx, root, resources)
		if mode != "dirty" {
			if len(got) != 0 {
				t.Fatalf("%s = %v", mode, got)
			}
			continue
		}
		if !slices.Equal(got, []string{"a file.go", "b.go"}) {
			t.Fatalf("dirty paths = %q", got)
		}
		args := buildWorkerCommitArgs(root, "mock", "", got, false)
		if !slices.Equal(args[len(args)-4:], []string{"--paths", "a file.go", "--paths", "b.go"}) {
			t.Fatalf("commit args = %q", args)
		}
	}
	log, err := os.ReadFile(logFile)
	if err != nil || strings.Count(string(log), "\n") != 3 {
		t.Fatalf("unexpected probes: %q, %v", log, err)
	}
}
