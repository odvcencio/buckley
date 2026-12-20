package commands

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReviewReadFileLimitedSymlinkParent(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "repo")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	const contents = "in-root contents"
	inRootPath := filepath.Join(root, "normal.txt")
	if err := os.WriteFile(inRootPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	got, truncated, err := reviewReadFileLimited(root, inRootPath, 1024)
	if err != nil {
		t.Fatalf("read in-root file: %v", err)
	}
	if truncated || got != contents {
		t.Fatalf("read in-root file = (%q, truncated %t), want (%q, false)", got, truncated, contents)
	}

	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	parentLink := filepath.Join(root, "linked-parent")
	if err := os.Symlink(outside, parentLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, _, err = reviewReadFileLimited(root, filepath.Join(parentLink, "secret.txt"), 1024)
	if err == nil {
		t.Fatal("read through symlinked parent directory succeeded; want refusal")
	}
}

func TestReviewReadFileLimitedSymlinkLeaf(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target.txt")
	if err := os.WriteFile(target, []byte("contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, err := reviewReadFileLimited(root, link, 1024); err == nil {
		t.Fatal("read through symlinked leaf succeeded; want refusal")
	}
}

