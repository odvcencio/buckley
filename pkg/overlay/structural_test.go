package overlay

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	canopymodel "m31labs.dev/canopy/pkg/model"
)

func TestSyntaxDiagnostics_Polyglot(t *testing.T) {
	if got := SyntaxDiagnostics("add.go", []byte("package p\n\nfunc Add(a, b int) int { return a + b }\n")); got != "" {
		t.Errorf("valid Go: got %q, want empty diagnostics", got)
	}
	if got := SyntaxDiagnostics("add.ts", []byte("export function add(a: number, b: number): number {\n\treturn a + b;\n}\n")); got != "" {
		t.Errorf("valid TypeScript: got %q, want empty diagnostics", got)
	}

	brokenGo := SyntaxDiagnostics("broken.go", []byte("package p\nfunc f( {\n"))
	if brokenGo == "" {
		t.Error("broken Go: got empty diagnostics, want non-empty")
	} else if !strings.Contains(brokenGo, ":2:") {
		t.Errorf("broken Go: got %q, want 1-based line:col on line 2", brokenGo)
	}

	brokenTS := SyntaxDiagnostics("app.ts", []byte("function f(a: number {\n"))
	if brokenTS == "" {
		t.Error("broken TypeScript: got empty diagnostics, want non-empty")
	} else if !strings.Contains(brokenTS, ":1:") {
		t.Errorf("broken TypeScript: got %q, want 1-based line:col on line 1", brokenTS)
	}

	if got := SyntaxDiagnostics("notes.unknownext", []byte("package p\nfunc f( {\n")); got != "" {
		t.Errorf("unknown extension: got %q, want empty diagnostics", got)
	}
	if got := SyntaxDiagnostics("empty.go", nil); got != "" {
		t.Errorf("empty input: got %q, want empty diagnostics", got)
	}
	if got := SyntaxDiagnostics("empty.go", []byte{}); got != "" {
		t.Errorf("empty input: got %q, want empty diagnostics", got)
	}

	manyErrors := "package p\n" + strings.Repeat("func f( {\n", 15)
	diag := SyntaxDiagnostics("many.go", []byte(manyErrors))
	if diag == "" {
		t.Fatal("many syntax errors: got empty diagnostics, want non-empty")
	}
	if lines := strings.Count(diag, "\n") + 1; lines > 8 {
		t.Errorf("many syntax errors: got %d lines (%q), want at most 8", lines, diag)
	}
}

func TestOverlayIndex_AppliesUpdatesAndDeletions(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	write("a.go", "package p\n\nfunc Foo() int { return 1 }\n")
	write("errgone.go", "package p\n\nfunc Qux() int { return 4 }\n")
	write("gone.go", "package p\n\nfunc Bar() int { return 2 }\n")

	builder := sharedIndexBuilder()
	if builder == nil {
		t.Fatal("sharedIndexBuilder() returned nil")
	}
	base, err := builder.BuildPaths(context.Background(), root, []string{"a.go", "errgone.go", "gone.go"})
	if err != nil {
		t.Fatalf("BuildPaths: %v", err)
	}
	if base == nil {
		t.Fatal("BuildPaths returned nil index")
	}

	// Canopy's tree-sitter Go parser recovers from syntax errors without
	// returning a non-nil error, so seed Errors directly instead of
	// relying on broken Go to produce a ParseError. Filtering errgone.go
	// out of Files so the deletions below exercise removal from Errors
	// (errgone.go) as well as Files (gone.go), and errfixed.go exercises
	// removal from Errors once it parses cleanly.
	withError := base
	withError.Errors = append(withError.Errors,
		canopymodel.ParseError{Path: "errgone.go", Error: "synthetic parse error"},
		canopymodel.ParseError{Path: "errfixed.go", Error: "synthetic parse error"},
	)
	filesWithoutErrgone := make([]canopymodel.FileSummary, 0, len(withError.Files))
	for _, f := range withError.Files {
		if f.Path != "errgone.go" {
			filesWithoutErrgone = append(filesWithoutErrgone, f)
		}
	}
	withError.Files = filesWithoutErrgone

	next, err := OverlayIndex(withError, []FileChange{
		{RelPath: "a.go::decl:Foo", After: []byte("package p\n\nfunc Foo() int { return 2 }\n")},
		{RelPath: "gone.go", Deleted: true},
		{RelPath: "errgone.go", Deleted: true},
		{RelPath: "errfixed.go", After: []byte("package p\n\nfunc Fixed() int { return 7 }\n")},
	})
	if err != nil {
		t.Fatalf("OverlayIndex: %v", err)
	}
	if next == nil {
		t.Fatal("OverlayIndex returned nil index")
	}

	var nextFilePaths, nextErrorPaths []string
	for _, f := range next.Files {
		nextFilePaths = append(nextFilePaths, f.Path)
		if strings.Contains(f.Path, "::") {
			t.Errorf("Files contains unstripped decl suffix path %q", f.Path)
		}
	}
	for _, e := range next.Errors {
		nextErrorPaths = append(nextErrorPaths, e.Path)
	}

	if !slices.Contains(nextFilePaths, "a.go") {
		t.Errorf("Files = %v, want a.go present after decl-suffix update", nextFilePaths)
	}
	if slices.Contains(nextFilePaths, "gone.go") {
		t.Errorf("Files = %v, want gone.go removed by Deleted", nextFilePaths)
	}
	if slices.Contains(nextFilePaths, "errgone.go") {
		t.Errorf("Files = %v, want errgone.go removed by Deleted", nextFilePaths)
	}
	if slices.Contains(nextErrorPaths, "gone.go") {
		t.Errorf("Errors = %v, want gone.go absent", nextErrorPaths)
	}
	if slices.Contains(nextErrorPaths, "errgone.go") {
		t.Errorf("Errors = %v, want errgone.go removed by Deleted", nextErrorPaths)
	}
	if !slices.Contains(nextFilePaths, "errfixed.go") {
		t.Errorf("Files = %v, want errfixed.go present after clean parse", nextFilePaths)
	}
	if slices.Contains(nextErrorPaths, "errfixed.go") {
		t.Errorf("Errors = %v, want errfixed.go removed once parsed cleanly", nextErrorPaths)
	}

	emptyBase, err := OverlayIndex(nil, []FileChange{
		{RelPath: "a.go", After: []byte("package p\n\nfunc Foo() int { return 1 }\n")},
	})
	if err != nil {
		t.Fatalf("OverlayIndex(nil, ...): %v", err)
	}
	if emptyBase == nil {
		t.Fatal("OverlayIndex(nil, ...) returned nil index")
	}
	var emptyBasePaths []string
	for _, f := range emptyBase.Files {
		emptyBasePaths = append(emptyBasePaths, f.Path)
	}
	if !slices.Contains(emptyBasePaths, "a.go") {
		t.Errorf("OverlayIndex(nil, ...) Files = %v, want a.go present", emptyBasePaths)
	}

	nilChanges, err := OverlayIndex(nil, nil)
	if err != nil {
		t.Fatalf("OverlayIndex(nil, nil): %v", err)
	}
	if nilChanges == nil {
		t.Fatal("OverlayIndex(nil, nil) returned nil index")
	}
}

