package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestWorkingSetReadCostSQL_OctetLengthParity(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "cost.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.CreateSession(&Session{ID: "owned", Status: SessionStatusActive, CreatedAt: time.Now(), LastActive: time.Now()}); err != nil {
		t.Fatal(err)
	}
	msgs := []*Message{
		{SessionID: "owned", Role: "user", Content: "héllo → 日本語 ✓", Timestamp: time.Now()},
		{SessionID: "owned", Role: "assistant", Content: "日本語", ContentJSON: `{"k":"✓"}`, ToolCalls: "[]", Reasoning: "réason", ReasoningDetails: "détail", ToolCallID: "call-✓", Name: "ñame", Timestamp: time.Now()},
		{SessionID: "owned", Role: "assistant", Content: "plain", Timestamp: time.Now()},
	}
	for _, m := range msgs {
		if err := store.SaveMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	wantByID := map[int64]int{
		msgs[0].ID: msgs[0].WorkingSetReadBytes(),
		msgs[1].ID: msgs[1].WorkingSetReadBytes(),
		msgs[2].ID: msgs[2].WorkingSetReadBytes(),
	}
	for id, want := range wantByID {
		var got int
		if err := store.DB().QueryRow(`SELECT `+workingSetReadCostSQL+` FROM messages WHERE id=?`, id).Scan(&got); err != nil {
			t.Fatalf("id %d: %v", id, err)
		}
		if got != want {
			t.Fatalf("id %d: SQL cost %d, want %d", id, got, want)
		}
	}
	// Optional fields stored as NULL must not change admission.
	rows, err := store.GetWorkingSetMessages(context.Background(), "owned", []int64{msgs[2].ID, msgs[0].ID}, wantByID[msgs[2].ID]+wantByID[msgs[0].ID])
	if err != nil || len(rows) != 2 {
		t.Fatalf("null-field row not admitted: rows=%v err=%v", rows, err)
	}
}
