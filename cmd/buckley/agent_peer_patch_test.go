package main

import (
	"os"
	"os/exec"
	"path/filepath"

	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/tool/builtin"
)

func peerPatchParams(resource string) map[string]any {
	return map[string]any{"workers": []any{map[string]any{
		"initial_task":  "fix",
		"model":         "m",
		"allowed_tools": []any{"edit_file"},
		"resources":     []any{resource},
	}}}
}

func runGitText(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func trustPeerPatchRepo(t *testing.T, root string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(envBuckleyDataDir, t.TempDir())
	storePath, err := resolveProjectTrustPath()
	if err != nil {
		t.Fatal(err)
	}
	store, err := loadProjectTrustStore(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(root, projectTrustTrusted); err != nil {
		t.Fatal(err)
	}
}

func peerPatchFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "outside.txt"), []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("file.txt", filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	runGitText(t, root, "init", "-q")
	runGitText(t, root, "add", "file.txt", "outside.txt", "link.txt")
	runGitText(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-q", "-m", "initial")
	head := runGitText(t, root, "rev-parse", "HEAD")
	trustPeerPatchRepo(t, root)
	return root, head
}

func TestPreparePeerWrites_AcceptsTrackedRegularFile(t *testing.T) {
	_, head := peerPatchFixture(t)
	paths, err := preparePeerWrites(t.Context(), peerPatchParams("file.txt"), head)
	if err != nil {
		t.Fatalf("preparePeerWrites: %v", err)
	}
	if len(paths) != 1 || paths[0] != "file.txt" {
		t.Fatalf("paths=%v want [file.txt]", paths)
	}
}

func TestPreparePeerWrites_RejectsDirtyTree(t *testing.T) {
	root, head := peerPatchFixture(t)
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := preparePeerWrites(t.Context(), peerPatchParams("file.txt"), head); err == nil {
		t.Fatal("preparePeerWrites succeeded on dirty tree")
	}
}

func TestPreparePeerWrites_RejectsSymlink(t *testing.T) {
	_, head := peerPatchFixture(t)
	if _, err := preparePeerWrites(t.Context(), peerPatchParams("link.txt"), head); err == nil {
		t.Fatal("preparePeerWrites succeeded for symlink resource")
	}
}

func TestPreparePeerWrites_RejectsUntracked(t *testing.T) {
	root, head := peerPatchFixture(t)
	if err := os.WriteFile(filepath.Join(root, "untracked.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := preparePeerWrites(t.Context(), peerPatchParams("untracked.txt"), head); err == nil {
		t.Fatal("preparePeerWrites succeeded for untracked resource")
	}
}

func TestPreparePeerWrites_RejectsWrongSHA(t *testing.T) {
	peerPatchFixture(t)
	if _, err := preparePeerWrites(t.Context(), peerPatchParams("file.txt"), strings.Repeat("0", 40)); err == nil {
		t.Fatal("preparePeerWrites succeeded for wrong SHA")
	}
}

func TestAttachPeerPatch_OnlyDeclaredFileAndApplies(t *testing.T) {
	root, head := peerPatchFixture(t)
	paths, err := preparePeerWrites(t.Context(), peerPatchParams("file.txt"), head)
	if err != nil {
		t.Fatalf("preparePeerWrites: %v", err)
	}

	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "outside.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result := &builtin.Result{Data: map[string]any{}}
	attachPeerPatch(result, head, paths)
	patch, ok := result.Data["patch"].(string)
	if !ok || patch == "" {
		t.Fatalf("result.Data[patch]=%#v want non-empty string", result.Data["patch"])
	}
	if !strings.HasSuffix(patch, "\n") {
		t.Fatalf("patch does not end with newline: %q", patch)
	}
	if !strings.Contains(patch, "file.txt") || !strings.Contains(patch, "+two") {
		t.Fatalf("patch missing declared file change: %q", patch)
	}
	if strings.Contains(patch, "outside.txt") || strings.Contains(patch, "changed") {
		t.Fatalf("patch includes undeclared file change: %q", patch)
	}
	runGitText(t, root, "checkout", "--", "file.txt", "outside.txt")
	patchPath := filepath.Join(t.TempDir(), "peer.patch")
	if err := os.WriteFile(patchPath, []byte(patch), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitText(t, root, "apply", "--check", patchPath)
}

func TestAttachPeerPatch_IgnoresCachedStat(t *testing.T) {
	root, head := peerPatchFixture(t)
	runGitText(t, root, "update-index", "--assume-unchanged", "--", "file.txt")
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if diff := runGitText(t, root, "diff", "HEAD", "--", "file.txt"); diff != "" {
		t.Fatalf("normal git diff HEAD unexpectedly non-empty (cached stat not reproduced): %q", diff)
	}
	if _, err := preparePeerWrites(t.Context(), peerPatchParams("file.txt"), head); err == nil {
		t.Fatal("preparePeerWrites accepted hidden dirty file")
	}
	indexPath := filepath.Join(root, ".git", "index")
	indexBefore, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	outsideBefore, err := os.ReadFile(filepath.Join(root, "outside.txt"))
	if err != nil {
		t.Fatal(err)
	}
	result := &builtin.Result{Data: map[string]any{}}
	attachPeerPatch(result, head, []string{"file.txt"})
	patch, ok := result.Data["patch"].(string)
	if !ok || !strings.Contains(patch, "+two") {
		t.Fatalf("patch missing +two despite cached stat: %q", result.Data["patch"])
	}
	if strings.Contains(patch, "outside.txt") {
		t.Fatalf("patch includes undeclared file change: %q", patch)
	}
	indexAfter, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(indexBefore) != string(indexAfter) {
		t.Fatal("attachPeerPatch altered the real .git/index")
	}
	outsideAfter, err := os.ReadFile(filepath.Join(root, "outside.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(outsideBefore) != string(outsideAfter) {
		t.Fatal("attachPeerPatch altered an unrelated file")
	}
}
