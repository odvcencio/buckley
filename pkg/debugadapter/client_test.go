package debugadapter

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestClientCorrelatesResponseAndDeliversEvent(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	c := NewClient(clientSide, clientSide, 1024, time.Second)
	defer clientSide.Close()
	defer serverSide.Close()
	go func() {
		r := bufio.NewReader(serverSide)
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(strings.TrimPrefix(line, "Content-Length:")), "%d", &n); err != nil {
			return
		}
		if _, err := r.ReadString('\n'); err != nil {
			return
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
		var req packet
		if err := json.Unmarshal(body, &req); err != nil {
			return
		}
		writePacket(serverSide, packet{Seq: 2, Type: "event", Event: "stopped", Body: map[string]interface{}{"reason": "breakpoint"}})
		writePacket(serverSide, packet{Seq: req.Seq + 10, Type: "response", RequestSeq: req.Seq, Success: true, Body: map[string]interface{}{"ok": true}})
	}()
	body, err := c.request(context.Background(), "threads", map[string]interface{}{})
	if err != nil || body["ok"] != true {
		t.Fatalf("request: body=%v err=%v", body, err)
	}
	select {
	case e := <-c.Events():
		if e.Event != "stopped" {
			t.Fatalf("event=%+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("stopped event not delivered")
	}
}

func TestClientRejectsOversizedFrame(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	c := NewClient(clientSide, clientSide, 4, time.Second)
	defer clientSide.Close()
	defer serverSide.Close()
	go io.WriteString(serverSide, "Content-Length: 5\r\n\r\n12345")
	select {
	case <-c.done:
	case <-time.After(time.Second):
		t.Fatal("reader did not reject oversized frame")
	}
	if _, err := c.request(context.Background(), "threads", nil); err == nil {
		t.Fatal("expected disconnected client error")
	}
}

func writePacket(w io.Writer, p packet) {
	b, _ := json.Marshal(p)
	fmt.Fprintf(w, "Content-Length: %d\r\n\r\n%s", len(b), b)
}
