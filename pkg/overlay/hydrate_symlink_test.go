package overlay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHydrateContext_DoesNotHydrateExternalSymlink(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside.go")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	const secret = "external-symlink-secret"
	if err := os.WriteFile(outside, []byte("package outside\n\nfunc " + secret + "() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	got, err := HydrateContext(root, []string{"escape.go"}, nil, HydrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, secret) {
		t.Fatalf("hydration exposed content through external symlink:\n%s", got)
	}
	if !strings.Contains(got, "- escape.go (new file — does not exist yet)") {
		t.Fatalf("external symlink should not be hydrated as a workspace file:\n%s", got)
	}
}

func TestMaterializeSnapshotFile_ReadOnlyFileHasSeparateInode(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.txt")
	dest := filepath.Join(dir, "snapshot.txt")
	if err := os.WriteFile(src, []byte("snapshot content"), 0o444); err != nil {
		t.Fatal(err)
	}
	entry := snapshotManifestEntry{rel: "source.txt", mode: 0o444, size: int64(len("snapshot content"))}
	if _, err := materializeSnapshotFile(src, dest, entry, false); err != nil {
		t.Fatal(err)
	}

	sourceInfo, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	destInfo, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(sourceInfo, destInfo) {
		t.Fatal("snapshot read-only file shares an inode with the host source")
	}
}

