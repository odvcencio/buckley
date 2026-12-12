package graft

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/odvcencio/graft/pkg/repo"
)

func TestEntityResources_Discovery(t *testing.T) {
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatalf("Init: %v", err)
	}
	src := "package example\n\nfunc ExampleFunc() int { return 1 }\n\nfunc AnotherFunc() string { return \"x\" }\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := EntityResources(root, "main.go")
	if err != nil {
		t.Fatalf("EntityResources: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %v, want 2 resources", got)
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{"ExampleFunc", "AnotherFunc"} {
		if !strings.Contains(joined, want) {
			t.Errorf("resources %v missing %s", got, want)
		}
	}
	for _, r := range got {
		if !strings.HasPrefix(r, "main.go::decl:") {
			t.Errorf("resource %q does not start with main.go::decl:", r)
		}
	}
}

func TestEntityResources_InvalidPaths(t *testing.T) {
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "real.go"), []byte("package example\nfunc F() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real.go"), filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"", "../outside.go", "/abs/main.go", "link.go", "missing.go"} {
		if _, err := EntityResources(root, rel); err == nil {
			t.Errorf("EntityResources(%q) succeeded, want error", rel)
		}
	}
}
