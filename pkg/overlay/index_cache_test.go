package overlay

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	canopymodel "m31labs.dev/canopy/pkg/model"
)

func resetIndexCacheForTest() {
	indexCache.mu.Lock()
	defer indexCache.mu.Unlock()
	indexCache.entries = make(map[string]cachedFileSummary)
}

func cacheStatsForTest() int {
	indexCache.mu.Lock()
	defer indexCache.mu.Unlock()
	return len(indexCache.entries)
}

func TestCachedBuildPaths_CacheHitAvoidsReparse(t *testing.T) {
	resetIndexCacheForTest()
	t.Cleanup(resetIndexCacheForTest)

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\n\nfunc Foo() int { return 1 }\n"), 0o644); err != nil {
		t.Fatalf("write a.go: %v", err)
	}
	builder := sharedIndexBuilder()
	if builder == nil {
		t.Fatal("sharedIndexBuilder() returned nil")
	}

	symbolNames := func(idx *canopymodel.Index) []string {
		var names []string
		for _, f := range idx.Files {
			for _, sym := range f.Symbols {
				names = append(names, sym.Name)
			}
		}
		return names
	}

	first, err := cachedBuildPaths(context.Background(), builder, root, []string{"a.go"})
	if err != nil {
		t.Fatalf("first cachedBuildPaths: %v", err)
	}
	if first == nil || len(first.Files) != 1 {
		t.Fatalf("first cachedBuildPaths Files = %+v, want one file", first)
	}
	if first.Files[0].Path != "a.go" {
		t.Errorf("first Path = %q, want %q", first.Files[0].Path, "a.go")
	}
	if names := symbolNames(first); !slices.Contains(names, "Foo") {
		t.Errorf("first symbols = %v, want Foo", names)
	}
	if got := cacheStatsForTest(); got != 1 {
		t.Fatalf("cache entries after first call = %d, want 1", got)
	}

	second, err := cachedBuildPaths(context.Background(), builder, root, []string{"a.go"})
	if err != nil {
		t.Fatalf("second cachedBuildPaths: %v", err)
	}
	if second == nil || len(second.Files) != 1 {
		t.Fatalf("second cachedBuildPaths Files = %+v, want one file", second)
	}
	if second.Files[0].Path != "a.go" {
		t.Errorf("second Path = %q, want %q", second.Files[0].Path, "a.go")
	}
	if names := symbolNames(second); !slices.Contains(names, "Foo") {
		t.Errorf("second symbols = %v, want Foo", names)
	}
	if got := cacheStatsForTest(); got != 1 {
		t.Errorf("cache entries after second call = %d, want 1 (hit, no duplicate entry)", got)
	}

	empty, err := cachedBuildPaths(context.Background(), nil, root, nil)
	if err != nil {
		t.Fatalf("cachedBuildPaths with nil builder: %v", err)
	}
	if empty == nil || empty.Root != root || len(empty.Files) != 0 {
		t.Errorf("cachedBuildPaths with nil builder = %+v, want empty index rooted at %q", empty, root)
	}
}

