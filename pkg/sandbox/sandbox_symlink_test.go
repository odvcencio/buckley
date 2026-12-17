package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSandbox_Validate_SymlinkWorkspaceEscape(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(outside, "secret")
	if err := os.WriteFile(existing, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(workspace, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cfg := Config{Mode: ModeWorkspace, WorkspacePath: workspace, AllowedPaths: []string{workspace}}
	sb := New(cfg)
	for _, path := range []string{filepath.Join(link, "secret"), filepath.Join(link, "not-created-yet")} {
		if err := sb.Validate("cat " + path); err == nil {
			t.Errorf("expected symlink escape %q to be rejected", path)
		}
	}
}

func TestSandbox_Validate_SymlinkedDeniedPath(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	denied := filepath.Join(root, "denied")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(denied, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(workspace, "shortcut")
	if err := os.Symlink(denied, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cfg := Config{
		Mode: ModeWorkspace, WorkspacePath: workspace,
		AllowedPaths: []string{workspace, denied}, DeniedPaths: []string{denied},
	}
	if err := New(cfg).Validate("cat " + filepath.Join(link, "secret")); err == nil {
		t.Fatal("symlink to denied path was allowed")
	}
}

func TestSandbox_Validate_SymlinkValidWorkspacePath(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	target := filepath.Join(workspace, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(workspace, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cfg := Config{Mode: ModeWorkspace, WorkspacePath: workspace, AllowedPaths: []string{workspace}}
	if err := New(cfg).Validate("cat " + filepath.Join(link, "new-file")); err != nil {
		t.Fatalf("valid workspace symlink path rejected: %v", err)
	}
}

func TestEvalPathWithFallbackResolvesSymlinkAncestor(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	got, err := evalPathWithFallback(filepath.Join(link, "missing", "child"))
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(target, "missing", "child")
	if got != want {
		t.Fatalf("evalPathWithFallback() = %q, want %q", got, want)
	}
}

func TestSandbox_IsPathWithin_RejectsDanglingSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}

	danglingFile := filepath.Join(workspace, "escape")
	if err := os.Symlink(filepath.Join(outside, "newfile.txt"), danglingFile); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	danglingDir := filepath.Join(workspace, "escape_dir")
	if err := os.Symlink(filepath.Join(outside, "missing_dir"), danglingDir); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if isPathWithin(danglingFile, workspace) {
		t.Fatalf("expected dangling symlink %q -> outside/newfile.txt to be rejected", danglingFile)
	}
	nested := filepath.Join(danglingDir, "sub", "file.txt")
	if isPathWithin(nested, workspace) {
		t.Fatalf("expected path %q through dangling symlink dir to be rejected", nested)
	}
}
