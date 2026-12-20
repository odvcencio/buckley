package model

import (
	"context"
	"strings"
	"testing"
)

func TestParseGoogleSSEStream_DoneWithoutEventsErrors(t *testing.T) {
	ch := make(chan StreamChunk, 4)
	err := parseGoogleSSEStream(context.Background(), strings.NewReader("data: [DONE]\n\n"), "gemini-test", ch)
	if err == nil {
		t.Fatal("expected error for [DONE] with zero events, got nil")
	}
	if !strings.Contains(err.Error(), "empty SSE stream") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestParseGoogleSSEStream_ValidChunkThenDoneSucceeds(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}]}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	ch := make(chan StreamChunk, 4)
	err := parseGoogleSSEStream(context.Background(), strings.NewReader(stream), "gemini-test", ch)
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	close(ch)
	var chunks []StreamChunk
	for c := range ch {
		chunks = append(chunks, c)
	}
	if len(chunks) != 1 || chunks[0].Choices[0].Delta.Content != "hi" {
		t.Fatalf("unexpected chunks: %+v", chunks)
	}
}
