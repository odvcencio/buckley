package overlay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const declTestMethods = "package sample\n\ntype Bar struct{}\n\nfunc (b *Bar) Baz() string {\n\treturn \"baz\"\n}\n\nfunc Alpha() int {\n\treturn 1\n}\n"

func TestReadDecl_BareQualifiedAndPathForm(t *testing.T) {
	dir := t.TempDir()
	writeHydrateTestFile(t, dir, "methods.go", declTestMethods)

	span, err := ReadDecl(dir, "methods.go", "Bar.Baz")
	if err != nil {
		t.Fatal(err)
	}
	if span.RelPath != "methods.go" || span.StartLine != 5 || span.EndLine != 7 {
		t.Errorf("unexpected span: %+v", span)
	}
	if span.Text != "func (b *Bar) Baz() string {\n\treturn \"baz\"\n}" {
		t.Errorf("unexpected text: %q", span.Text)
	}
	if !strings.Contains(span.Kind, "method") {
		t.Errorf("unexpected kind: %q", span.Kind)
	}

	span, err = ReadDecl(dir, "methods.go", "Alpha")
	if err != nil {
		t.Fatal(err)
	}
	if span.StartLine != 9 || span.EndLine != 11 || span.Text != "func Alpha() int {\n\treturn 1\n}" {
		t.Errorf("unexpected bare span: %+v", span)
	}

	span, err = ReadDecl(dir, "", "methods.go::decl:Alpha")
	if err != nil {
		t.Fatal(err)
	}
	if span.RelPath != "methods.go" || span.Symbol != "Alpha" || span.StartLine != 9 {
		t.Errorf("unexpected path-form span: %+v", span)
	}

	span, err = ReadDecl(dir, "methods.go::decl:Alpha", "")
	if err != nil {
		t.Fatal(err)
	}
	if span.StartLine != 9 || span.EndLine != 11 {
		t.Errorf("unexpected relPath-form span: %+v", span)
	}

	if _, err := ReadDecl(dir, "methods.go", "Missing"); err == nil {
		t.Error("expected error for missing symbol")
	}
	if _, err := ReadDecl(dir, "../methods.go", "Alpha"); err == nil {
		t.Error("expected error for escaping path")
	}
}

