package tool

import (
	"path/filepath"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestTodoStoreAdapter_ItemsAndCheckpoints(t *testing.T) {
	store, err := storage.New(filepath.Join(t.TempDir(), "todos.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var todos builtin.TodoStore = TodoStoreAdapter{Store: store}
	if err := todos.EnsureSession("session"); err != nil {
		t.Fatal(err)
	}
	if first, err := todos.GetLatestCheckpoint("session"); err != nil || first != nil {
		t.Fatalf("empty checkpoint = %+v, %v", first, err)
	}
	now := time.Now().UTC()
	item := builtin.TodoItem{SessionID: "session", Content: "work", ActiveForm: "working", Status: "in_progress", CreatedAt: now, UpdatedAt: now}
	if err := todos.CreateTodo(&item); err != nil || item.ID == 0 {
		t.Fatalf("created item = %+v, %v", item, err)
	}
	active, err := todos.GetActiveTodo("session")
	if err != nil || active == nil || active.ID != item.ID || active.CompletedAt != nil {
		t.Fatalf("active item = %+v, %v", active, err)
	}
	if err := todos.UpdateTodoStatus(item.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	rows, err := todos.GetTodos("session")
	if err != nil || len(rows) != 1 || rows[0].CompletedAt == nil || rows[0].Content != item.Content {
		t.Fatalf("completed items = %+v, %v", rows, err)
	}
	cp := builtin.TodoCheckpointData{SessionID: "session", CheckpointType: "manual", TodoCount: 1, CompletedCount: 1, CreatedAt: now}
	if err := todos.CreateCheckpoint(&cp); err != nil || cp.ID == 0 {
		t.Fatalf("created checkpoint = %+v, %v", cp, err)
	}
	last, err := todos.GetLatestCheckpoint("session")
	if err != nil || last == nil || last.ID != cp.ID || last.CompletedCount != 1 || !last.CreatedAt.Equal(now) {
		t.Fatalf("saved checkpoint = %+v, %v", last, err)
	}
}