func TestCachedBuildPaths_ImmediateOverwriteInvalidates(t *testing.T) {
	resetIndexCacheForTest()
	t.Cleanup(resetIndexCacheForTest)

	root := t.TempDir()
	full := filepath.Join(root, "a.go")
	before := "package p\n\nfunc Foo() int { return 1 }\n"
	after := "package p\n\nfunc Bar() int { return 2 }\n"
	if len(before) != len(after) {
		t.Fatalf("test contents must have identical length: %d vs %d", len(before), len(after))
	}
	if err := os.WriteFile(full, []byte(before), 0o644); err != nil {
		t.Fatalf("write a.go: %v", err)
	}
	infoBefore, err := os.Stat(full)
	if err != nil {
		t.Fatalf("stat a.go: %v", err)
	}
	modTime := infoBefore.ModTime()

	builder := sharedIndexBuilder()
	if builder == nil {
		t.Fatal("sharedIndexBuilder() returned nil")
	}
	symbolNames := func(idx *canopymodel.Index) []string {
		var names []string
		for _, f := range idx.Files {
			for _, sym := range f.Symbols {
				names = append(names, sym.Name)
			}
		}
		return names
	}

	first, err := cachedBuildPaths(context.Background(), builder, root, []string{"a.go"})
	if err != nil {
		t.Fatalf("first cachedBuildPaths: %v", err)
	}
	if names := symbolNames(first); !slices.Contains(names, "Foo") || slices.Contains(names, "Bar") {
		t.Fatalf("first symbols = %v, want Foo and not Bar", names)
	}

	// Immediate overwrite with identical byte length and the original
	// modTime restored, so only the FNV-64a content check can
	// distinguish the new contents from the cached entry.
	if err := os.WriteFile(full, []byte(after), 0o644); err != nil {
		t.Fatalf("overwrite a.go: %v", err)
	}
	if err := os.Chtimes(full, modTime, modTime); err != nil {
		t.Fatalf("restore modTime on a.go: %v", err)
	}
	infoAfter, err := os.Stat(full)
	if err != nil {
		t.Fatalf("stat overwritten a.go: %v", err)
	}
	if infoAfter.Size() != infoBefore.Size() || infoAfter.ModTime().UnixNano() != modTime.UnixNano() {
		t.Fatalf("overwritten stat size=%d modNano=%d, want size=%d modNano=%d",
			infoAfter.Size(), infoAfter.ModTime().UnixNano(), infoBefore.Size(), modTime.UnixNano())
	}

	second, err := cachedBuildPaths(context.Background(), builder, root, []string{"a.go"})
	if err != nil {
		t.Fatalf("second cachedBuildPaths: %v", err)
	}
	if names := symbolNames(second); !slices.Contains(names, "Bar") || slices.Contains(names, "Foo") {
		t.Errorf("second symbols = %v, want Bar and not Foo (hash invalidation)", names)
	}
	if second == nil || len(second.Files) != 1 || second.Files[0].Path != "a.go" {
		t.Errorf("second Files = %+v, want one file at a.go", second)
	}
}

func TestCachedBuildPaths_Concurrent(t *testing.T) {
	resetIndexCacheForTest()
	t.Cleanup(resetIndexCacheForTest)

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\n\nfunc Foo() int { return 1 }\n"), 0o644); err != nil {
		t.Fatalf("write a.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.go"), []byte("package p\n\nfunc Bar() int { return 2 }\n"), 0o644); err != nil {
		t.Fatalf("write b.go: %v", err)
	}
	builder := sharedIndexBuilder()
	if builder == nil {
		t.Fatal("sharedIndexBuilder() returned nil")
	}

	// Prime the cache, then exercise concurrent hits (including the
	// pooled hash buffers) from many goroutines.
	if _, err := cachedBuildPaths(context.Background(), builder, root, []string{"a.go", "b.go"}); err != nil {
		t.Fatalf("prime cachedBuildPaths: %v", err)
	}

	const workers = 16
	errCh := make(chan string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			idx, err := cachedBuildPaths(context.Background(), builder, root, []string{"a.go", "b.go"})
			if err != nil {
				errCh <- fmt.Sprintf("cachedBuildPaths: %v", err)
				return
			}
			if idx == nil || len(idx.Files) != 2 {
				errCh <- fmt.Sprintf("Files = %+v, want 2 files", idx)
				return
			}
			var names []string
			for _, f := range idx.Files {
				if f.Path != "a.go" && f.Path != "b.go" {
					errCh <- fmt.Sprintf("unexpected Path %q", f.Path)
					return
				}
				for _, sym := range f.Symbols {
					names = append(names, sym.Name)
				}
			}
			if !slices.Contains(names, "Foo") || !slices.Contains(names, "Bar") {
				errCh <- fmt.Sprintf("symbols = %v, want Foo and Bar", names)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
}

func TestIndexCache_BoundedEviction(t *testing.T) {
	resetIndexCacheForTest()
	t.Cleanup(resetIndexCacheForTest)

	root := t.TempDir()
	for i := 0; i < maxCachedFileSummaries+512; i++ {
		rel := fmt.Sprintf("f%d.go", i)
		key := filepath.Join(root, filepath.FromSlash(rel))
		indexCache.store(key, cachedFileSummary{
			size:            1,
			modTimeUnixNano: int64(i),
			summary:         canopymodel.FileSummary{Path: rel},
		})
	}
	if got := cacheStatsForTest(); got > 2048 {
		t.Errorf("len(indexCache.entries) = %d, want <= 2048", got)
	}

	// The cache must remain usable after eviction/reset at capacity.
	indexCache.store(filepath.Join(root, "after.go"), cachedFileSummary{
		summary: canopymodel.FileSummary{Path: "after.go"},
	})
	if got := cacheStatsForTest(); got < 1 || got > 2048 {
		t.Errorf("len(indexCache.entries) after post-eviction store = %d, want 1..2048", got)
	}
}
