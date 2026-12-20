package agent

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

func TestInMemoryTaskHistoryMutationIsolation(t *testing.T) {
	ctx := context.Background()
	h := NewInMemoryTaskHistory()
	input := &TaskResult{
		TaskID: "task", Output: "searchable",
		Artifacts: []Artifact{{Path: "original"}},
		ToolCalls: []ToolCall{{Name: "original"}},
	}
	if err := h.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	input.Output = "changed"
	input.Artifacts[0].Path = "changed"
	input.ToolCalls[0].Name = "changed"

	check := func(label string, got *TaskResult) {
		t.Helper()
		if got.Output != "searchable" || got.Artifacts[0].Path != "original" || got.ToolCalls[0].Name != "original" {
			t.Errorf("%s returned aliased result: %+v", label, got)
		}
		got.Output = "changed"
		got.Artifacts[0].Path = "changed"
		got.ToolCalls[0].Name = "changed"
	}
	got, err := h.Get(ctx, "task")
	if err != nil { t.Fatal(err) }
	check("Get", got)
	list, err := h.List(ctx, TaskFilter{})
	if err != nil { t.Fatal(err) }
	check("List", list[0])
	search, err := h.Search(ctx, "searchable", 10)
	if err != nil { t.Fatal(err) }
	check("Search", search[0])
	stored, err := h.Get(ctx, "task")
	if err != nil { t.Fatal(err) }
	if stored.Output != "searchable" || stored.Artifacts[0].Path != "original" || stored.ToolCalls[0].Name != "original" {
		t.Fatalf("returned mutation changed stored value: %+v", stored)
	}
}

func TestInMemoryTaskHistoryConcurrentOperationsRace(t *testing.T) {
	ctx := context.Background()
	h := NewInMemoryTaskHistory()
	const workers, operations = 8, 200
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < operations; i++ {
				id := fmt.Sprintf("task-%d-%d", worker, i)
				if err := h.Save(ctx, &TaskResult{TaskID: id, Output: "searchable"}); err != nil { t.Error(err); return }
				if _, err := h.Get(ctx, id); err != nil { t.Error(err); return }
				if _, err := h.List(ctx, TaskFilter{}); err != nil { t.Error(err); return }
				if _, err := h.Search(ctx, "searchable", 5); err != nil { t.Error(err); return }
				if _, err := h.Stats(ctx); err != nil { t.Error(err); return }
			}
		}(worker)
	}
	wg.Wait()
}

func TestCloneTaskResultNil(t *testing.T) {
	if cloneTaskResult(nil) != nil { t.Fatal("expected nil clone") }
}

