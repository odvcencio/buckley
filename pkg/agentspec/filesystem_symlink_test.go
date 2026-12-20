package agentspec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadFilesystemInstructionBundleRejectsSymlinkOutsideRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.md")
	writeFilesystemFile(t, outsideFile, "secret contents")

	link := filepath.Join(root, "linked.md")
	if err := os.Symlink(outsideFile, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if _, err := readFilesystemInstructionBundle(root, []string{link}); err == nil {
		t.Fatal("expected symlinked instruction outside root to be rejected")
	}

	inRoot := filepath.Join(root, "instructions.md")
	writeFilesystemFile(t, inRoot, "trusted instructions")
	bundle, err := readFilesystemInstructionBundle(root, []string{inRoot})
	if err != nil {
		t.Fatalf("read in-root instruction: %v", err)
	}
	if !strings.Contains(bundle, "trusted instructions") {
		t.Fatalf("bundle=%q does not contain in-root instruction", bundle)
	}
}
