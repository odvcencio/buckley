package external

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/telemetry"
)

func newNonReadingHook(t *testing.T) *HookProcess {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hook")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nsleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	p := NewHookProcess("blocked", path, "", nil)
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func TestHookProcess_BackpressureAndClose(t *testing.T) {
	p := newNonReadingHook(t)
	event := telemetry.Event{Type: telemetry.EventToolCompleted, SessionID: strings.Repeat("x", 1024)}
	deadline := time.Now().Add(5 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		err = p.SendEvent(event)
		if err != nil {
			break
		}
	}
	if err == nil || !strings.Contains(err.Error(), "queue full") {
		t.Fatalf("expected bounded queue backpressure, got %v", err)
	}

	start := time.Now()
	_, err = p.RequestVeto(context.Background(), "tool", nil, 100*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected RequestVeto timeout while writer is blocked, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("RequestVeto took too long: %s", time.Since(start))
	}

	closed := make(chan error, 1)
	go func() { closed <- p.Close() }()
	select {
	case err := <-closed:
		if err != nil { t.Fatal(err) }
	case <-time.After(4 * time.Second):
		t.Fatal("Close did not finish promptly with a blocked stdin writer")
	}
}

func TestHookProcess_RequestVeto_TimeoutWhileWriteQueued(t *testing.T) {
	p := newNonReadingHook(t)
	event := telemetry.Event{Type: telemetry.EventToolCompleted, SessionID: strings.Repeat("x", 1024)}
	for i := 0; i < 10000; i++ {
		if err := p.SendEvent(event); err != nil {
			break
		}
	}
	start := time.Now()
	_, err := p.RequestVeto(context.Background(), "tool", nil, 100*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout while queued, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("RequestVeto took too long: %s", time.Since(start))
	}
}
