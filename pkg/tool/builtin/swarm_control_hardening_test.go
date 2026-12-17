package builtin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSwarmControlHTTPServerLimits(t *testing.T) {
	c := &swarmController{controlDir: t.TempDir()}
	if err := c.startSocketServer(); err != nil {
		t.Fatal(err)
	}
	defer c.close()

	srv := c.httpServer
	if srv.ReadHeaderTimeout != 5*time.Second || srv.ReadTimeout != 15*time.Second || srv.IdleTimeout != 60*time.Second || srv.MaxHeaderBytes != 1<<20 {
		t.Fatalf("unexpected server limits: header=%v read=%v idle=%v max_header=%d", srv.ReadHeaderTimeout, srv.ReadTimeout, srv.IdleTimeout, srv.MaxHeaderBytes)
	}
	if srv.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout must remain unset, got %v", srv.WriteTimeout)
	}
}

func TestTailSwarmEventsBoundedChunksPreserveLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	const perEvent = 256
	eventCount := int(maxSwarmEventTailBytes/int64(perEvent)) + 2500
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for i := 0; i < eventCount; i++ {
		ev := swarmControlEvent{Type: fmt.Sprintf("event-%d", i), Message: strings.Repeat("x", perEvent-40)}
		if err := enc.Encode(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	var got int
	var offset int64
	for {
		events, next, err := TailSwarmEvents(path, offset)
		if err != nil {
			t.Fatal(err)
		}
		if next == offset {
			break
		}
		for _, ev := range events {
			want := fmt.Sprintf("event-%d", got)
			if ev.Type != want {
				t.Fatalf("event %d: got %q want %q", got, ev.Type, want)
			}
			got++
		}
		if next-offset > maxSwarmEventTailBytes {
			t.Fatalf("read exceeded limit: %d", next-offset)
		}
		offset = next
	}
	if got != eventCount {
		t.Fatalf("read %d of %d events", got, eventCount)
	}
}
func TestTailSwarmEventsBoundRespectsLastCompleteLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	valid := `{"type":"complete"}` + "\n"
	if err := os.WriteFile(path, []byte(valid+strings.Repeat("x", int(maxSwarmEventTailBytes))), 0o600); err != nil {
		t.Fatal(err)
	}
	events, offset, err := TailSwarmEvents(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Type != "complete" || offset != int64(len(valid)) {
		t.Fatalf("unexpected tail result: events=%v offset=%d", events, offset)
	}
}

