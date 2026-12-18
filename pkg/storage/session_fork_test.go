package storage

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestForkSession_CopiesObservedPrefixAtomically(t *testing.T) {
	store := newLatestTestStore(t, "source")
	now := time.Now().UTC()
	messages := []*Message{
		{SessionID: "source", Role: "user", Content: "image", ContentJSON: `[{"type":"text","text":"image"}]`, Timestamp: now, Tokens: 3},
		{SessionID: "source", Role: "assistant", Content: "tool", ToolCalls: `[{"id":"1"}]`, Timestamp: now.Add(-time.Hour), Tokens: 5},
		{SessionID: "source", Role: "user", Content: "later append", Tokens: 7},
	}
	if err := store.SaveMessagesBatch(messages); err != nil {
		t.Fatal(err)
	}
	events := make(chan Event, 8)
	store.AddObserver(ObserverFunc(func(e Event) { events <- e }))
	target := &Session{ID: "fork", CreatedAt: now}
	if err := store.ForkSession(t.Context(), "source", 2, target); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		if e.Type != EventSessionCreated || e.SessionID != "fork" || e.Data.(Session).TotalTokens != 8 {
			t.Fatalf("unexpected notification %+v", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing fork notification")
	}
	rows, err := store.GetAllMessages("fork")
	if err != nil || len(rows) != 2 || rows[0].ID <= messages[2].ID || rows[0].ContentJSON != messages[0].ContentJSON || rows[1].ToolCalls != messages[1].ToolCalls {
		t.Fatalf("copied rows %+v, err %v", rows, err)
	}
	info, err := store.GetSession("fork")
	if err != nil || info.MessageCount != 2 || info.TotalTokens != 8 {
		t.Fatalf("session %+v, err %v", info, err)
	}
	stats, err := store.GetSessionStats("fork")
	if err != nil || stats.TotalTokens != 8 || stats.RoleCounts["assistant"] != 1 || !stats.FirstMessage.Equal(rows[1].Timestamp) || !stats.LastMessage.Equal(rows[0].Timestamp) {
		t.Fatalf("stats %+v, err %v", stats, err)
	}
}

func TestForkSession_RejectsInvalidSourceAndRollsBack(t *testing.T) {
	store := newLatestTestStore(t, "source")
	saveNumbered(t, store, "source", 1, 2, time.Now().UTC())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := store.ForkSession(ctx, "source", 2, &Session{ID: "cancelled"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled fork = %v", err)
	}
	for _, target := range []*Session{{ID: "owner", Principal: "someone"}, {ID: "workspace", ProjectPath: "other"}} {
		if err := store.ForkSession(t.Context(), "source", 2, target); err == nil {
			t.Fatalf("accepted %+v", target)
		}
	}
	if _, err := store.DB().Exec(`CREATE TRIGGER fail_copy BEFORE INSERT ON messages WHEN NEW.session_id='failed' AND NEW.content='msg-2' BEGIN SELECT RAISE(ABORT,'copy failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := store.ForkSession(t.Context(), "source", 2, &Session{ID: "failed"}); err == nil {
		t.Fatal("expected copy failure")
	}
	sessions, err := store.ListSessions(10)
	if err != nil || len(sessions) != 1 || sessions[0].ID != "source" {
		t.Fatalf("sessions %+v, err %v", sessions, err)
	}
}

func TestUpdateTodoStatus_ReturnsCompleteEvent(t *testing.T) {
	store := newLatestTestStore(t, "s")
	todo := Todo{SessionID: "s", Content: "test", ActiveForm: "testing", Status: "pending", CreatedAt: time.Now(), UpdatedAt: time.Now(), Metadata: `{"n":1}`}
	if err := store.CreateTodo(&todo); err != nil {
		t.Fatal(err)
	}
	events := make(chan Event, 2)
	store.AddObserver(ObserverFunc(func(e Event) { events <- e }))
	if err := store.UpdateTodoStatus(-1, "completed", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTodoStatus(todo.ID, "failed", "boom"); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		got := e.Data.(Todo)
		if e.Type != EventTodoUpdated || got.ID != todo.ID || got.Metadata != todo.Metadata || got.Content != todo.Content || got.ErrorMessage != "boom" || got.CompletedAt == nil {
			t.Fatalf("event %+v", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing todo event")
	}
}
