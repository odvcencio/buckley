package builtin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInProcScopeGuardRejectsSymlinksOutsideWorkdir(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "workspace")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(workDir, "escape-file")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(workDir, "escape-dir")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	guard := newInProcScopeGuard(workDir, []string{"escape-file", "escape-dir/new.txt", "safe/new.txt"}, nil).(*inProcScopeGuard)
	for _, path := range []string{
		filepath.Join(workDir, "escape-file"),
		filepath.Join(workDir, "escape-dir", "new.txt"),
	} {
		if rel, err := guard.normalizeRel(path); err == nil {
			t.Errorf("expected symlink escape %q to be rejected, normalized as %q", path, rel)
		}
	}
	if rel, err := guard.normalizeRel(filepath.Join(workDir, "safe", "new.txt")); err != nil || rel != "safe/new.txt" {
		t.Errorf("expected safe non-existent path to remain in scope, got rel=%q err=%v", rel, err)
	}
}
