package overlay

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeHydrateTestFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHydrateContext_DeclTargetAndSiblings(t *testing.T) {
	dir := t.TempDir()
	writeHydrateTestFile(t, dir, "a.go", "package sample\n\nfunc Alpha() string {\n\treturn Helper()\n}\n\nfunc Beta() string {\n\treturn \"beta-secret-body\"\n}\n")
	writeHydrateTestFile(t, dir, "b.go", "package sample\n\nfunc Helper() string {\n\treturn \"helper-result\"\n}\n\nfunc Unused() string {\n\treturn \"unused\"\n}\n")

	out, err := HydrateContext(dir, []string{"a.go::decl:function_declaration::Alpha:0"}, nil, HydrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[Canopy pre-hydrated context for declared resources — use these exact paths, line ranges, and signatures before calling read_file]",
		"- a.go (",
		"9 lines",
		"Alpha [L3-L5]",
		"func Alpha() string",
		"L3: func Alpha() string {",
		"L4: \treturn Helper()",
		"L5: }",
		"Same-package sibling symbols:",
		"b.go:",
		"Helper [L3-L5]",
		"func Helper() string",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("hydrated context missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "beta-secret-body") {
		t.Errorf("hydrated context should exclude Beta body:\n%s", out)
	}
	if strings.Contains(out, "Beta") {
		t.Errorf("hydrated context should exclude Beta declaration:\n%s", out)
	}
}

func TestHydrateContext_MethodDeclTarget(t *testing.T) {
	dir := t.TempDir()
	writeHydrateTestFile(t, dir, "methods.go", "package sample\n\ntype Bar struct{}\n\nfunc (b *Bar) Baz() string {\n\treturn \"baz-result\"\n}\n\nfunc Other() string {\n\treturn \"other-result\"\n}\n")

	out, err := HydrateContext(dir, []string{"methods.go::decl:method_definition::b *Bar.Baz:0"}, nil, HydrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Bar.Baz [L5-L7]",
		"L5: func (b *Bar) Baz() string {",
		"L6: \treturn \"baz-result\"",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("hydrated context missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "other-result") {
		t.Errorf("hydrated context should exclude Other body:\n%s", out)
	}
}

func TestHydrateContext_WholeFileOutlineAndNewFile(t *testing.T) {
	dir := t.TempDir()
	writeHydrateTestFile(t, dir, "whole.go", "package sample\n\nfunc First() int {\n\treturn 1\n}\n\nfunc Second() int {\n\treturn 2\n}\n")

	out, err := HydrateContext(dir, []string{"whole.go", "fresh.go"}, nil, HydrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"- whole.go (",
		"9 lines",
		"First [L3-L5]",
		"func First() int",
		"Second [L7-L9]",
		"func Second() int",
		"- fresh.go (new file — does not exist yet)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("hydrated context missing %q:\n%s", want, out)
		}
	}
}

func TestHydrateContext_SeedChangesOverrideDisk(t *testing.T) {
	dir := t.TempDir()
	writeHydrateTestFile(t, dir, "main.go", "package sample\n\nfunc Caller() int {\n\treturn UpstreamVal()\n}\n")
	oldTypes := "package sample\n\nfunc OldOnly() int {\n\treturn 0\n}\n\nfunc UpstreamVal() int {\n\treturn 1\n}\n"
	writeHydrateTestFile(t, dir, "types.go", oldTypes)

	seedTypes := "package sample\n\n// upstream staged\n\nfunc UpstreamVal() int { return 42 }\n"
	seed := FileChange{
		RelPath:    "types.go",
		Base:       []byte(oldTypes),
		BaseExists: true,
		After:      []byte(seedTypes),
		AfterMode:  0o644,
	}

	out, err := HydrateContext(dir, []string{"main.go"}, []FileChange{seed}, HydrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Upstream staged changes visible in overlay:",
		"- types.go (modified)",
		"UpstreamVal",
		"func UpstreamVal() int",
		"[L5-L5]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("hydrated context missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "OldOnly") {
		t.Errorf("hydrated context should use seed version without OldOnly:\n%s", out)
	}

	sibIdx := strings.Index(out, "Same-package sibling symbols:")
	if sibIdx < 0 {
		t.Fatalf("hydrated context missing sibling section:\n%s", out)
	}
	siblingSection := out[sibIdx:]
	if upIdx := strings.Index(siblingSection, "Upstream staged changes visible in overlay:"); upIdx >= 0 {
		siblingSection = siblingSection[:upIdx]
	}
	for _, want := range []string{"types.go:", "UpstreamVal", "[L5-L5]", "func UpstreamVal() int"} {
		if !strings.Contains(siblingSection, want) {
			t.Errorf("sibling section missing %q:\n%s", want, siblingSection)
		}
	}
}

func TestHydrateContext_RespectsMaxBytes(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	sb.WriteString("package sample\n\n")
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&sb, "func F%d() int {\n\treturn %d\n}\n\n", i, i)
	}
	writeHydrateTestFile(t, dir, "big.go", sb.String())

	out, err := HydrateContext(dir, []string{"big.go"}, nil, HydrateOptions{MaxBytes: 300})
	if err != nil {
		t.Fatal(err)
	}
	if out == "" {
		t.Fatal("hydrated context is empty")
	}
	if !strings.Contains(out, "[hydrated context truncated]") {
		t.Errorf("hydrated context should contain truncation marker:\n%s", out)
	}
	if len(out) > 300 {
		t.Errorf("hydrated context length = %d, want <= 300:\n%s", len(out), out)
	}
	if !strings.HasSuffix(out, "... [hydrated context truncated]") {
		t.Errorf("hydrated context should end with truncation marker:\n%s", out)
	}
}

