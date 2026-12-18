package language

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestUTF16Position(t *testing.T) {
	for _, tc := range []struct {
		text   string
		offset int
		want   Position
	}{{"a😀b\nx", 5, Position{0, 3}}, {"a\nb", 3, Position{1, 1}}} {
		if p := UTF16Position(tc.text, tc.offset); p != tc.want {
			t.Fatalf("got %+v, want %+v", p, tc.want)
		}
	}
}

func TestClient_RequestsAndNotifications(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- serveFixture(server)
	}()
	c, err := New(ctx, client, client, "file:///root")
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := make(chan DiagnosticNotification, 1)
	c.SetDiagnosticHandler(func(d DiagnosticNotification) { diagnostics <- d })
	if err := c.DidOpen(ctx, "file:///x.go", "go", "package sample"); err != nil {
		t.Fatal(err)
	}
	got, err := c.Definition(ctx, "file:///x.go", Position{})
	if err != nil || len(got) != 1 || got[0].URI != "file:///x.go" {
		t.Fatalf("definition = %+v, %v", got, err)
	}
	select {
	case d := <-diagnostics:
		if d.URI != "file:///x.go" {
			t.Fatalf("unexpected diagnostic %+v", d)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func serveFixture(conn net.Conn) error {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	send := func(body string) error {
		_, err := fmt.Fprintf(conn, "Content-Length: %d\r\n\r\n%s", len(body), body)
		return err
	}
	for _, method := range []string{"initialize", "", "initialized", "textDocument/didOpen", "textDocument/definition", "shutdown", "exit"} {
		msg, err := readMessage(reader)
		if err != nil {
			return err
		}
		var req struct {
			JSONRPC string
			Method  string
			ID      json.RawMessage
			Result  json.RawMessage
		}
		if err := json.Unmarshal(msg, &req); err != nil || req.JSONRPC != "2.0" || req.Method != method {
			return fmt.Errorf("expected %q request, got %s, %v", method, msg, err)
		}
		switch method {
		case "initialize":
			err = send(`{"jsonrpc":"2.0","id":"register","method":"client/registerCapability","params":{}}`)
		case "":
			if string(req.ID) != `"register"` || string(req.Result) != "null" {
				return fmt.Errorf("wrong reply: %s", msg)
			}
			err = send(`{"jsonrpc":"2.0","id":1,"result":{}}`)
		case "textDocument/didOpen":
			err = send(`{"jsonrpc":"2.0","method":"textDocument/publishDiagnostics","params":{"uri":"file:///x.go","diagnostics":[]}}`)
		case "textDocument/definition":
			err = send(`{"jsonrpc":"2.0","id":2,"result":[{"uri":"file:///x.go","range":{"start":{"line":0,"character":0},"end":{"line":0,"character":1}}}]}`)
		case "shutdown":
			err = send(`{"jsonrpc":"2.0","id":3,"result":null}`)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func TestClient_CancellationInterruptsBlockedWrite(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := New(ctx, client, client, "file:///root"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestReadMessage_RejectsInvalidFrames(t *testing.T) {
	for _, body := range []string{
		"Content-Length: 999999999\r\n\r\n",
		"Content-Length: 2\r\nContent-Length: 2\r\n\r\n{}",
		strings.Repeat("x", 8192) + "\r\n\r\n",
		"Content-Length: 3\r\n\r\n{}",
	} {
		if _, err := readMessage(bufio.NewReader(strings.NewReader(body))); err == nil {
			t.Fatal("expected frame error")
		}
	}
}
