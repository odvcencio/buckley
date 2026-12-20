package graft

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSafePathSymlinks(t *testing.T) {
	root := t.TempDir()
	w := &Worker{root: root}
	write := func(name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("content"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write(filepath.Join(root, "regular.txt"))
	if _, rel, err := w.safePath("regular.txt"); err != nil || rel != "regular.txt" {
		t.Fatalf("valid file: rel=%q err=%v", rel, err)
	}

	if err := os.Symlink(filepath.Join(root, "regular.txt"), filepath.Join(root, "leaf.txt")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.safePath("leaf.txt"); err == nil {
		t.Fatal("leaf symlink accepted")
	}

	outside := t.TempDir()
	write(filepath.Join(outside, "file.txt"))
	if err := os.Symlink(outside, filepath.Join(root, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.safePath("outside/file.txt"); err == nil {
		t.Fatal("intermediate symlink to outside accepted")
	}

	internal := filepath.Join(root, "real")
	write(filepath.Join(internal, "file.txt"))
	if err := os.Symlink(internal, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.safePath("alias/file.txt"); err == nil {
		t.Fatal("intermediate symlink inside workspace accepted")
	}
}
