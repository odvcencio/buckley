package overlay

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultCellCacheDirUsesUserCacheDir(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)

	got, err := defaultCellCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cacheRoot, "buckley", "cells-cache")
	if got != want {
		t.Fatalf("defaultCellCacheDir() = %q, want %q", got, want)
	}
	if got == filepath.Join(os.TempDir(), "buckley-cells-cache") {
		t.Fatalf("cache dir must not use shared temp path: %q", got)
	}
	info, err := os.Stat(got)
	if err != nil {
		t.Fatalf("cache dir was not created: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("cache dir mode = %o, want 700", info.Mode().Perm())
	}
}
