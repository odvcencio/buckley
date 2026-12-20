package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolvePathRejectsSymlinkEscape(t *testing.T) {
	projectRoot := t.TempDir()
	outsideRoot := t.TempDir()
	outsideFile := filepath.Join(outsideRoot, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}

	linkPath := filepath.Join(projectRoot, "outside-link.txt")
	if err := os.Symlink(outsideFile, linkPath); err != nil {
		t.Fatal(err)
	}

	server := &Server{projectRoot: projectRoot}
	if _, err := server.resolvePath("outside-link.txt"); err == nil {
		t.Fatal("resolvePath accepted an in-root symlink to an outside file")
	}
}

func TestResolvePathAcceptsInRootFile(t *testing.T) {
	projectRoot := t.TempDir()
	filePath := filepath.Join(projectRoot, "inside.txt")
	if err := os.WriteFile(filePath, []byte("inside"), 0o600); err != nil {
		t.Fatal(err)
	}

	server := &Server{projectRoot: projectRoot}
	resolved, err := server.resolvePath("inside.txt")
	if err != nil {
		t.Fatalf("resolvePath rejected an in-root file: %v", err)
	}
	if resolved != filePath {
		t.Fatalf("resolvePath returned %q, want %q", resolved, filePath)
	}
}
