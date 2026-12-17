package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManager_HardeningBranchAndPathConfinement(t *testing.T) {
	repo := initGitRepo(t)
	outside := t.TempDir()
	mgr, err := NewManager(repo, "")
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	for _, bad := range []string{
		"",
		"-evil",
		"--upload-pack=sh",
		"feat/../escape",
		"feat@{0}",
		"feat with space",
		"feat\x00null",
		"feat:colon",
	} {
		if _, err := mgr.Create(bad); err == nil {
			t.Errorf("Create(%q) expected validation error", bad)
		}
		if err := mgr.Remove(bad, false); err == nil {
			t.Errorf("Remove(%q) expected validation error", bad)
		}
		if err := mgr.StopContainers(bad); err == nil {
			t.Errorf("StopContainers(%q) expected validation error", bad)
		}
		if err := mgr.GetContainerLogs(bad, "web", false); err == nil {
			t.Errorf("GetContainerLogs(%q) expected validation error", bad)
		}
	}

	if err := mgr.GetContainerLogs("valid-branch", "--help", false); err == nil {
		t.Fatal("expected leading '-' serviceName to be rejected")
	}
	if err := mgr.GetContainerLogs("valid-branch", "bad service", false); err == nil {
		t.Fatal("expected whitespace in serviceName to be rejected")
	}

	escapeCompose := filepath.Join(outside, "evil-compose.yml")
	if err := os.WriteFile(escapeCompose, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	relEscape, err := filepath.Rel(repo, escapeCompose)
	if err != nil {
		t.Fatal(err)
	}
	wtDir := filepath.Join(mgr.worktreeRoot, filepath.Base(repo), "ok-branch", "source")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.prepareComposeFile(wtDir, &ContainerSpec{ComposeFile: relEscape}); err == nil || !strings.Contains(err.Error(), "escapes repository") {
		t.Fatalf("expected relative compose file escape error, got %v", err)
	}

	linkCompose := filepath.Join(repo, "linked-compose.yml")
	if err := os.Symlink(escapeCompose, linkCompose); err == nil {
		if _, err := mgr.prepareComposeFile(wtDir, &ContainerSpec{ComposeFile: "linked-compose.yml"}); err == nil || !strings.Contains(err.Error(), "escapes repository") {
			t.Fatalf("expected symlinked compose file escape error, got %v", err)
		}
	}
}
