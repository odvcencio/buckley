package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathWithinTrustedDirRejectsSymlinkToUntrustedPath(t *testing.T) {
	trustedDir := t.TempDir()
	untrustedDir := t.TempDir()
	link := filepath.Join(trustedDir, "linked-repo")
	if err := os.Symlink(untrustedDir, link); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}

	if pathWithinTrustedDir(trustedDir, link) {
		t.Fatal("symlink into an untrusted directory must not be considered trusted")
	}
	if !pathWithinTrustedDir(trustedDir, filepath.Join(trustedDir, "not-yet-created")) {
		t.Fatal("non-existent path beneath a trusted directory should remain trusted")
	}
}
