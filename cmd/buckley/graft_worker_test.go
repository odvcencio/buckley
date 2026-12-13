package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/odvcencio/graft/pkg/repo"

	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func graftWorkerFixture(t *testing.T) (string, *graft.Worker, acpLoopLimits) {
	t.Helper()
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatalf("init graft repo: %v", err)
	}
	w, err := graft.BeginWorker(root, "r1", "group", nil)
	if err != nil {
		t.Fatalf("begin graft worker: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	limits := acpLoopLimits{
		ChildContract:   true,
		RunID:           "r1",
		ParentSessionID: "group",
		GraftAgentID:    w.ID(),
	}
	return root, w, limits
}

func TestConfigureGraftWorker_WrongGroupFails(t *testing.T) {
	root, _, limits := graftWorkerFixture(t)
	limits.ParentSessionID = "other-group"
	registry := tool.NewRegistry()
	defer registry.Close()
	if err := configureGraftWorker(registry, root, limits, []string{"graft_coord"}); err == nil {
		t.Fatalf("expected wrong group to fail")
	}
}

func TestConfigureGraftWorker_WrongRunIdentityFails(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*acpLoopLimits)
	}{
		{name: "wrong run id", mutate: func(l *acpLoopLimits) { l.RunID = "r2" }},
		{name: "wrong agent id", mutate: func(l *acpLoopLimits) { l.GraftAgentID = "bogus-agent" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, _, limits := graftWorkerFixture(t)
			tt.mutate(&limits)
			registry := tool.NewRegistry()
			defer registry.Close()
			if err := configureGraftWorker(registry, root, limits, []string{"graft_coord"}); err == nil {
				t.Fatalf("expected wrong run identity to fail")
			}
		})
	}
}

func TestConfigureGraftWorker_InvalidToolsFail(t *testing.T) {
	root, _, limits := graftWorkerFixture(t)
	registry := tool.NewRegistry()
	defer registry.Close()
	if err := configureGraftWorker(registry, root, limits, []string{"graft_coord", "bash"}); err == nil {
		t.Fatalf("expected invalid tool to fail")
	}
}

func TestConfigureGraftWorker_AllowsReadOnlyDiscoveryTools(t *testing.T) {
	root, _, limits := graftWorkerFixture(t)
	registry := tool.NewRegistry()
	defer registry.Close()
	if err := configureGraftWorker(registry, root, limits, []string{"graft_coord", "read_file", "search_text", "find_files", "list_directory", "code_outline", "find_symbol"}); err != nil {
		t.Fatalf("configure graft worker: %v", err)
	}
	root, _, limits = graftWorkerFixture(t)
	registry = tool.NewRegistry()
	defer registry.Close()
	if err := configureGraftWorker(registry, root, limits, []string{"graft_coord", "bash"}); err == nil {
		t.Fatalf("expected bash to fail")
	}
}

func TestConfigureGraftWorker_MissingGraftCoordFails(t *testing.T) {
	root, _, limits := graftWorkerFixture(t)
	registry := tool.NewRegistry()
	defer registry.Close()
	if err := configureGraftWorker(registry, root, limits, []string{"read_file"}); err == nil {
		t.Fatalf("expected missing graft_coord to fail")
	}
}

