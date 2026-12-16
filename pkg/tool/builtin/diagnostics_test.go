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
	if shadowDiag == "" || !strings.Contains(shadowDiag, "shadow_bad.go") {
		t.Fatalf("expected syntax diagnostics for broken Go file without go.mod, got: %q", shadowDiag)
	}
	goodShadow := filepath.Join(shadowDir, "shadow_good.go")
	if err := os.WriteFile(goodShadow, []byte("package shadow\n\nfunc Clean() int { return 1 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if clean := postEditDiagnostics(context.Background(), goodShadow); clean != "" {
		t.Fatalf("expected no diagnostics for clean Go file without go.mod, got: %q", clean)
	}
}

func TestSyntaxDiagnosticsForGoFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.go")
	if err := os.WriteFile(good, []byte("package ok\n\nfunc Clean() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := syntaxDiagnosticsForGoFile(good); got != "" {
		t.Fatalf("syntaxDiagnosticsForGoFile(good) = %q, want \"\"", got)
	}

	bad := filepath.Join(dir, "bad.go")
	if err := os.WriteFile(bad, []byte("package bad\n\nfunc broken( {\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := syntaxDiagnosticsForGoFile(bad)
	if got == "" || !strings.Contains(got, "bad.go") {
		t.Fatalf("syntaxDiagnosticsForGoFile(bad) = %q, want parser diagnostic containing file name", got)
	}
	if len(got) > postEditDiagnosticsMaxBytes {
		t.Fatalf("diagnostics exceeded cap: %d > %d", len(got), postEditDiagnosticsMaxBytes)
	}
}

func TestPostEditDiagnostics_SyntaxModeUsesFastGoSyntax(t *testing.T) {
	t.Setenv(postEditDiagnosticsEnv, " SyNtAx ")
	moduleDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(moduleDir, "go.mod"), []byte("module example.com/syntaxmode\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Syntactically valid but type-incorrect: syntax mode must not run
	// go build, so no diagnostics are reported.
	typeErr := filepath.Join(moduleDir, "typeerr.go")
	if err := os.WriteFile(typeErr, []byte("package syntaxmode\n\nfunc F() int { return undefinedSymbol }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := postEditDiagnostics(context.Background(), typeErr); got != "" {
		t.Fatalf("syntax mode postEditDiagnostics(typeErr) = %q, want \"\" (no subprocess build)", got)
	}
	syntaxErr := filepath.Join(moduleDir, "syntaxerr.go")
	if err := os.WriteFile(syntaxErr, []byte("package syntaxmode\n\nfunc broken( {\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := postEditDiagnostics(context.Background(), syntaxErr)
	if got == "" || !strings.Contains(got, "syntaxerr.go") {
		t.Fatalf("syntax mode postEditDiagnostics(syntaxErr) = %q, want parser diagnostic", got)
	}
	if want := syntaxDiagnosticsForGoFile(syntaxErr); got != want {
		t.Fatalf("syntax mode diagnostics = %q, want syntaxDiagnosticsForGoFile = %q", got, want)
	}
}

func TestPostEditDiagnostics_NoGoModShadowUsesGoSyntax(t *testing.T) {
	shadowDir := t.TempDir()
	bad := filepath.Join(shadowDir, "shadow_bad.go")
	if err := os.WriteFile(bad, []byte("package shadow\n\nfunc broken( {\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := postEditDiagnostics(context.Background(), bad)
	if got == "" || !strings.Contains(got, "shadow_bad.go") {
		t.Fatalf("no-go.mod shadow diagnostics = %q, want parser diagnostic", got)
	}
	if want := syntaxDiagnosticsForGoFile(bad); got != want {
		t.Fatalf("no-go.mod shadow diagnostics = %q, want syntaxDiagnosticsForGoFile = %q", got, want)
	}
	good := filepath.Join(shadowDir, "shadow_good.go")
	if err := os.WriteFile(good, []byte("package shadow\n\nfunc Clean() int { return 1 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if clean := postEditDiagnostics(context.Background(), good); clean != "" {
		t.Fatalf("no-go.mod shadow clean diagnostics = %q, want \"\"", clean)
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

func writeFakeProbeBinary(t *testing.T, binDir, name, script string) {
	t.Helper()
	p := filepath.Join(binDir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestPostEditDiagnostics_PolyglotProbesAndIsolation(t *testing.T) {
	binDir := t.TempDir()
	cargoEnvLog := filepath.Join(t.TempDir(), "cargo_target_env.txt")

	writeFakeProbeBinary(t, binDir, "ruff", `echo "$3:2:5: F821 undefined name 'missing_fn'" >&2; exit 1`)
	writeFakeProbeBinary(t, binDir, "tsc", `echo "src/app.ts(3,10): error TS2304: Cannot find name 'unknownSym'." >&2; exit 1`)
	writeFakeProbeBinary(t, binDir, "cargo", "printf '%s' \"${CARGO_TARGET_DIR:-}\" > \""+cargoEnvLog+"\"\necho \"src/lib.rs:2:12: error[E0425]: cannot find value bad\" >&2\nexit 1")

	t.Setenv("PATH", binDir+string(filepath.ListSeparator)+os.Getenv("PATH"))
	t.Setenv("CARGO_TARGET_DIR", "")

	// 1. Python ruff probe + source context
	pyDir := t.TempDir()
	pyFile := filepath.Join(pyDir, "mod.py")
	if err := os.WriteFile(pyFile, []byte("def fn():\n    return missing_fn()\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pyDiag := postEditDiagnostics(context.Background(), pyFile)
	if !strings.Contains(pyDiag, "F821") || !strings.Contains(pyDiag, ">>>    2:") {
		t.Fatalf("python ruff diagnostics = %q, want F821 and line 2 context", pyDiag)
	}

	// 2. BUCKLEY_EDIT_DIAGNOSTICS=syntax skips subprocess probes cleanly
	t.Setenv(postEditDiagnosticsEnv, "syntax")
	if synOnly := postEditDiagnostics(context.Background(), pyFile); synOnly != "" {
		t.Fatalf("syntax mode python diagnostics = %q, want empty on valid syntax", synOnly)
	}
	t.Setenv(postEditDiagnosticsEnv, "")

	// 3. TypeScript tsc probe + path(line,col) context
	tsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tsDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tsDir, "tsconfig.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	tsFile := filepath.Join(tsDir, "src", "app.ts")
	if err := os.WriteFile(tsFile, []byte("export function f() {\n  const x = 1;\n  return unknownSym;\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tsDiag := postEditDiagnostics(context.Background(), tsFile)
	if !strings.Contains(tsDiag, "TS2304") || !strings.Contains(tsDiag, ">>>    3:") {
		t.Fatalf("ts diagnostics = %q, want TS2304 and line 3 context", tsDiag)
	}

	// 4. Rust cargo check probe receives isolated CARGO_TARGET_DIR when unset
	rsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rsDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rsDir, "Cargo.toml"), []byte("[package]\nname = \"demo\"\nversion = \"0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rsFile := filepath.Join(rsDir, "src", "lib.rs")
	if err := os.WriteFile(rsFile, []byte("pub fn f() -> i32 {\n    return bad;\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rsDiag := postEditDiagnostics(context.Background(), rsFile)
	if !strings.Contains(rsDiag, "E0425") || !strings.Contains(rsDiag, ">>>    2:") {
		t.Fatalf("rust diagnostics = %q, want E0425 and line 2 context", rsDiag)
	}
	seenTarget, err := os.ReadFile(cargoEnvLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.TrimSpace(string(seenTarget)), "cargo-target") {
		t.Fatalf("rust probe CARGO_TARGET_DIR = %q, want isolated .../cargo-target", string(seenTarget))
	}
}
