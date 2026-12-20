package filewatch

import "testing"

func TestFileWatcher_HistoryCapacityStaysBounded(t *testing.T) {
	watcher := NewFileWatcher(3)
	for i := 0; i < 100; i++ {
		watcher.Notify(FileChange{Path: "file"})
	}
	if len(watcher.recentChanges) != 3 {
		t.Fatalf("expected 3 retained changes, got %d", len(watcher.recentChanges))
	}
	if cap(watcher.recentChanges) > watcher.maxHistory {
		t.Fatalf("history capacity %d exceeds max history %d", cap(watcher.recentChanges), watcher.maxHistory)
	}
}
