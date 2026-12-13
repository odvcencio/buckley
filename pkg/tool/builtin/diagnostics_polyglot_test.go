package builtin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPostEditDiagnostics_CompilesGoTestFiles(t *testing.T) {
	t.Setenv(postEditDiagnosticsEnv, "")

	moduleDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(moduleDir, "go.mod"), []byte("module example.com/test\n\ngo 1.26\n"), 0644); err != nil {
		t.Fatalf("creating module: %v", err)
	}
	if err := os.WriteFile(filepath.Join(moduleDir, "widget.go"), []byte("package app\n\nfunc Widget() string { return \"widget\" }\n"), 0644); err != nil {
		t.Fatalf("creating package source: %v", err)
	}

	testFile := filepath.Join(moduleDir, "widget_test.go")
	if err := os.WriteFile(testFile, []byte("package app\n\nimport \"testing\"\n\nfunc TestWidget(t *testing.T) {\n\tif undefinedWidget() == \"\" {\n\t\tt.Fatal(\"empty\")\n\t}\n}\n"), 0644); err != nil {
		t.Fatalf("creating broken test source: %v", err)
	}
	if got := postEditDiagnostics(context.Background(), testFile); got == "" {
		t.Fatal("postEditDiagnostics() = \"\", want diagnostics for broken widget_test.go")
	}

	if err := os.WriteFile(testFile, []byte("package app\n\nimport \"testing\"\n\nfunc TestWidget(t *testing.T) {\n\tif Widget() == \"\" {\n\t\tt.Fatal(\"empty\")\n\t}\n}\n"), 0644); err != nil {
		t.Fatalf("creating valid test source: %v", err)
	}
	if got := postEditDiagnostics(context.Background(), testFile); got != "" {
		t.Fatalf("postEditDiagnostics() = %q, want no diagnostics for valid widget_test.go", got)
	}
}

func TestPostEditDiagnostics_TreeSitterPolyglot(t *testing.T) {
	t.Setenv(postEditDiagnosticsEnv, "")

	dir := t.TempDir()

	broken := filepath.Join(dir, "broken.ts")
	if err := os.WriteFile(broken, []byte("export const broken: number = ;\nfunction oops( {\n"), 0644); err != nil {
		t.Fatalf("creating broken TypeScript source: %v", err)
	}
	if got := postEditDiagnostics(context.Background(), broken); got == "" {
		t.Fatal("postEditDiagnostics() = \"\", want syntax diagnostics for broken .ts file")
	}

	valid := filepath.Join(dir, "valid.ts")
	if err := os.WriteFile(valid, []byte("export const answer: number = 42;\n"), 0644); err != nil {
		t.Fatalf("creating valid TypeScript source: %v", err)
	}
	if got := postEditDiagnostics(context.Background(), valid); got != "" {
		t.Fatalf("postEditDiagnostics() = %q, want no diagnostics for valid .ts file", got)
	}

	binary := filepath.Join(dir, "binary.ts")
	if err := os.WriteFile(binary, []byte("export const broken = ;\x00\n"), 0644); err != nil {
		t.Fatalf("creating binary TypeScript source: %v", err)
	}
	if got := postEditDiagnostics(context.Background(), binary); got != "" {
		t.Fatalf("postEditDiagnostics() = %q, want no diagnostics for file with NUL bytes", got)
	}
}
