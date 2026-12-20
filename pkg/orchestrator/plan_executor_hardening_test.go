package orchestrator

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFilePlanStore_SavePlanAtomicAndComplete(t *testing.T) {
	dir := t.TempDir()
	store := NewFilePlanStore(dir)
	plan := &Plan{
		ID:          "plan-atomic",
		FeatureName: "Atomic save",
		Tasks:       []Task{{ID: "1", Title: "First", Status: TaskPending}},
	}
	if err := store.SavePlan(plan); err != nil {
		t.Fatalf("SavePlan: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "plan-atomic.json")); err != nil {
		t.Fatalf("missing json plan: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "plan-atomic.md")); err != nil {
		t.Fatalf("missing md plan: %v", err)
	}
	if matches, err := filepath.Glob(filepath.Join(dir, ".tmp-plan-*")); err != nil || len(matches) != 0 {
		t.Fatalf("temporary plan files leaked: %v (err=%v)", matches, err)
	}
}

func TestFilePlanStore_SavePlanRejectsTraversalIDs(t *testing.T) {
	store := NewFilePlanStore(t.TempDir())
	for _, id := range []string{"../escape", "a/b", "..", ".", "   ", `a\\b`, "bad\x00id"} {
		t.Run(id, func(t *testing.T) {
			if err := store.SavePlan(&Plan{ID: id}); err == nil {
				t.Fatalf("SavePlan(%q) unexpectedly succeeded", id)
			}
			if _, err := store.LoadPlan(id); err == nil {
				t.Fatalf("LoadPlan(%q) unexpectedly succeeded", id)
			}
		})
	}
	if _, err := store.LoadPlan(""); err == nil {
		t.Fatal("LoadPlan(\"\") unexpectedly succeeded")
	}
}
