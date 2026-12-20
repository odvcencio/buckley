package headless

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveProjectRejectsSymlinkEscapeWithMissingTail(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	registry := &Registry{projectRoot: root}
	_, _, _, err := registry.resolveProject("session", CreateSessionRequest{
		Project: filepath.Join("escape", "not-created"),
	})
	if err == nil {
		t.Fatal("resolveProject accepted a project path that escapes through a symlink")
	}
}
