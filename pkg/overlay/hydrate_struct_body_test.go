package overlay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHydrateContext_ImportedStructAndInterfaceBodies(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "pkg", "core")
	svcDir := filepath.Join(dir, "pkg", "svc")
	for _, path := range []string{coreDir, svcDir} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeHydrateTestFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.22\n")
	writeHydrateTestFile(t, coreDir, "types.go", "package core\n\ntype Config struct {\n\tName string\n\tEnabled bool\n}\n\ntype Handler interface {\n\tHandle() error\n}\n\ntype Unused struct {\n\tSecret string\n}\n")
	writeHydrateTestFile(t, svcDir, "use.go", "package svc\n\nimport \"example.com/demo/pkg/core\"\n\nfunc Consume(cfg core.Config, h core.Handler) {\n\t_ = cfg.Name\n\t_ = h.Handle()\n}\n")

	out, err := HydrateContext(dir, []string{"pkg/svc/use.go"}, nil, HydrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Imported local signatures:",
		"Config [L3-L6]",
		"    \tName string",
		"    \tEnabled bool",
		"Handler [L8-L10]",
		"    \tHandle() error",
		"Unused [L12-L14]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("hydrated context missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Secret string") {
		t.Errorf("unreferenced imported type should remain a one-line summary:\n%s", out)
	}
}

func TestHydrateContext_ImportedBodyTruncation(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "pkg", "core")
	svcDir := filepath.Join(dir, "pkg", "svc")
	for _, path := range []string{coreDir, svcDir} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeHydrateTestFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.22\n")
	writeHydrateTestFile(t, coreDir, "types.go", "package core\n\ntype Config struct {\n\tFirst string\n\tSecond string\n}\n")
	writeHydrateTestFile(t, svcDir, "use.go", "package svc\n\nimport \"example.com/demo/pkg/core\"\n\nfunc Consume(cfg core.Config) string { return cfg.First }\n")

	out, err := HydrateContext(dir, []string{"pkg/svc/use.go"}, nil, HydrateOptions{MaxImportedBodyLines: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "    // ...") {
		t.Errorf("truncated imported body should include an ellipsis marker:\n%s", out)
	}
}

func TestHydrateContext_ImportedBodyLineBudget(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "pkg", "core")
	svcDir := filepath.Join(dir, "pkg", "svc")
	for _, path := range []string{coreDir, svcDir} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeHydrateTestFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.22\n")
	var types, usage strings.Builder
	types.WriteString("package core\n\n")
	usage.WriteString("package svc\n\nimport \"example.com/demo/pkg/core\"\n\nfunc Consume() {\n")
	for i := 0; i < 25; i++ {
		name := string(rune('A' + i))
		var fields strings.Builder
		for j := 0; j < 8; j++ {
			fields.WriteString("\tField" + string(rune('A'+j)) + " string\n")
		}
		types.WriteString("type Type" + name + " struct {\n" + fields.String() + "}\n\n")
		usage.WriteString("var _ core.Type" + name + "\n")
	}
	usage.WriteString("}\n")
	writeHydrateTestFile(t, coreDir, "types.go", types.String())
	writeHydrateTestFile(t, svcDir, "use.go", usage.String())

	out, err := HydrateContext(dir, []string{"pkg/svc/use.go"}, nil, HydrateOptions{MaxImportedBodyLines: 100})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "    // ...") {
			count++
		}
	}
	if count != 120 {
		t.Errorf("emitted %d imported body lines; want exactly 120", count)
	}
}