func TestEditDecl_ValidReplacementPreservesSurroundingsAndPerms(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.go")
	writeHydrateTestFile(t, dir, "a.go", "package sample\n\nfunc Alpha() int {\n\treturn 1\n}\n\nfunc Keep() int {\n\treturn 2\n}\n")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := EditDecl(dir, "a.go", "Alpha", "func Alpha() int {\n\treturn 42\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	if result.OldStartLine != 3 || result.OldEndLine != 5 || result.NewEndLine != 5 {
		t.Errorf("unexpected result: %+v", result)
	}
	if result.Diagnostics != "" {
		t.Errorf("unexpected diagnostics: %q", result.Diagnostics)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "package sample\n\nfunc Alpha() int {\n\treturn 42\n}\n\nfunc Keep() int {\n\treturn 2\n}\n"
	if string(data) != want {
		t.Errorf("file mismatch:\n got %q\nwant %q", string(data), want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("permissions not preserved: %o", info.Mode().Perm())
	}
}

func TestEditDecl_MissingSymbolLeavesFileUnchanged(t *testing.T) {
	dir := t.TempDir()
	content := "package sample\n\nfunc Alpha() int {\n\treturn 1\n}\n"
	writeHydrateTestFile(t, dir, "a.go", content)

	if _, err := EditDecl(dir, "a.go", "Missing", "func Missing() int {\n\treturn 0\n}\n"); err == nil {
		t.Fatal("expected error for missing symbol")
	}
	data, err := os.ReadFile(filepath.Join(dir, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != content {
		t.Errorf("file changed on failed edit:\n got %q\nwant %q", string(data), content)
	}
}

func TestEditDecl_ParseDiagnostics(t *testing.T) {
	dir := t.TempDir()
	writeHydrateTestFile(t, dir, "a.go", "package sample\n\nfunc Alpha() int {\n\treturn 1\n}\n")

	result, err := EditDecl(dir, "a.go", "Alpha", "func Alpha() int {\n\treturn 1\n")
	if err != nil {
		t.Fatal(err)
	}
	if result.Diagnostics == "" {
		t.Error("expected syntax diagnostics for unbalanced replacement")
	}
	if !strings.Contains(result.Diagnostics, "a.go") {
		t.Errorf("diagnostics should name the file: %q", result.Diagnostics)
	}
}

func TestPackAutoContext_DeclBlocksAndHydrateBounded(t *testing.T) {
	dir := t.TempDir()
	writeHydrateTestFile(t, dir, "a.go", "package sample\n\nfunc Alpha() string {\n\treturn Helper()\n}\n")
	writeHydrateTestFile(t, dir, "b.go", "package sample\n\nfunc Helper() string {\n\treturn \"helper\"\n}\n")

	out, err := PackAutoContext(dir, []string{"a.go::decl:Alpha", "b.go"}, nil, 400)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > 400 {
		t.Errorf("output exceeds maxBytes: %d > 400\n%s", len(out), out)
	}
	for _, want := range []string{"func Alpha() string {", "return Helper()", "pre-hydrated context"} {
		if !strings.Contains(out, want) {
			t.Errorf("packed context missing %q:\n%s", want, out)
		}
	}

	out, err = PackAutoContext(dir, []string{"a.go"}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pre-hydrated context") {
		t.Errorf("default-budget packed context missing hydrate section:\n%s", out)
	}
	if len(out) > 24*1024 {
		t.Errorf("output exceeds default budget: %d", len(out))
	}
}

func TestUnifiedDiffForChanges(t *testing.T) {
	if got := UnifiedDiffForChanges(nil); got != "" {
		t.Errorf("expected empty diff for nil changes, got %q", got)
	}
	got := UnifiedDiffForChanges([]FileChange{{
		RelPath: "a.go",
		Base:    []byte("package sample\n\nfunc Alpha() int {\n\treturn 1\n}\n"),
		After:   []byte("package sample\n\nfunc Alpha() int {\n\treturn 2\n}\n"),
	}})
	if !strings.Contains(got, "a.go") || !strings.Contains(got, "return 2") {
		t.Errorf("unexpected diff:\n%s", got)
	}
}

func TestDeleteDecl_RemovesDeclarationAndCollapsesBlankLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.go")
	writeHydrateTestFile(t, dir, "a.go", "package sample\n\nfunc Alpha() int {\n\treturn 1\n}\n\nfunc Keep() int {\n\treturn 2\n}\n")

	res, err := DeleteDecl(dir, "a.go", "Alpha")
	if err != nil {
		t.Fatalf("DeleteDecl: %v", err)
	}
	if !res.Deleted || res.OldStartLine != 3 || res.OldEndLine != 5 {
		t.Fatalf("unexpected DeleteDecl result: %+v", res)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "package sample\n\nfunc Keep() int {\n\treturn 2\n}\n"
	if string(data) != want {
		t.Errorf("got %q, want %q", string(data), want)
	}
}

func TestBatchEditDecls_AtomicRollbackAndMultiDecl(t *testing.T) {
	dir := t.TempDir()
	origA := "package sample\n\nfunc Alpha() int {\n\treturn 1\n}\n\nfunc Beta() int {\n\treturn 2\n}\n"
	origB := "package sample\n\nfunc Gamma() int {\n\treturn 3\n}\n"
	writeHydrateTestFile(t, dir, "a.go", origA)
	writeHydrateTestFile(t, dir, "b.go", origB)

	// Failure on second edit must restore first file cleanly.
	_, err := BatchEditDecls(dir, []DeclBatchEdit{
		{RelPath: "a.go", Symbol: "Alpha", Replacement: "func Alpha() int {\n\treturn 10\n}"},
		{RelPath: "b.go", Symbol: "DoesNotExist", Replacement: "func DoesNotExist() {}"},
	})
	if err == nil {
		t.Fatal("expected error for missing symbol in batch")
	}
	gotA, _ := os.ReadFile(filepath.Join(dir, "a.go"))
	if string(gotA) != origA {
		t.Fatalf("rollback failed: got %q, want %q", string(gotA), origA)
	}

	// Valid multi-decl + delete batch across two files.
	results, err := BatchEditDecls(dir, []DeclBatchEdit{
		{RelPath: "a.go", Symbol: "Alpha", Replacement: "func Alpha() int {\n\treturn 10\n\t// extra line\n}"},
		{RelPath: "a.go", Symbol: "Beta", Delete: true},
		{RelPath: "b.go", Symbol: "Gamma", Replacement: "func Gamma() int {\n\treturn 30\n}"},
	})
	if err != nil {
		t.Fatalf("BatchEditDecls: %v", err)
	}
	if len(results) != 3 || !results[1].Deleted {
		t.Fatalf("unexpected batch results: %+v", results)
	}
	decls, err := ListFileDecls(dir, "a.go")
	if err != nil {
		t.Fatalf("ListFileDecls: %v", err)
	}
	if len(decls) != 1 || decls[0].Symbol != "Alpha" {
		t.Fatalf("unexpected remaining decls: %+v", decls)
	}
}

func TestDeclInSession_EditsShadowWithoutTouchingLiveDisk(t *testing.T) {
	workDir := t.TempDir()
	shadowDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(workDir, "claimed"), 0o755)
	_ = os.MkdirAll(filepath.Join(workDir, "other"), 0o755)
	origClaimed := "package sample\n\nfunc One() int {\n\treturn 1\n}\n\nfunc Two() int {\n\treturn 2\n}\n"
	origUnclaimed := "package other\n\nfunc Keep() int {\n\treturn 7\n}\n"
	writeHydrateTestFile(t, workDir, "claimed/a.go", origClaimed)
	writeHydrateTestFile(t, shadowDir, "a.go", origClaimed)
	writeHydrateTestFile(t, workDir, "other/b.go", origUnclaimed)

	sess := &Session{
		absRoot:    workDir,
		backend:    BackendBwrapDirs,
		shadowDirs: []shadowDirSpec{{relDir: "claimed", shadowDir: shadowDir}},
	}

	// Read and list through session.
	span, err := ReadDeclInSession(sess, "claimed/a.go", "One")
	if err != nil || !strings.Contains(span.Text, "return 1") {
		t.Fatalf("ReadDeclInSession = (%+v, %v)", span, err)
	}
	decls, err := ListFileDeclsInSession(sess, "claimed/a.go")
	if err != nil || len(decls) != 2 {
		t.Fatalf("ListFileDeclsInSession = (%+v, %v)", decls, err)
	}

	// Single edit lands only in shadow.
	if _, err := EditDeclInSession(sess, "claimed/a.go", "One", "func One() int {\n\treturn 11\n}"); err != nil {
		t.Fatalf("EditDeclInSession: %v", err)
	}
	liveData, _ := os.ReadFile(filepath.Join(workDir, "claimed/a.go"))
	if string(liveData) != origClaimed {
		t.Fatalf("live claimed file was mutated: %q", string(liveData))
	}
	shadowData, _ := os.ReadFile(filepath.Join(shadowDir, "a.go"))
	if !strings.Contains(string(shadowData), "return 11") {
		t.Fatalf("shadow file missing edit: %q", string(shadowData))
	}

	// Batch edit + delete in shadow leaves live untouched.
	if _, err := BatchEditDeclsInSession(sess, []DeclBatchEdit{
		{RelPath: "claimed/a.go", Symbol: "One", Replacement: "func One() int {\n\treturn 111\n}"},
		{RelPath: "claimed/a.go", Symbol: "Two", Delete: true},
	}); err != nil {
		t.Fatalf("BatchEditDeclsInSession: %v", err)
	}
	afterDecls, err := ListFileDeclsInSession(sess, "claimed/a.go")
	if err != nil || len(afterDecls) != 1 || afterDecls[0].Symbol != "One" {
		t.Fatalf("ListFileDeclsInSession after batch = (%+v, %v)", afterDecls, err)
	}

	// Writes outside claimed shadowDirs are refused cleanly.
	if _, err := EditDeclInSession(sess, "other/b.go", "Keep", "func Keep() int {\n\treturn 9\n}"); err == nil {
		t.Fatal("expected unclaimed EditDeclInSession to fail")
	}
	if _, err := DeleteDeclInSession(sess, "other/b.go", "Keep"); err == nil {
		t.Fatal("expected unclaimed DeleteDeclInSession to fail")
	}
	if _, err := BatchEditDeclsInSession(sess, []DeclBatchEdit{{RelPath: "other/b.go", Symbol: "Keep", Delete: true}}); err == nil {
		t.Fatal("expected unclaimed BatchEditDeclsInSession to fail")
	}
}

func TestBatchEditDecls_ResolvesRenamedAndEarlierSymbols(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "order.go")
	initial := "package sample\nfunc First() {}\nfunc Last() {}\n"
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	results, err := BatchEditDecls(dir, []DeclBatchEdit{
		{RelPath: "order.go", Symbol: "Last", Replacement: "func Renamed() {\n println(1)\n}"},
		{RelPath: "order.go", Symbol: "First", Replacement: "func First() { println(2) }"},
		{RelPath: "order.go", Symbol: "Renamed", Delete: true},
	})
	if err != nil || len(results) != 3 || results[1].OldStartLine != 2 || results[2].OldEndLine != 5 {
		t.Fatalf("edits: %+v, error: %v", results, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "package sample\nfunc First() { println(2) }\n" {
		t.Fatalf("file: %q, error: %v", raw, err)
	}
}
