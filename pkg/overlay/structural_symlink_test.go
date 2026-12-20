package overlay

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAnalyzeChanges_SymlinkParentDoesNotIndexOutsideRoot(t *testing.T) {
	root := t.TempDir()
	external := t.TempDir()
	if err := os.WriteFile(filepath.Join(external, "sibling.go"), []byte("package outside\n\nfunc External() {}\n"), 0o644); err != nil {
		t.Fatalf("write external sibling: %v", err)
	}
	if err := os.Symlink(external, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	delta, err := AnalyzeChanges(root, []FileChange{{
		RelPath: "escape/changed.go",
		After:   []byte("package outside\n\nfunc Changed() {}\n"),
	}})
	if err != nil {
		t.Fatalf("AnalyzeChanges: %v", err)
	}
	for _, rel := range delta.ChangedFiles {
		if rel == "../sibling.go" || rel == "sibling.go" || filepath.IsAbs(rel) {
			t.Errorf("external file leaked into changed files: %q", rel)
		}
	}
	if len(delta.ChangedFiles) != 1 || delta.ChangedFiles[0] != "escape/changed.go" {
		t.Errorf("ChangedFiles = %v, want only escape/changed.go", delta.ChangedFiles)
	}
}
