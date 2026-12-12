package tool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/graft"
)

func TestCoordination_TwoRegistriesBlockSameFile(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	first, second := NewRegistry(), NewRegistry()
	first.SetWorkDir(root)
	second.SetWorkDir(root)
	if err := first.StartCoordination(root, "run1", "group", "", nil, false); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	if err := second.StartCoordination(root, "run2", "group", "", nil, false); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	for _, r := range []*Registry{first, second} {
		if _, ok := r.Get("graft_coord"); ok {
			t.Fatal("graft_coord should be absent")
		}
	}
	st, err := graft.WorkspaceStatus(root)
	if err != nil || len(st.Agents) != 2 {
		t.Fatalf("status agents=%v err=%v", st, err)
	}
	firstTool, ok1 := first.Get("write_file")
	secondTool, ok2 := second.Get("write_file")
	if !ok1 || !ok2 {
		t.Fatalf("write_file missing: %v %v", ok1, ok2)
	}
	args := map[string]any{"path": "note", "content": "hi"}
	firstResult, err := firstTool.Execute(args)
	if err != nil {
		t.Fatalf("first execute: %v", err)
	}
	if firstResult == nil || !firstResult.Success {
		t.Fatalf("first execute: want success, got %+v", firstResult)
	}
	blockedResult, err := secondTool.Execute(args)
	if err != nil {
		t.Fatalf("second execute: want nil error for blocked result, got %v", err)
	}
	if blockedResult == nil || blockedResult.Success {
		t.Fatalf("second execute should be blocked, got %+v", blockedResult)
	}
	if !strings.Contains(strings.ToLower(blockedResult.Error), "claim") {
		t.Fatalf("second execute: want claim conflict in result error, got %q", blockedResult.Error)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	secondResult, err := secondTool.Execute(args)
	if err != nil {
		t.Fatalf("second execute after first close: %v", err)
	}
	if secondResult == nil || !secondResult.Success {
		t.Fatalf("second execute after first close: want success, got %+v", secondResult)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = graft.WorkspaceStatus(root)
	if err != nil || len(st.Agents) != 0 || len(st.Claims) != 0 {
		t.Fatalf("after close agents=%d claims=%d err=%v", len(st.Agents), len(st.Claims), err)
	}
}
