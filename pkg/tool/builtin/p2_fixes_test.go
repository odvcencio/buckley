package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubTodoStore struct {
	deleted bool
	items   []TodoItem
}

func (s *stubTodoStore) EnsureSession(string) error { return nil }
func (s *stubTodoStore) DeleteTodos(string) error {
	s.deleted = true
	s.items = nil
	return nil
}
func (s *stubTodoStore) CreateTodo(todo *TodoItem) error {
	s.items = append(s.items, *todo)
	return nil
}
func (s *stubTodoStore) GetTodos(string) ([]TodoItem, error)         { return s.items, nil }
func (s *stubTodoStore) UpdateTodoStatus(int64, string, string) error { return nil }
func (s *stubTodoStore) GetActiveTodo(string) (*TodoItem, error)      { return nil, nil }
func (s *stubTodoStore) CreateCheckpoint(*TodoCheckpointData) error   { return nil }
func (s *stubTodoStore) GetLatestCheckpoint(string) (*TodoCheckpointData, error) {
	return nil, nil
}

func TestTodoHandleCreate_InvalidPayloadPreservesExisting(t *testing.T) {
	store := &stubTodoStore{
		items: []TodoItem{{Content: "keep me", Status: "pending"}},
	}
	tool := &TodoTool{Store: store}

	res, err := tool.handleCreate("sess-1", map[string]any{"todos": "not-an-array"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Success {
		t.Fatal("expected failure for invalid todos payload")
	}
	if store.deleted || len(store.items) != 1 || store.items[0].Content != "keep me" {
		t.Fatalf("existing todos were cleared on invalid payload: deleted=%v items=%+v", store.deleted, store.items)
	}

	res, err = tool.handleCreate("sess-1", map[string]any{})
	if err != nil || res.Success {
		t.Fatalf("missing todos should fail cleanly: res=%+v err=%v", res, err)
	}
	if store.deleted || len(store.items) != 1 {
		t.Fatalf("existing todos were cleared on missing todos: deleted=%v items=%+v", store.deleted, store.items)
	}
}

func TestReadValidatedEnrichFiles_RangeBeyondEOF(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(path, []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := readValidatedEnrichFiles(dir, []string{"sample.txt:10-20"}, 4096)
	if err != nil {
		t.Fatalf("readValidatedEnrichFiles: %v", err)
	}
	if !strings.Contains(out, "beyond EOF") {
		t.Fatalf("expected beyond EOF notice, got:\n%s", out)
	}
	if strings.Contains(out, "line2") {
		t.Fatalf("must not clamp beyond-EOF range to last line, got:\n%s", out)
	}
}
