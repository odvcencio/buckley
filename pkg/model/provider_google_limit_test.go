package model

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestParseGoogleSSEStream_EnforcesStreamByteCap(t *testing.T) {
	huge := strings.Repeat(": keep-alive\n", (MaxProviderStreamBytes/10)+100)
	ch := make(chan StreamChunk, 4)
	err := parseGoogleSSEStream(context.Background(), strings.NewReader(huge), "gemini-2.5-pro", ch)
	if !errors.Is(err, ErrProviderStreamTooLarge) && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected ErrProviderStreamTooLarge, got %v", err)
	}
}