func TestAnalyzeChanges_BodyOnlySingleLineAndMultiLine(t *testing.T) {
	root := t.TempDir()
	base := []byte("package calc\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n")
	if err := os.WriteFile(filepath.Join(root, "calc.go"), base, 0o644); err != nil {
		t.Fatalf("write calc.go: %v", err)
	}

	cases := []struct {
		name  string
		after string
	}{
		{
			name:  "SingleLine",
			after: "package calc\n\nfunc Add(a, b int) int {\n\treturn a + b + 1\n}\n",
		},
		{
			name:  "MultiLine",
			after: "package calc\n\nfunc Add(a, b int) int {\n\tsum := a + b\n\treturn sum + 1\n}\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			delta, err := AnalyzeChanges(root, []FileChange{
				{
					RelPath:    "calc.go",
					Base:       base,
					BaseExists: true,
					After:      []byte(tc.after),
				},
			})
			if err != nil {
				t.Fatalf("AnalyzeChanges: %v", err)
			}
			if delta.SignatureChanged {
				t.Errorf("SignatureChanged = true, want false (delta=%+v)", delta)
			}
			if !slices.Contains(delta.ModifiedSymbols, "Add") {
				t.Errorf("ModifiedSymbols = %v, want it to contain Add (delta=%+v)", delta.ModifiedSymbols, delta)
			}
		})
	}
}

func TestAnalyzeChanges_SignatureChangeAndImpact(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	calcBase := "package calc\n\nfunc ComputeTotal(a int) int { return a }\n"
	write("calc/calc.go", calcBase)
	write("app/app.go", "package app\n\nimport \"example.com/calc\"\n\nfunc Run(v int) int { return calc.ComputeTotal(v) }\n")
	write("app/app_test.go", "package app\n\nimport \"testing\"\n\nfunc TestAppRuns(t *testing.T) { _ = Run(1) }\n")

	delta, err := AnalyzeChanges(root, []FileChange{
		{
			RelPath:    "calc/calc.go",
			Base:       []byte(calcBase),
			BaseExists: true,
			After:      []byte("package calc\n\nfunc ComputeTotal(a, b int) int { return a + b }\n"),
		},
	})
	if err != nil {
		t.Fatalf("AnalyzeChanges: %v", err)
	}
	if !delta.SignatureChanged {
		t.Errorf("SignatureChanged = false, want true (delta=%+v)", delta)
	}
	if !slices.Contains(delta.ChangedSignatures, "ComputeTotal") {
		t.Errorf("ChangedSignatures = %v, want it to contain ComputeTotal (delta=%+v)", delta.ChangedSignatures, delta)
	}
	if !slices.Contains(delta.ImpactedFiles, "app/app.go") {
		t.Errorf("ImpactedFiles = %v, want it to contain app/app.go (delta=%+v)", delta.ImpactedFiles, delta)
	}
	if !slices.Contains(delta.SuggestedTests, "TestAppRuns") {
		t.Errorf("SuggestedTests = %v, want it to contain TestAppRuns (delta=%+v)", delta.SuggestedTests, delta)
	}
	if !strings.Contains(delta.SuggestedRunRegex, "TestAppRuns") {
		t.Errorf("SuggestedRunRegex = %q, want it to mention TestAppRuns (delta=%+v)", delta.SuggestedRunRegex, delta)
	}
	if delta.SuggestedRunRegex != "^(TestAppRuns)$" {
		t.Errorf("SuggestedRunRegex = %q, want %q (delta=%+v)", delta.SuggestedRunRegex, "^(TestAppRuns)$", delta)
	}
}
