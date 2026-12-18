package context

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoaderPreservesLargeRawFallback(t *testing.T) {
	root := t.TempDir()
	raw := strings.Repeat("unstructured fallback text\n", 64*1024)
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(raw), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	ctx, err := NewLoader(root).Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if ctx.RawContent != raw {
		t.Fatalf("RawContent differs from file contents (got %d bytes, want %d)", len(ctx.RawContent), len(raw))
	}
}

func BenchmarkLoaderLargeFile(b *testing.B) {
	root := b.TempDir()
	raw := strings.Repeat("unstructured fallback text\n", 64*1024)
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(raw), 0o644); err != nil {
		b.Fatalf("write AGENTS.md: %v", err)
	}
	loader := NewLoader(root)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := loader.Load(); err != nil {
			b.Fatalf("Load() error = %v", err)
		}
	}
}
