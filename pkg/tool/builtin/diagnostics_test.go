package builtin

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPostEditDiagnostics_BuildsContainingPackage(t *testing.T) {
	moduleDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(moduleDir, "go.mod"), []byte("module example.com/test\n\ngo 1.26\n"), 0644); err != nil {
		t.Fatalf("creating module: %v", err)
	}
	if err := os.WriteFile(filepath.Join(moduleDir, "broken.go"), []byte("package test\n\nfunc broken( {\n"), 0644); err != nil {
		t.Fatalf("creating root package with an error: %v", err)
	}

	packageDir := filepath.Join(moduleDir, "nested")
	if err := os.Mkdir(packageDir, 0755); err != nil {
		t.Fatalf("creating nested package: %v", err)
	}
	goFile := filepath.Join(packageDir, "valid.go")
	if err := os.WriteFile(goFile, []byte("package nested\n\nfunc Valid() {}\n"), 0644); err != nil {
		t.Fatalf("creating nested package source: %v", err)
	}

	if got := postEditDiagnostics(context.Background(), goFile); got != "" {
		t.Fatalf("postEditDiagnostics() = %q, want no diagnostics from the valid nested package", got)
	}
}

func TestPostEditDiagnostics_SourceContextAndOverlayFallback(t *testing.T) {
	// 1. Go file inside a module gets compiler error + >>> source context window.
	moduleDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(moduleDir, "go.mod"), []byte("module example.com/ctx\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goFile := filepath.Join(moduleDir, "broken.go")
	src := "package ctx\n\nfunc Ok() int {\n\treturn 1\n}\n\nfunc Bad() int {\n\treturn undefinedSymbol\n}\n"
	if err := os.WriteFile(goFile, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got := postEditDiagnostics(context.Background(), goFile)
	if !strings.Contains(got, "undefinedSymbol") || !strings.Contains(got, "Context around broken.go:8:") || !strings.Contains(got, ">>>    8:") {
		t.Fatalf("expected error line source context, got:\n%s", got)
	}
	if len(got) > postEditDiagnosticsMaxBytes {
		t.Fatalf("diagnostics exceeded cap: %d > %d", len(got), postEditDiagnosticsMaxBytes)
	}

	// 2. Overlay-style Go file without go.mod falls back to syntax diagnostics cleanly.
	shadowDir := t.TempDir()
	badShadow := filepath.Join(shadowDir, "shadow_bad.go")
	if err := os.WriteFile(badShadow, []byte("package shadow\n\nfunc broken( {\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shadowDiag := postEditDiagnostics(context.Background(), badShadow)
	if shadowDiag == "" || !strings.Contains(shadowDiag, "Context around shadow_bad.go:") {
		t.Fatalf("expected syntax diagnostics + context for broken Go file without go.mod, got: %q", shadowDiag)
	}
	goodShadow := filepath.Join(shadowDir, "shadow_good.go")
	if err := os.WriteFile(goodShadow, []byte("package shadow\n\nfunc Clean() int { return 1 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if clean := postEditDiagnostics(context.Background(), goodShadow); clean != "" {
		t.Fatalf("expected no diagnostics for clean Go file without go.mod, got: %q", clean)
	}
}

func TestPostEditDiagnostics_CoalescesConcurrentPackageProbes(t *testing.T) {
	var group diagFlightGroup
	var runs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	var wg sync.WaitGroup
	results := make([]string, 4)
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0] = group.do("pkg|false", func() string {
			runs.Add(1)
			close(started)
			<-release
			return "shared-diag"
		})
	}()
	<-started
	for i := 1; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = group.do("pkg|false", func() string {
				runs.Add(1)
				return "shared-diag"
			})
		}(i)
	}
	for group.joined.Load() < 3 {
		runtime.Gosched()
	}
	close(release)
	wg.Wait()

	if got := runs.Load(); got != 1 {
		t.Fatalf("coalesced runs = %d, want 1", got)
	}
	for i, r := range results {
		if r != "shared-diag" {
			t.Fatalf("result[%d] = %q, want shared-diag", i, r)
		}
	}
}
