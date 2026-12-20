package workspaceevidence

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func initTestGitRepo(t *testing.T, dir, filename, content string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = sanitizedGitEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", filename)
	run("commit", "-m", "init")
}

func TestWorkspaceStateFingerprint_SanitizesGitEnvForSubprocesses(t *testing.T) {
	otherRepo := t.TempDir()
	initTestGitRepo(t, otherRepo, "other.txt", "other")

	// 1. Non-git dir with GIT_DIR pointing to another repo must fail closed
	// rather than returning the other repo's digest.
	nonGitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonGitDir, "hello.txt"), []byte("world"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_DIR", filepath.Join(otherRepo, ".git"))
	t.Setenv("GIT_WORK_TREE", otherRepo)
	t.Setenv("GIT_COMMON_DIR", filepath.Join(otherRepo, ".git"))

	if fp, err := WorkspaceStateFingerprint(context.Background(), nonGitDir); err == nil {
		t.Fatalf("expected non-git dir with external GIT_DIR to fail closed, got %q", fp)
	}

	// 2. Real git repo with GIT_DIR pointing to another repo must still
	// fingerprint its own repository, not otherRepo.
	ownRepo := t.TempDir()
	initTestGitRepo(t, ownRepo, "own.txt", "own")

	t.Setenv("GIT_DIR", "")
	t.Setenv("GIT_WORK_TREE", "")
	t.Setenv("GIT_COMMON_DIR", "")
	wantFP, err := WorkspaceStateFingerprint(context.Background(), ownRepo)
	if err != nil {
		t.Fatalf("baseline ownRepo fingerprint: %v", err)
	}

	t.Setenv("GIT_DIR", filepath.Join(otherRepo, ".git"))
	t.Setenv("GIT_WORK_TREE", otherRepo)
	t.Setenv("GIT_COMMON_DIR", filepath.Join(otherRepo, ".git"))
	gotFP, err := WorkspaceStateFingerprint(context.Background(), ownRepo)
	if err != nil {
		t.Fatalf("ownRepo fingerprint with external GIT_DIR: %v", err)
	}
	if gotFP != wantFP {
		t.Fatalf("external GIT_DIR redirected fingerprint: got %q, want %q", gotFP, wantFP)
	}
}
