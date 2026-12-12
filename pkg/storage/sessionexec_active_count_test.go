package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionExecActiveEffectPermitCount_IdleNoWriterRequired(t *testing.T) {
	dir := t.TempDir()
	store, err := New(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Hold BEGIN IMMEDIATE on a separate connection: any attempt to take
	// the session-exec write path would block/fail.
	conn, err := store.db.Conn(context.Background())
	if err != nil {
		t.Fatalf("acquire writer conn: %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("begin immediate: %v", err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	active, err := store.sessionExecActiveEffectPermitCount(ctx, "session-idle")
	if err != nil {
		t.Fatalf("idle count with writer holding BEGIN IMMEDIATE: %v", err)
	}
	if active != 0 {
		t.Fatalf("active = %d, want 0", active)
	}
}
