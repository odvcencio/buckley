package notify

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTelegramAdapter_FullChannelDoesNotBlockOrPanic(t *testing.T) {
	adapter, err := NewTelegramAdapter(TelegramConfig{BotToken: "tok", ChatID: "123"})
	if err != nil {
		t.Fatal(err)
	}
	adapter.client = &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})}
	for i := 0; i < cap(adapter.responses); i++ {
		adapter.responses <- &Response{EventID: "fill"}
	}
	adapter.handleCallback(&telegramCallbackQuery{ID: "q1", Data: "ev1:opt1"})
	if err := adapter.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestTelegramAdapter_RejectsOversizedGetUpdates(t *testing.T) {
	adapter, err := NewTelegramAdapter(TelegramConfig{BotToken: "tok", ChatID: "123"})
	if err != nil {
		t.Fatal(err)
	}
	adapter.client = &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(strings.Repeat("a", maxTelegramBodyBytes+10))),
		}, nil
	})}
	if _, err := adapter.getUpdates(0); err == nil {
		t.Fatal("expected oversized getUpdates error")
	}
}

func TestTelegramAdapter_PendingCleanupAndCap(t *testing.T) {
	adapter, err := NewTelegramAdapter(TelegramConfig{BotToken: "tok", ChatID: "123"})
	if err != nil {
		t.Fatal(err)
	}
	adapter.client = &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("failed"))}, nil
	})}
	event := &Event{ID: "failed", Type: EventQuestion, Options: []ResponseOption{{ID: "yes", Label: "Yes"}}}
	if err := adapter.Send(t.Context(), event); err == nil {
		t.Fatal("expected send error")
	}
	if _, exists := adapter.pending[event.ID]; exists {
		t.Fatal("pending event retained after send error")
	}

	adapter.mu.Lock()
	for i := 0; i < maxTelegramPending; i++ {
		id := fmt.Sprintf("event-%d", i)
		adapter.pending[id] = &Event{ID: id, Timestamp: time.Unix(int64(i), 0)}
	}
	adapter.mu.Unlock()
	newEvent := &Event{ID: "new", Type: EventQuestion, Options: []ResponseOption{{ID: "yes", Label: "Yes"}}}
	if err := adapter.Send(t.Context(), newEvent); err == nil {
		t.Fatal("expected send error")
	}
	if got := len(adapter.pending); got != maxTelegramPending-1 {
		t.Fatalf("expected pending cap enforcement plus failed-send cleanup: got %d entries", got)
	}
	if _, exists := adapter.pending["event-0"]; exists {
		t.Fatal("oldest pending event was not evicted")
	}
}

func TestSlackAdapter_CapsErrorBodyRead(t *testing.T) {
	adapter := &SlackAdapter{
		webhookURL: "https://example.invalid/hook",
		client: &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Body:       io.NopCloser(strings.NewReader(strings.Repeat("e", 128<<10))),
			}, nil
		})},
	}
	err := adapter.sendWebhook(map[string]any{"text": "hi"})
	if err == nil {
		t.Fatal("expected slack error")
	}
	if len(err.Error()) > (64<<10)+100 {
		t.Fatalf("expected error body to be capped, got len=%d", len(err.Error()))
	}
}
