package tool

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/odvcencio/graft/pkg/repo"

	"m31labs.dev/buckley/pkg/graft"
)

func TestRegistry_WithRunCoordination_ScopesEditClaims(t *testing.T) {
	root := t.TempDir()
	src := "package pair\n\nfunc Alpha() int {\n\treturn 10\n}\n\nfunc Beta() int {\n\treturn 20\n}\n"
	if err := os.WriteFile(filepath.Join(root, "pair.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Init(root); err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	registry.SetWorkDir(root)
	ctxA, closeA, err := registry.WithRunCoordination(context.Background(), "", "a", "g")
	if err != nil {
		t.Fatal(err)
	}
	defer closeA()
	ctxB, closeB, err := registry.WithRunCoordination(context.Background(), "", "b", "g")
	if err != nil {
		t.Fatal(err)
	}
	defer closeB()
	edit := func(ctx context.Context, old, new string) bool {
		t.Helper()
		res, err := registry.ExecuteWithContext(ctx, "edit_file", map[string]any{"path": "pair.go", "old_string": old, "new_string": new})
		if err != nil {
			t.Fatal(err)
		}
		return res != nil && res.Success
	}
	if !edit(ctxA, "return 10", "return 11") {
		t.Fatal("A edit of Alpha failed")
	}
	if edit(ctxB, "return 11", "return 12") {
		t.Fatal("B unexpectedly edited A's claimed entity")
	}
	if !edit(ctxB, "return 20", "return 21") {
		t.Fatal("B edit of Beta failed")
	}
	status, err := graft.WorkspaceStatus(root)
	if err != nil {
		t.Fatal(err)
	}
	owners := map[string]bool{}
	byEntity := map[string]string{}
	for _, c := range status.Claims {
		if c.EntityKey == "" {
			continue
		}
		owners[c.Agent] = true
		byEntity[c.EntityKey] = c.Agent
	}
	if len(owners) != 2 || len(byEntity) < 2 {
		t.Fatalf("claims=%+v owners=%v entities=%v", status.Claims, owners, byEntity)
	}
	seen := map[string]bool{}
	for _, agent := range byEntity {
		seen[agent] = true
	}
	if len(seen) != 2 {
		t.Fatalf("want 2 distinct entity owners, got %v (%+v)", seen, status.Claims)
	}
}
