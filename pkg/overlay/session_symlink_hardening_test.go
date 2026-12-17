package overlay

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureConfinedHostTarget_Symlinks(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	danglingFile := filepath.Join(root, "escape")
	if err := os.Symlink(filepath.Join(outside, "newfile.txt"), danglingFile); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := ensureConfinedHostTarget(root, danglingFile); err == nil {
		t.Fatalf("expected dangling symlink file %q -> outside to fail closed", danglingFile)
	}

	danglingDir := filepath.Join(root, "escape_dir")
	if err := os.Symlink(filepath.Join(outside, "missing_dir"), danglingDir); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	nestedDangling := filepath.Join(danglingDir, "sub", "file.txt")
	if err := ensureConfinedHostTarget(root, nestedDangling); err == nil {
		t.Fatalf("expected nested path %q through dangling symlink dir to fail closed", nestedDangling)
	}

	loopA := filepath.Join(root, "loop_a")
	loopB := filepath.Join(root, "loop_b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	if err := ensureConfinedHostTarget(root, loopA); err == nil {
		t.Fatalf("expected symlink loop %q to fail closed", loopA)
	}

	inRootLink := filepath.Join(root, "good_link")
	if err := os.Symlink(filepath.Join(root, "sub"), inRootLink); err != nil {
		t.Fatal(err)
	}
	if err := ensureConfinedHostTarget(root, filepath.Join(inRootLink, "child.txt")); err != nil {
		t.Fatalf("expected valid in-root symlink to succeed, got: %v", err)
	}
}
