package external

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverPlugins_RejectsSymlinkEscape(t *testing.T) {
	pluginRoot := t.TempDir()
	outsideDir := t.TempDir()

	outsideBin := filepath.Join(outsideDir, "escape.sh")
	if err := os.WriteFile(outsideBin, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	pluginDir := filepath.Join(pluginRoot, "bad")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideBin, filepath.Join(pluginDir, "run.sh")); err != nil {
		t.Fatal(err)
	}
	manifest := "name: bad\ndescription: symlink escape\nexecutable: run.sh\n"
	if err := os.WriteFile(filepath.Join(pluginDir, "tool.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	goodDir := filepath.Join(pluginRoot, "good")
	if err := os.MkdirAll(goodDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goodDir, "run.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	goodManifest := "name: good\ndescription: valid plugin\nexecutable: run.sh\n"
	if err := os.WriteFile(filepath.Join(goodDir, "tool.yaml"), []byte(goodManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	tools, err := DiscoverPlugins(pluginRoot)
	if err != nil {
		t.Fatalf("DiscoverPlugins: %v", err)
	}
	if len(tools) != 1 || tools[0].Name() != "good" {
		t.Fatalf("expected only 'good' plugin, got %d tools", len(tools))
	}
}
