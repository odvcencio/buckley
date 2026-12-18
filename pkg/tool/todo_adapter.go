package tool

import (
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

// TodoStoreAdapter exposes session storage to the todo tool. The records share
// their field layout, so pointer conversions preserve generated IDs on writes.
type TodoStoreAdapter struct {
	*storage.Store
}

func (a TodoStoreAdapter) CreateTodo(todo *builtin.TodoItem) error {
	return a.Store.CreateTodo((*storage.Todo)(todo))
}

func (a TodoStoreAdapter) GetTodos(sessionID string) ([]builtin.TodoItem, error) {
	rows, err := a.Store.GetTodos(sessionID)
	if err != nil {
		return nil, err
	}
	items := make([]builtin.TodoItem, len(rows))
	for i := range rows {
		items[i] = builtin.TodoItem(rows[i])
	}
	return items, nil
}

func (a TodoStoreAdapter) GetActiveTodo(sessionID string) (*builtin.TodoItem, error) {
	row, err := a.Store.GetActiveTodo(sessionID)
	return (*builtin.TodoItem)(row), err
}

func (a TodoStoreAdapter) CreateCheckpoint(checkpoint *builtin.TodoCheckpointData) error {
	return a.Store.CreateCheckpoint((*storage.TodoCheckpoint)(checkpoint))
}

func (a TodoStoreAdapter) GetLatestCheckpoint(sessionID string) (*builtin.TodoCheckpointData, error) {
	row, err := a.Store.GetLatestCheckpoint(sessionID)
	return (*builtin.TodoCheckpointData)(row), err
}
