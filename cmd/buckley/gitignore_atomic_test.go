package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestEnsureGitExcludeHasBuckleyLogIgnoreConcurrentAtomicWrites(t *testing.T) {
	gitDir := filepath.Join(t.TempDir(), ".git")
	path := filepath.Join(gitDir, "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir git dir: %v", err)
	}
	const existing = "# pre-existing exclude\n*.local\n!important.local\n"
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatalf("write exclude: %v", err)
	}

	const workers = 32
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- ensureGitExcludeHasBuckleyLogIgnore(gitDir)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("ensure exclude: %v", err)
		}
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read exclude: %v", err)
	}
	text := string(content)
	for _, line := range strings.Split(strings.TrimSuffix(existing, "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			if !strings.Contains(text, line) {
				t.Errorf("pre-existing comment %q was not preserved in:\n%s", line, text)
			}
		} else if !gitignoreHasLine(text, line) {
			t.Errorf("pre-existing exclude line %q was not preserved in:\n%s", line, text)
		}
	}
	if count := strings.Count(text, "**/.buckley/logs/"); count != 1 {
		t.Errorf("expected Buckley ignore rule once, got %d in:\n%s", count, text)
	}
}
