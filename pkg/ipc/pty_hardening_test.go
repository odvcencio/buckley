package ipc

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nhooyr.io/websocket"
)

func TestBuildPTYCommandScrubsSecrets(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-secret-must-not-leak")
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("XDG_CONFIG_HOME", "/tmp/xdg-cfg")

	cmd := buildPTYCommand(httptest.NewRequest(http.MethodGet, "/ws/pty?cmd=echo+hi", nil))
	var hasPath, hasTerm, hasXDG bool
	for _, entry := range cmd.Env {
		if strings.HasPrefix(entry, "OPENAI_API_KEY=") {
			t.Fatalf("secret env var leaked into PTY child: %s", entry)
		}
		switch {
		case strings.HasPrefix(entry, "PATH="):
			hasPath = true
		case strings.HasPrefix(entry, "TERM="):
			hasTerm = true
		case strings.HasPrefix(entry, "XDG_CONFIG_HOME="):
			hasXDG = true
		}
	}
	if !hasPath || !hasTerm || !hasXDG {
		t.Fatalf("expected PATH/TERM/XDG_CONFIG_HOME preserved, got path=%v term=%v xdg=%v", hasPath, hasTerm, hasXDG)
	}
}

func TestReadPTYAuthTokenFrameLimit(t *testing.T) {
	var serverErr error
	done := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			serverErr = err
			close(done)
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		_, serverErr = (&Server{}).readPTYAuthToken(r.Context(), conn)
		close(done)
	}))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	conn, _, err := websocket.Dial(context.Background(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	for i := 0; i < maxPTYAuthFrames+2; i++ {
		if werr := conn.Write(context.Background(), websocket.MessageText, []byte(`{"type":"noise"}`)); werr != nil {
			break
		}
	}
	<-done
	if serverErr == nil || !strings.Contains(serverErr.Error(), "frame limit") {
		t.Fatalf("expected frame limit error, got %v", serverErr)
	}
}