func TestConfigureGraftWorker_EditFileClaimsFile(t *testing.T) {
	root, _, limits := graftWorkerFixture(t)
	registry := tool.NewRegistry()
	defer registry.Close()
	registry.SetWorkDir(root)
	if err := configureGraftWorker(registry, root, limits, []string{"graft_coord", "edit_file"}); err != nil {
		t.Fatalf("configure graft worker: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.unknown"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	edit, ok := registry.Get("edit_file")
	if !ok {
		t.Fatal("missing edit_file")
	}
	result, err := edit.Execute(map[string]any{"path": "note.unknown", "old_string": "old", "new_string": "new"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success {
		t.Fatalf("edit_file failed: %+v", result)
	}
	st, err := graft.WorkspaceStatus(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Claims) != 1 || st.Claims[0].Level != "file" {
		t.Fatalf("claims = %+v, want one file claim", st.Claims)
	}
}

func TestConfigureGraftWorker_ExplicitGraftCoordWorksAndExecutesPeers(t *testing.T) {
	root, _, limits := graftWorkerFixture(t)
	registry := tool.NewRegistry()
	defer registry.Close()
	if err := configureGraftWorker(registry, root, limits, []string{"read_file", "graft_coord"}); err != nil {
		t.Fatalf("configure graft worker: %v", err)
	}
	coord, ok := registry.Get("graft_coord")
	if !ok {
		t.Fatalf("graft_coord tool not registered")
	}
	result, err := coord.Execute(map[string]any{"action": "peers"})
	if err != nil {
		t.Fatalf("execute graft_coord peers: %v", err)
	}
	if result == nil || !result.Success {
		t.Fatalf("graft_coord peers failed: %+v", result)
	}
	data := result.Data
	if data["self"] != "r1" {
		t.Fatalf("graft_coord peers self = %v, want r1", data["self"])
	}
	if _, ok := data["peers"]; !ok {
		t.Fatalf("graft_coord peers result missing peers key: %v", data)
	}
}

func TestConfigureGraftWorker_EditFileGuardScopesToOwnedEntity(t *testing.T) {
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatalf("init graft repo: %v", err)
	}
	source := "package pair\n\nfunc Alpha() string {\n\treturn \"alpha\"\n}\n\nfunc Beta() string {\n\treturn \"beta\"\n}\n"
	if err := os.WriteFile(filepath.Join(root, "pair.go"), []byte(source), 0o644); err != nil {
		t.Fatalf("write pair.go: %v", err)
	}
	resources, err := graft.EntityResources(root, "pair.go")
	if err != nil {
		t.Fatalf("EntityResources: %v", err)
	}
	var alphaKey string
	for _, key := range resources {
		if strings.Contains(key, "Alpha") {
			alphaKey = key
		}
	}
	if alphaKey == "" {
		t.Fatalf("no Alpha entity key in %v", resources)
	}
	parent, err := graft.BeginWorker(root, "r1", "group", []string{alphaKey})
	if err != nil {
		t.Fatalf("begin graft worker: %v", err)
	}
	t.Cleanup(func() { _ = parent.Close() })
	limits := acpLoopLimits{ChildContract: true, RunID: "r1", ParentSessionID: "group", GraftAgentID: parent.ID(), GraftResources: []string{alphaKey}}
	registry := tool.NewRegistry()
	defer registry.Close()
	registry.SetWorkDir(root)
	if err := configureGraftWorker(registry, root, limits, []string{"graft_coord", "edit_file"}); err != nil {
		t.Fatalf("configure graft worker: %v", err)
	}
	fetched, ok := registry.Get("edit_file")
	if !ok {
		t.Fatalf("edit_file tool not registered")
	}
	editTool, ok := fetched.(*builtin.EditFileTool)
	if !ok {
		t.Fatalf("edit_file tool = %T, want *builtin.EditFileTool", fetched)
	}
	if editTool.Guard == nil {
		t.Fatalf("edit_file guard not bound")
	}
	inScope, err := editTool.Execute(map[string]any{"path": "pair.go", "old_string": "return \"alpha\"", "new_string": "return \"alpha2\""})
	if err != nil {
		t.Fatalf("in-scope edit: %v", err)
	}
	if inScope == nil || !inScope.Success {
		t.Fatalf("in-scope edit failed: %+v", inScope)
	}
	outScope, err := editTool.Execute(map[string]any{"path": "pair.go", "old_string": "return \"beta\"", "new_string": "return \"beta2\""})
	if err != nil {
		t.Fatalf("out-of-scope edit: %v", err)
	}
	if outScope == nil || outScope.Success {
		t.Fatalf("out-of-scope edit expected unsuccessful result: %+v", outScope)
	}
	unchanged, err := os.ReadFile(filepath.Join(root, "pair.go"))
	if err != nil {
		t.Fatalf("read pair.go after out-of-scope edit: %v", err)
	}
	if !strings.Contains(string(unchanged), "return \"beta\"") || strings.Contains(string(unchanged), "beta2") {
		t.Fatalf("out-of-scope edit modified file: %s", unchanged)
	}
}
