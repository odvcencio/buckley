package builtin

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
)

// TestRenameSymbolMultipleFiles verifies the precompiled word-boundary
// regex is reused across files for both dry and real runs.
func TestRenameSymbolMultipleFiles(t *testing.T) {
	tmpDir := t.TempDir()

	files := map[string]string{
		"a.txt": "foo fooBar foo_bar xfoo foo\nsecond foo\n",
		"b.txt": "nothing here\nfoo\nfoo foo\n",
		"c.txt": "foobar foo1 1foo\n",
	}
	wantAfter := map[string]string{
		"a.txt": "baz fooBar foo_bar xfoo baz\nsecond baz\n",
		"b.txt": "nothing here\nbaz\nbaz baz\n",
		"c.txt": "foobar foo1 1foo\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(tmpDir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	tool := &RenameSymbolTool{}
	const wantReplacements = 6 // 3 in a.txt, 3 in b.txt; word boundaries only.

	readAll := func() map[string]string {
		t.Helper()
		got := make(map[string]string, len(files))
		for name := range files {
			data, err := os.ReadFile(filepath.Join(tmpDir, name))
			if err != nil {
				t.Fatal(err)
			}
			got[name] = string(data)
		}
		return got
	}
	checkFiles := func(stage string, want map[string]string) {
		t.Helper()
		got := readAll()
		for name, wantContent := range want {
			if got[name] != wantContent {
				t.Errorf("%s: %s = %q, want %q", stage, name, got[name], wantContent)
			}
		}
	}
	totalReplacements := func(result *Result) int {
		t.Helper()
		total, ok := result.Data["total_replacements"].(int)
		if !ok {
			t.Fatalf("total_replacements missing or wrong type: %#v", result.Data["total_replacements"])
		}
		return total
	}

	// Dry run: counts replacements without writing any file.
	result, err := tool.Execute(map[string]any{
		"old_name": "foo",
		"new_name": "baz",
		"path":     tmpDir,
		"dry_run":  true,
	})
	if err != nil {
		t.Fatalf("dry-run Execute: %v", err)
	}
	if !result.Success {
		t.Fatalf("dry-run Execute failed: %+v", result)
	}
	if result.Data["dry_run"] != true {
		t.Errorf("dry-run result dry_run = %v, want true", result.Data["dry_run"])
	}
	if got := totalReplacements(result); got != wantReplacements {
		t.Errorf("dry-run total_replacements = %d, want %d", got, wantReplacements)
	}
	checkFiles("dry-run", files)

	// Real run: same count, files on disk now renamed at word boundaries.
	result, err = tool.Execute(map[string]any{
		"old_name": "foo",
		"new_name": "baz",
		"path":     tmpDir,
		"dry_run":  false,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !result.Success {
		t.Fatalf("Execute failed: %+v", result)
	}
	if result.Data["dry_run"] != false {
		t.Errorf("result dry_run = %v, want false", result.Data["dry_run"])
	}
	if got := totalReplacements(result); got != wantReplacements {
		t.Errorf("total_replacements = %d, want %d", got, wantReplacements)
	}
	checkFiles("rename", wantAfter)
}

// TestReplaceRegexpBoundedModeConcurrentCacheRepeated verifies repeated
// bounded replacements — with freshly compiled regexps sharing a pattern
// string and with distinct patterns — stay correct under concurrency and
// reuse the cached continuation regexp.
func TestReplaceRegexpBoundedModeConcurrentCache(t *testing.T) {
	const limit = int64(1) << 20

	t.Run("identical pattern reuses cached continuation", func(t *testing.T) {
		first, err := newRegexpScan(regexp.MustCompile(`\bfoo\b`), "foo bar foo")
		if err != nil {
			t.Fatal(err)
		}
		second, err := newRegexpScan(regexp.MustCompile(`\bfoo\b`), "foo bar foo")
		if err != nil {
			t.Fatal(err)
		}
		if first.continuation != second.continuation {
			t.Error("expected identical patterns to share the cached continuation *regexp.Regexp")
		}
		other, err := newRegexpScan(regexp.MustCompile(`\bbar\b`), "foo bar foo")
		if err != nil {
			t.Fatal(err)
		}
		if other.continuation == first.continuation {
			t.Error("expected distinct patterns to have distinct continuations")
		}
	})

	type replaceCase struct {
		pattern     string
		input       string
		replacement string
		want        string
		wantCount   int
	}
	cases := []replaceCase{
		{pattern: `\bfoo\b`, input: "foo foobar foo", replacement: "baz", want: "baz foobar baz", wantCount: 2},
		{pattern: `\d+`, input: "a1 b22 c333", replacement: "#", want: "a# b# c#", wantCount: 3},
		{pattern: `(?i)hello`, input: "Hello hello HELLO", replacement: "bye", want: "bye bye bye", wantCount: 3},
		{pattern: `(a)(b)`, input: "ab ab", replacement: "$2$1", want: "ba ba", wantCount: 2},
	}

	t.Run("concurrent identical and distinct patterns", func(t *testing.T) {
		const goroutines = 32
		const iterations = 25

		errs := make(chan error, goroutines*iterations*2)
		var wg sync.WaitGroup
		for g := 0; g < goroutines; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for i := 0; i < iterations; i++ {
					// Identical pattern, freshly compiled each time so the
					// cache is keyed only by re.String().
					identical := cases[0]
					got, count, err := replaceRegexpBoundedMode(
						regexp.MustCompile(identical.pattern), identical.input, identical.replacement, 0, limit, false)
					if err != nil {
						errs <- fmt.Errorf("identical pattern %q: %w", identical.pattern, err)
					} else if got != identical.want || count != identical.wantCount {
						errs <- fmt.Errorf("identical pattern %q: got (%q, %d), want (%q, %d)",
							identical.pattern, got, count, identical.want, identical.wantCount)
					}

					// Distinct patterns rotated across goroutines/iterations.
					tc := cases[(g+i)%len(cases)]
					got, count, err = replaceRegexpBoundedMode(
						regexp.MustCompile(tc.pattern), tc.input, tc.replacement, 0, limit, false)
					if err != nil {
						errs <- fmt.Errorf("pattern %q: %w", tc.pattern, err)
					} else if got != tc.want || count != tc.wantCount {
						errs <- fmt.Errorf("pattern %q: got (%q, %d), want (%q, %d)",
							tc.pattern, got, count, tc.want, tc.wantCount)
					}

					// newRegexpScan directly, exercising its cache path.
					scan, err := newRegexpScan(regexp.MustCompile(tc.pattern), tc.input)
					if err != nil {
						errs <- fmt.Errorf("newRegexpScan %q: %w", tc.pattern, err)
						continue
					}
					scan.reset()
					if m := scan.next(); m == nil || tc.input[m[0]:m[1]] == "" {
						errs <- fmt.Errorf("newRegexpScan %q: unexpected first match %v", tc.pattern, m)
					}
				}
			}(g)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
	})

	t.Run("dry run reports count without changing input", func(t *testing.T) {
		got, count, err := replaceRegexpBoundedMode(regexp.MustCompile(`\bfoo\b`), "foo foo", "baz", 0, limit, true)
		if err != nil {
			t.Fatal(err)
		}
		if got != "foo foo" || count != 2 {
			t.Errorf("dry-run got (%q, %d), want (%q, %d)", got, count, "foo foo", 2)
		}
	})

	// Keep this last: it deliberately fills (and clears) the shared cache.
	t.Run("cache stays bounded at 512 entries", func(t *testing.T) {
		for i := 0; i < maxRegexpContinuationCacheEntries+64; i++ {
			pattern := fmt.Sprintf(`cachebound%d`, i)
			if _, err := newRegexpScan(regexp.MustCompile(pattern), pattern); err != nil {
				t.Fatal(err)
			}
		}
		regexpContinuationCache.RLock()
		size := len(regexpContinuationCache.entries)
		regexpContinuationCache.RUnlock()
		if size > maxRegexpContinuationCacheEntries {
			t.Errorf("continuation cache size = %d, want <= %d", size, maxRegexpContinuationCacheEntries)
		}
	})
}
