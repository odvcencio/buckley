package builtin

import (
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/buckley/pkg/config"
)

func TestScratchToolSettings_WorkspaceReloadAndEnv(t *testing.T) {
	clearScratchEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BUCKLEY_SCRATCH_EMBEDDER", "")
	t.Setenv("BUCKLEY_SCRATCH_MODELS_DIR", "")
	first, second := t.TempDir(), t.TempDir()
	t.Chdir(first)
	tool := NewScratchQueryTool(first)
	tool.SetScratchConfig(&config.ScratchConfig{Embedder: "active", EmbedderDim: 64})
	tool.SetWorkDir(first)
	if opts := workspaceScratchOptions(tool.workspace()); opts.Embedder != "active" || opts.EmbedderDim != 64 {
		t.Fatalf("same root lost active config: %+v", opts)
	}
	t.Setenv("BUCKLEY_SCRATCH_EMBEDDER", "changed")
	if opts := workspaceScratchOptions(tool.workspace()); opts.Embedder != "changed" {
		t.Fatalf("environment override not refreshed: %+v", opts)
	}
	t.Setenv("BUCKLEY_SCRATCH_EMBEDDER", "")
	tool.SetWorkDir(second)
	if err := os.Mkdir(filepath.Join(second, ".buckley"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"second", "updated"} {
		body := "scratch:\n  enabled: false\n  embedder: " + name + "\n"
		if err := os.WriteFile(filepath.Join(second, ".buckley", "config.yaml"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if opts := workspaceScratchOptions(tool.workspace()); !opts.Disabled || opts.Embedder != name {
			t.Fatalf("rebound configuration: %+v want %q", opts, name)
		}
	}
}

func BenchmarkScratchToolOptions(b *testing.B) {
	b.Setenv("HOME", b.TempDir())
	root := b.TempDir()
	for _, name := range []string{"workspace", "configured"} {
		b.Run(name, func(b *testing.B) {
			tool := NewScratchPutTool(root)
			if name == "configured" {
				tool.SetScratchConfig(&config.ScratchConfig{})
			}
			b.ReportAllocs()
			for b.Loop() {
				_ = workspaceScratchOptions(tool.workspace())
			}
		})
	}
}
