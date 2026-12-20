package servo

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/browser"
	browserdpb "m31labs.dev/buckley/pkg/browser/adapters/servo/proto"
)

func TestNewSessionProcessSurvivesCreationContextCancellation(t *testing.T) {
	socketDir := t.TempDir()
	sessionID := "lifecycle"
	socketPath, err := resolveSocketPath(socketDir, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	browserdPath := filepath.Join(socketDir, "browserd")
	if err := os.WriteFile(browserdPath, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	serverErr := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		env, err := readEnvelope(conn)
		if err != nil {
			serverErr <- err
			return
		}
		req := env.GetRequest()
		if req == nil {
			serverErr <- fmt.Errorf("expected create-session request")
			return
		}
		serverErr <- writeEnvelope(conn, &browserdpb.Envelope{
			Message: &browserdpb.Envelope_Response{Response: &browserdpb.Response{RequestId: req.GetRequestId()}},
		})
	}()

	runtime, err := NewRuntime(Config{BrowserdPath: browserdPath, SocketDir: socketDir})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	session, err := runtime.NewSession(ctx, browser.SessionConfig{SessionID: sessionID})
	if err != nil {
		select {
		case serverErr := <-serverErr:
			if serverErr != nil {
				t.Fatalf("fake browserd: %v", serverErr)
			}
		default:
		}
		t.Fatalf("NewSession: %v", err)
	}
	defer session.Close()

	cancel()
	select {
	case <-session.(*Session).waitDone:
		t.Fatal("browserd process exited when creation context was canceled")
	case <-time.After(100 * time.Millisecond):
	}
}

var _ browser.BrowserSession = (*Session)(nil)
