package debugadapter

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadAddress_OnlyLocalDelve(t *testing.T) {
	for _, pair := range []struct{ line, want string }{
		{"DAP server listening at: 127.0.0.1:37331", "127.0.0.1:37331"},
		{"DAP server listening at: 0.0.0.0:37331", ""},
		{"DAP server listening at: example.com:37331", ""},
		{"DAP server listening at: 127.0.0.1:0", ""},
		{"127.0.0.1:37331", ""},
	} {
		address, err := readAddress(bufio.NewReader(strings.NewReader(pair.line + "\n")))
		if address != pair.want || (err != nil) != (pair.want == "") {
			t.Fatalf("readAddress(%q) = %q, %v", pair.line, address, err)
		}
	}
}

func TestSession_RejectsEscapingSymlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Workspace: root, Package: "alias", DelvePath: "no-adapter"}
	if _, err := Start(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "outside workspace") {
		t.Fatalf("launch returned %v", err)
	}
	s := &Session{Config: cfg}
	if r, err := s.SetBreakpoints(t.Context(), "alias/main.go", []int{1}); err == nil || !strings.Contains(err.Error(), "outside workspace") {
		t.Fatalf("breakpoint returned %v, %v", r, err)
	}
}

func TestClient_BlockedRequestDeadline(t *testing.T) {
	local, remote := net.Pipe()
	defer remote.Close()
	c := NewClient(local, local, 1024, 100*time.Millisecond)
	defer c.close()
	if _, err := c.request(context.Background(), "threads", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked request = %v", err)
	}
}

func TestClient_TerminatedEventSurvivesFullQueue(t *testing.T) {
	local, remote := net.Pipe()
	defer remote.Close()
	c := NewClient(local, local, 1024, time.Second)
	defer c.close()
	go func() {
		for i := 0; i < cap(c.events); i++ {
			writePacket(remote, packet{Type: "event", Event: "output"})
		}
		writePacket(remote, packet{Type: "event", Event: "terminated"})
		remote.Close()
	}()
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		t.Fatal("reader blocked")
	}
	for e := range c.Events() {
		if e.Event == "terminated" {
			return
		}
	}
	t.Fatal("termination event dropped")
}
