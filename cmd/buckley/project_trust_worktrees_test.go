package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseGitWorktreePorcelain_SyntheticNUL(t *testing.T) {
	padded := "  /tmp/padded-path  "
	embedded := "/tmp/embedded\nworktree /tmp/fake-prefix\npath"
	data := "worktree " + padded + "\x00HEAD abc123\x00branch refs/heads/main\x00\x00" +
		"worktree /tmp/bare-repo\x00bare\x00\x00" +
		"worktree /tmp/prunable-wt\x00HEAD def456\x00prunable gitdir file points to a non-existent location\x00\x00" +
		"worktree /tmp/linked-wt\x00HEAD 789abc\x00branch refs/heads/linked\x00\x00" +
		"worktree " + embedded + "\x00HEAD embedded123\x00branch refs/heads/embedded\x00\x00"
	entries := parseGitWorktreePorcelain(data)
	if len(entries) != 5 {
		t.Fatalf("entries = %d, want 5: %+v", len(entries), entries)
	}
	if entries[0].Path != padded {
		t.Errorf("padded path = %q, want %q (must not be trimmed/conflated)", entries[0].Path, padded)
	}
	if !entries[1].Bare {
		t.Errorf("bare entry not flagged: %+v", entries[1])
	}
	if !entries[2].Prunable {
		t.Errorf("prunable entry not flagged: %+v", entries[2])
	}
	if entries[3].Path != "/tmp/linked-wt" || entries[3].Bare || entries[3].Prunable {
		t.Errorf("linked entry = %+v", entries[3])
	}
	if entries[4].Path != embedded || entries[4].Bare || entries[4].Prunable {
		t.Errorf("embedded-newline entry = %+v, want path %q", entries[4], embedded)
	}
}

func TestTrustStatus_WorktreesOrdinaryRepo(t *testing.T) {
	isolateBuckleyHome(t)
	dir := t.TempDir()
	runGitIn(t, dir, "init", "-q")
	if err := runTrustCommand([]string{"allow", dir}); err != nil {
		t.Fatalf("allow: %v", err)
	}
	// Without the flag the existing output is untouched.
	plain := captureStdout(t, func() {
		if err := runTrustCommand([]string{"status", dir}); err != nil {
			t.Errorf("status: %v", err)
		}
	})
	if !strings.Contains(plain, "Status:  trusted") || strings.Contains(plain, "Worktrees:") {
		t.Errorf("plain status output changed:\n%s", plain)
	}
	out := captureStdout(t, func() {
		if err := runTrustCommand([]string{"status", "--worktrees", dir}); err != nil {
			t.Errorf("status --worktrees: %v", err)
		}
	})
	if !strings.Contains(out, "Worktrees:") {
		t.Errorf("missing Worktrees section:\n%s", out)
	}
	if !strings.Contains(out, fmt.Sprintf("%q trusted", normalizeProjectTrustPath(dir))) {
		t.Errorf("expected quoted dir with trusted status, got:\n%s", out)
	}
	// Flag after the path works too, and stays read-only.
	out2 := captureStdout(t, func() {
		if err := runTrustCommand([]string{"status", dir, "--worktrees"}); err != nil {
			t.Errorf("status [path] --worktrees: %v", err)
		}
	})
	if !strings.Contains(out2, fmt.Sprintf("%q trusted", normalizeProjectTrustPath(dir))) {
		t.Errorf("flag-after-path output:\n%s", out2)
	}
}

func TestTrustWorktrees_RejectedForNonStatusBeforeMutation(t *testing.T) {
	isolateBuckleyHome(t)
	dir := t.TempDir()
	runGitIn(t, dir, "init", "-q")
	for _, args := range [][]string{
		{"allow", "--worktrees", dir},
		{"allow", dir, "--worktrees"},
		{"deny", dir, "--worktrees"},
		{"reset", dir, "--worktrees"},
	} {
		if err := runTrustCommand(args); err == nil {
			t.Errorf("%v: expected error, got nil", args)
		}
	}
	out := captureStdout(t, func() {
		if err := runTrustCommand([]string{"status", dir}); err != nil {
			t.Errorf("status: %v", err)
		}
	})
	if !strings.Contains(out, "Status:  unknown") {
		t.Errorf("rejected --worktrees calls must not mutate trust, got:\n%s", out)
	}
}
