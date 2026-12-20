package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateTokenFile_ExclusiveAndMode(t *testing.T) {
	dir := t.TempDir()

	// New file created with 0600 permissions.
	tokenPath := filepath.Join(dir, "ipc.token")
	tok, err := generateTokenFile(tokenPath)
	if err != nil {
		t.Fatalf("generateTokenFile: %v", err)
	}
	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token file perm = %o, want 600", perm)
	}
	raw, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if strings.TrimSpace(string(raw)) != tok {
		t.Fatalf("stored token mismatch")
	}

	// Existing file must not be overwritten.
	if _, err := generateTokenFile(tokenPath); err == nil {
		t.Fatal("expected error when token file already exists")
	}

	// Symlink destination must not be followed/clobbered.
	target := filepath.Join(dir, "victim")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write victim: %v", err)
	}
	linkPath := filepath.Join(dir, "link.token")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := generateTokenFile(linkPath); err == nil {
		t.Fatal("expected error when token path is a symlink")
	}
	after, err := os.ReadFile(target)
	if err != nil || string(after) != "keep" {
		t.Fatalf("symlink target was modified: %q err=%v", string(after), err)
	}
}
