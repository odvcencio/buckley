package experiment

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveWorkingDirStaysWithinWorktree(t *testing.T) {
	base := t.TempDir()
	worktree := filepath.Join(base, "worktree")
	outside := filepath.Join(base, "outside")
	inside := filepath.Join(worktree, "nested")
	for _, dir := range []string{inside, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	resolvedRoot, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		t.Fatal(err)
	}
	resolvedInside, err := filepath.EvalSymlinks(inside)
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name      string
		requested string
		want      string
		wantError bool
	}{
		{name: "empty uses worktree", want: resolvedRoot},
		{name: "relative directory", requested: "nested", want: resolvedInside},
		{name: "absolute path inside worktree", requested: inside, want: resolvedInside},
		{name: "parent traversal", requested: "../outside", wantError: true},
		{name: "absolute path outside worktree", requested: outside, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveWorktreeWorkingDir(worktree, test.requested)
			if test.wantError {
				if err == nil {
					t.Fatalf("resolveWorktreeWorkingDir(%q) succeeded with %q; want error", test.requested, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveWorktreeWorkingDir(%q): %v", test.requested, err)
			}
			if got != test.want {
				t.Fatalf("resolveWorktreeWorkingDir(%q) = %q, want %q", test.requested, got, test.want)
			}
		})
	}

	link := filepath.Join(worktree, "outside-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if got, err := resolveWorktreeWorkingDir(worktree, "outside-link"); err == nil {
		t.Fatalf("symlink escape resolved to %q; want error", got)
	}
}