func TestHydrateContext_CrossPackageImports(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "svc"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeHydrateTestFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.22\n")
	writeHydrateTestFile(t, filepath.Join(dir, "pkg", "core"), "types.go", "package core\n\ntype Config struct {\n\tName string\n}\n\nfunc NewConfig(name string) Config {\n\treturn Config{Name: name}\n}\n\nfunc helperHidden() {}\n")
	writeHydrateTestFile(t, filepath.Join(dir, "pkg", "svc"), "use.go", "package svc\n\nimport \"example.com/demo/pkg/core\"\n\nfunc Build() core.Config {\n\treturn core.NewConfig(\"ok\")\n}\n")

	out, err := HydrateContext(dir, []string{"pkg/svc/use.go"}, nil, HydrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Imported local signatures:",
		"pkg/core (pkg/core/types.go):",
		"NewConfig",
		"Config",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("cross-package hydrated context missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "helperHidden") {
		t.Errorf("imported section should not include unexported helperHidden:\n%s", out)
	}
}

func TestHydrateContext_CallersAndImpact(t *testing.T) {
	dir := t.TempDir()
	writeHydrateTestFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.22\n")
	writeHydrateTestFile(t, dir, "a.go", "package sample\n\nfunc TargetFn() int {\n\treturn 42\n}\n")
	writeHydrateTestFile(t, dir, "caller.go", "package sample\n\nfunc UseTarget() int {\n\treturn TargetFn()\n}\n")

	out, err := HydrateContext(dir, []string{"a.go::decl:function_declaration::TargetFn:0"}, nil, HydrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Callers / impacted files:",
		"caller.go:",
		"UseTarget",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("caller hydrated context missing %q:\n%s", want, out)
		}
	}
}

func TestSuggestVerificationCommand_FocusedAndFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeHydrateTestFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.22\n")
	writeHydrateTestFile(t, filepath.Join(dir, "pkg", "a"), "a.go", "package a\n\nfunc Compute() int {\n\treturn 7\n}\n")
	writeHydrateTestFile(t, filepath.Join(dir, "pkg", "a"), "a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestCompute(t *testing.T) {\n\tif Compute() != 7 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n")

	got := SuggestVerificationCommand(dir, []string{"pkg/a/a.go"}, nil)
	if !strings.Contains(got, "go test ./pkg/a") {
		t.Fatalf("SuggestVerificationCommand = %q, want go test ./pkg/a", got)
	}
	if !strings.Contains(got, "TestCompute") {
		t.Fatalf("SuggestVerificationCommand = %q, want TestCompute", got)
	}

	if none := SuggestVerificationCommand(dir, []string{"README.md"}, nil); none != "" {
		t.Fatalf("SuggestVerificationCommand non-go = %q, want empty", none)
	}
}

