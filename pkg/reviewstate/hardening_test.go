package reviewstate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsurePrivateSQLiteFileTightensExistingPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reviews.db")
	if err := os.WriteFile(path, []byte("database"), 0o644); err != nil {
		t.Fatalf("create database file: %v", err)
	}

	if err := ensurePrivateSQLiteFile(path); err != nil {
		t.Fatalf("ensure private database file: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat database file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected existing database permissions 0600, got %o", got)
	}
}

func TestRunGitOutputIsCapped(t *testing.T) {
	repoDir := initTestGitRepo(t)
	content := strings.Repeat("x", maxGitOutputBytes+1)
	writeBlob := exec.Command("git", "-C", repoDir, "hash-object", "-w", "--stdin")
	writeBlob.Stdin = strings.NewReader(content)
	shaBytes, err := writeBlob.Output()
	if err != nil {
		t.Fatalf("write git blob: %v", err)
	}

	got, err := runGit(context.Background(), repoDir, "cat-file", "blob", strings.TrimSpace(string(shaBytes)))
	if err != nil {
		t.Fatalf("read git blob: %v", err)
	}
	if len(got) != maxGitOutputBytes {
		t.Fatalf("expected git output capped at %d bytes, got %d", maxGitOutputBytes, len(got))
	}
	if got != strings.Repeat("x", maxGitOutputBytes) {
		t.Fatal("capped git output did not retain the expected prefix")
	}
}
