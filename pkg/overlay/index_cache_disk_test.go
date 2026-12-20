package overlay

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	canopymodel "m31labs.dev/canopy/pkg/model"
)

func TestCachedBuildPaths_DiskCachePersistsAcrossReset(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(disableHydrateDiskCacheEv, "")
	resetIndexCacheForTest()
	t.Cleanup(resetIndexCacheForTest)

	root := t.TempDir()
	full := filepath.Join(root, "alpha.go")
	if err := os.WriteFile(full, []byte("package p\n\nfunc Alpha() int { return 42 }\n"), 0o644); err != nil {
		t.Fatalf("write alpha.go: %v", err)
	}
	builder := sharedIndexBuilder()
	if builder == nil {
		t.Fatal("sharedIndexBuilder() returned nil")
	}

	first, err := cachedBuildPaths(context.Background(), builder, root, []string{"alpha.go"})
	if err != nil {
		t.Fatalf("first cachedBuildPaths: %v", err)
	}
	if len(first.Files) != 1 || len(first.Files[0].Symbols) == 0 {
		t.Fatalf("unexpected first index: %+v", first)
	}

	_, cachePath, ok := hydrateDiskCachePath(root)
	if !ok {
		t.Fatal("hydrateDiskCachePath returned !ok")
	}
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("expected disk cache file %q to exist: %v", cachePath, err)
	}

	// Simulate a new process by wiping the in-memory cache.
	resetIndexCacheForTest()

	// Ensure disk entry loads and produces a hit with nil-safe behavior: we still pass builder,
	// and verify the entry is already present in indexCache before BuildPaths could run.
	indexCache.ensureWorkspaceLoaded(root)
	if _, hit := indexCache.get(full); !hit {
		t.Fatalf("expected %q to be loaded from disk cache after reset", full)
	}
	second, err := cachedBuildPaths(context.Background(), builder, root, []string{"alpha.go"})
	if err != nil {
		t.Fatalf("second cachedBuildPaths: %v", err)
	}
	var names []string
	for _, f := range second.Files {
		for _, sym := range f.Symbols {
			names = append(names, sym.Name)
		}
	}
	if !slices.Contains(names, "Alpha") {
		t.Fatalf("second symbols = %v, want Alpha", names)
	}
}

func TestCachedBuildPaths_DiskCacheInvalidatesOnModification(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(disableHydrateDiskCacheEv, "")
	resetIndexCacheForTest()
	t.Cleanup(resetIndexCacheForTest)

	root := t.TempDir()
	full := filepath.Join(root, "beta.go")
	if err := os.WriteFile(full, []byte("package p\n\nfunc Old() int { return 1 }\n"), 0o644); err != nil {
		t.Fatalf("write beta.go: %v", err)
	}
	builder := sharedIndexBuilder()
	if builder == nil {
		t.Fatal("sharedIndexBuilder() returned nil")
	}
	if _, err := cachedBuildPaths(context.Background(), builder, root, []string{"beta.go"}); err != nil {
		t.Fatalf("first cachedBuildPaths: %v", err)
	}

	resetIndexCacheForTest()

	// Modify content and bump mtime so disk-loaded entry is invalidated.
	if err := os.WriteFile(full, []byte("package p\n\nfunc NewFunc() int { return 2 }\n"), 0o644); err != nil {
		t.Fatalf("rewrite beta.go: %v", err)
	}
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(full, future, future)

	rebuilt, err := cachedBuildPaths(context.Background(), builder, root, []string{"beta.go"})
	if err != nil {
		t.Fatalf("rebuilt cachedBuildPaths: %v", err)
	}
	symbolNames := func(idx *canopymodel.Index) []string {
		var out []string
		for _, f := range idx.Files {
			for _, sym := range f.Symbols {
				out = append(out, sym.Name)
			}
		}
		return out
	}
	names := symbolNames(rebuilt)
	if !slices.Contains(names, "NewFunc") || slices.Contains(names, "Old") {
		t.Fatalf("rebuilt symbols = %v, want NewFunc and not Old", names)
	}
}

func TestCachedBuildPaths_CorruptDiskCacheIgnored(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(disableHydrateDiskCacheEv, "")
	resetIndexCacheForTest()
	t.Cleanup(resetIndexCacheForTest)

	root := t.TempDir()
	full := filepath.Join(root, "gamma.go")
	if err := os.WriteFile(full, []byte("package p\n\nfunc Gamma() {}\n"), 0o644); err != nil {
		t.Fatalf("write gamma.go: %v", err)
	}
	dir, cachePath, ok := hydrateDiskCachePath(root)
	if !ok {
		t.Fatal("hydrateDiskCachePath returned !ok")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir cache dir: %v", err)
	}
	if err := os.WriteFile(cachePath, []byte("{not valid json"), 0o644); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}

	builder := sharedIndexBuilder()
	idx, err := cachedBuildPaths(context.Background(), builder, root, []string{"gamma.go"})
	if err != nil {
		t.Fatalf("cachedBuildPaths failed with corrupt disk cache: %v", err)
	}
	if len(idx.Files) != 1 || idx.Files[0].Path != "gamma.go" {
		t.Fatalf("unexpected index: %+v", idx)
	}
}
