package tui

import (
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/fluffyui/backend/sim"
)

func TestLoadControllerSessions_PreviewDoesNotLeakIntoFullSession(t *testing.T) {
	cfg, store, workDir := newControllerSessionTestConfig(t)
	cfg.SessionID = "large"
	cfg.Config.Resources.SessionMemoryBytes = 64 << 20
	for _, id := range []string{"large", "inactive"} {
		createControllerTestSession(t, store, id, workDir, storage.SessionStatusActive, time.Now())
	}
	const total = 72
	big := strings.Repeat("x", 16*1024)
	for i := 0; i < total; i++ {
		msg := storage.Message{SessionID: "large", Role: "user", Content: big, Tokens: 100, Timestamp: time.Now()}
		if err := store.SaveMessage(&msg); err != nil {
			t.Fatal(err)
		}
	}
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.backend.Fini)
	sessions, current, err := loadControllerSessions(cfg, workDir, app)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, sess := range sessions {
			if sess.HookCloser != nil {
				_ = sess.HookCloser.Close()
			}
			_ = sess.ToolRegistry.Close()
		}
	})
	if app.Metrics().FullRedraws+app.Metrics().PartialRedraws == 0 {
		t.Fatal("no preview frame rendered")
	}
	selected := sessions[current]
	if selected.ID != "large" {
		t.Fatalf("selected = %q, want large", selected.ID)
	}
	if got := len(selected.Conversation.Messages); got != total {
		t.Fatalf("full session messages = %d, want %d (preview must not replace or truncate model history)", got, total)
	}
	for _, sess := range sessions {
		if sess.ID == "inactive" && (sess.runtimeLoader == nil || len(sess.Conversation.Messages) != 0) {
			t.Fatalf("inactive session must stay lazy: deferred=%v messages=%d", sess.deferredHistory, len(sess.Conversation.Messages))
		}
	}
}