func TestSuggestVerificationCommand_EntityScopedSingleFunction(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeHydrateTestFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.22\n")
	writeHydrateTestFile(t, filepath.Join(dir, "pkg", "a"), "a.go", "package a\n\nfunc Alpha() int {\n\treturn 1\n}\n\nfunc Beta() int {\n\treturn 2\n}\n")
	writeHydrateTestFile(t, filepath.Join(dir, "pkg", "a"), "other.go", "package a\n\nfunc Gamma() int {\n\treturn 3\n}\n")
	writeHydrateTestFile(t, filepath.Join(dir, "pkg", "a"), "a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestAlpha(t *testing.T) {\n\tif Alpha() != 1 {\n\t\tt.Fatal(\"bad alpha\")\n\t}\n}\n\nfunc TestBeta(t *testing.T) {\n\tif Beta() != 2 {\n\t\tt.Fatal(\"bad beta\")\n\t}\n}\n\nfunc TestGamma(t *testing.T) {\n\tif Gamma() != 3 {\n\t\tt.Fatal(\"bad gamma\")\n\t}\n}\n")

	gotEntity := SuggestVerificationCommand(dir, []string{"pkg/a/a.go::decl:function_declaration::Alpha:0"}, nil)
	if !strings.Contains(gotEntity, "go test ./pkg/a") {
		t.Fatalf("entity command = %q, want go test ./pkg/a", gotEntity)
	}
	if !strings.Contains(gotEntity, "TestAlpha") {
		t.Fatalf("entity command = %q, want TestAlpha", gotEntity)
	}
	if strings.Contains(gotEntity, "TestBeta") || strings.Contains(gotEntity, "TestGamma") {
		t.Fatalf("entity command %q leaked unrelated tests", gotEntity)
	}

	gotFile := SuggestVerificationCommand(dir, []string{"pkg/a/a.go"}, nil)
	if !strings.Contains(gotFile, "TestAlpha") || !strings.Contains(gotFile, "TestBeta") {
		t.Fatalf("file command = %q, want TestAlpha and TestBeta", gotFile)
	}
	if strings.Contains(gotFile, "TestGamma") {
		t.Fatalf("file command %q leaked sibling file TestGamma", gotFile)
	}
}

func TestHydrateContext_TaskPrioritizedAndOutlineOnly(t *testing.T) {
	dir := t.TempDir()
	writeHydrateTestFile(t, dir, "go.mod", "module example.com/prio\n\ngo 1.22\n")
	var big strings.Builder
	big.WriteString("package sample\n\n")
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&big, "func HelperFn%02d() int {\n\treturn %d\n}\n\n", i, i)
	}
	big.WriteString("func HandleEdgeLoopRegion(x int) int {\n\treturn x + 1\n}\n")
	writeHydrateTestFile(t, dir, "big.go", big.String())
	writeHydrateTestFile(t, dir, "sibling.go", "package sample\n\nfunc SiblingExported() int {\n\treturn 9\n}\n")

	out, err := HydrateContext(dir, []string{"big.go"}, nil, HydrateOptions{
		MaxOutlineSymbols: 10,
		TaskHint:          "Fix HandleEdgeLoopRegion overflow in big.go",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "HandleEdgeLoopRegion") {
		t.Fatalf("task-mentioned symbol beyond MaxOutlineSymbols missing:\n%s", out)
	}
	if !strings.Contains(out, "Same-package sibling symbols:") {
		t.Fatalf("expected sibling section in normal mode:\n%s", out)
	}

	outlineOnly, err := HydrateContext(dir, []string{"big.go"}, nil, HydrateOptions{
		MaxOutlineSymbols: 10,
		TaskHint:          "Fix HandleEdgeLoopRegion overflow",
		OutlineOnly:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outlineOnly, "HandleEdgeLoopRegion") {
		t.Fatalf("outline-only mode missing prioritized symbol:\n%s", outlineOnly)
	}
	if strings.Contains(outlineOnly, "Same-package sibling symbols:") || strings.Contains(outlineOnly, "SiblingExported") {
		t.Fatalf("outline-only mode included sibling symbols:\n%s", outlineOnly)
	}
}
