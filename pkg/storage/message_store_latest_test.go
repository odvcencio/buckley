package storage

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func newLatestTestStore(t *testing.T, sessionID string) *Store {
	t.Helper()
	store, err := New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("init store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now()
	session := &Session{ID: sessionID, CreatedAt: now, LastActive: now, Status: SessionStatusActive}
	if err := store.CreateSession(session); err != nil {
		t.Fatalf("create session: %v", err)
	}
	return store
}

func saveNumbered(t *testing.T, store *Store, sessionID string, from, to int, ts time.Time) []Message {
	t.Helper()
	out := make([]Message, 0, to-from+1)
	for i := from; i <= to; i++ {
		msg := &Message{SessionID: sessionID, Role: "user", Content: fmt.Sprintf("msg-%d", i), Timestamp: ts, Tokens: 1}
		if err := store.SaveMessage(msg); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
		out = append(out, *msg)
	}
	return out
}

func TestGetLatestMessages_EqualTimestampsChronological(t *testing.T) {
	store := newLatestTestStore(t, "s-equal")
	ts := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	saved := saveNumbered(t, store, "s-equal", 1, 5, ts)
	got, err := store.GetLatestMessages("s-equal", 3)
	if err != nil {
		t.Fatalf("get latest: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len=%d want 3", len(got))
	}
	for i, want := range saved[2:] {
		if got[i].ID != want.ID || got[i].Content != want.Content {
			t.Fatalf("[%d]=%+v want %+v", i, got[i], want)
		}
	}
}

func TestGetLatestMessages_151RowsReturnsLast50(t *testing.T) {
	store := newLatestTestStore(t, "s-151")
	ts := time.Now()
	saved := saveNumbered(t, store, "s-151", 1, 151, ts)
	got, err := store.GetLatestMessages("s-151", 50)
	if err != nil {
		t.Fatalf("get latest: %v", err)
	}
	if len(got) != 50 {
		t.Fatalf("len=%d want 50", len(got))
	}
	for i, want := range saved[101:] {
		if got[i].ID != want.ID || got[i].Content != want.Content {
			t.Fatalf("[%d]=%+v want %+v", i, got[i], want)
		}
	}
	forward, err := store.GetMessages("s-151", 50, 0)
	if err != nil {
		t.Fatalf("get messages: %v", err)
	}
	if len(forward) != 50 || forward[0].ID != saved[0].ID || forward[0].Content != "msg-1" {
		t.Fatalf("forward pagination should remain oldest-first, got %+v", forward[:1])
	}
}

func TestGetLatestMessages_GapsAndAppends(t *testing.T) {
	store := newLatestTestStore(t, "s-gap")
	ts := time.Now()
	saved := saveNumbered(t, store, "s-gap", 1, 10, ts)
	if _, err := store.db.Exec("DELETE FROM messages WHERE id = ?", saved[7].ID); err != nil {
		t.Fatalf("delete gap row: %v", err)
	}
	appended := saveNumbered(t, store, "s-gap", 11, 13, ts)
	want := append([]Message{saved[5], saved[6], saved[8], saved[9]}, appended...)
	got, err := store.GetLatestMessages("s-gap", 7)
	if err != nil {
		t.Fatalf("get latest: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("len=%d want %d got %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].ID != want[i].ID {
			t.Fatalf("[%d] id=%d want %d", i, got[i].ID, want[i].ID)
		}
	}
	more := saveNumbered(t, store, "s-gap", 14, 14, ts)
	got, err = store.GetLatestMessages("s-gap", 1)
	if err != nil || len(got) != 1 || got[0].ID != more[0].ID {
		t.Fatalf("after append got %+v err=%v want id %d", got, err, more[0].ID)
	}
}

func TestGetLatestMessages_NonPositiveLimit(t *testing.T) {
	store := newLatestTestStore(t, "s-limit")
	for _, limit := range []int{0, -1, -100} {
		if _, err := store.GetLatestMessages("s-limit", limit); err == nil {
			t.Fatalf("limit %d: expected error", limit)
		}
	}
}

func TestGetLatestMessages_LimitExceedsRows(t *testing.T) {
	store := newLatestTestStore(t, "s-few")
	saved := saveNumbered(t, store, "s-few", 1, 2, time.Now())
	got, err := store.GetLatestMessages("s-few", 50)
	if err != nil {
		t.Fatalf("get latest: %v", err)
	}
	if len(got) != 2 || got[0].ID != saved[0].ID || got[1].ID != saved[1].ID {
		t.Fatalf("got %+v want %+v", got, saved)
	}
}
