package overlay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildPlanTopology_RejectsAndSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	extFile := filepath.Join(outside, "ext.go")
	if err := os.WriteFile(extFile, []byte("package outside\nfunc Ext() {}\n"), 0o600); err != nil {
		t.Fatalf("write ext file: %v", err)
	}
	inFile := filepath.Join(root, "ok.go")
	if err := os.WriteFile(inFile, []byte("package main\nfunc OK() {}\n"), 0o600); err != nil {
		t.Fatalf("write ok file: %v", err)
	}
	linkFile := filepath.Join(root, "escape.go")
	if err := os.Symlink(extFile, linkFile); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	linkDir := filepath.Join(root, "escape_dir")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}

	// Explicit target pointing outside root must be rejected.
	if _, err := buildPlanTopology(root, []string{"escape.go"}, PlanOptions{}); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("expected escape error for symlink target, got %v", err)
	}

	// Directory walk must skip symlinks and only include real in-root files.
	topo, err := buildPlanTopology(root, []string{"."}, PlanOptions{})
	if err != nil {
		t.Fatalf("buildPlanTopology(.): %v", err)
	}
	if _, ok := topo.sumByPath["escape.go"]; ok {
		t.Fatal("symlink file should have been skipped")
	}
	for _, u := range topo.units {
		for _, f := range u.files {
			if strings.Contains(f, "escape") {
				t.Fatalf("symlink entry leaked into topology: %q", f)
			}
		}
	}
}
