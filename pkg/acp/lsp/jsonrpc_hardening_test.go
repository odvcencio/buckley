package lsp

import (
	"bufio"
	"fmt"
	"strings"
	"testing"
)

func TestReadMessage_ContentLengthHeaderCaseInsensitive(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	input := fmt.Sprintf("cOnTeNt-LeNgTh: %d\r\n\r\n%s", len(body), body)

	msg, err := ReadMessage(bufio.NewReader(strings.NewReader(input)))
	if err != nil {
		t.Fatalf("ReadMessage() error = %v", err)
	}
	if msg.Method != "ping" {
		t.Fatalf("ReadMessage() method = %q, want ping", msg.Method)
	}
}

func TestReadMessage_DuplicateContentLengthHeader(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	tests := []struct {
		name    string
		headers string
	}{
		{name: "same value", headers: fmt.Sprintf("Content-Length: %d\r\nContent-Length: %d\r\n", len(body), len(body))},
		{name: "different value", headers: fmt.Sprintf("Content-Length: %d\r\nContent-Length: %d\r\n", len(body), len(body)+1)},
		{name: "mixed casing", headers: fmt.Sprintf("content-length: %d\r\nCONTENT-LENGTH: %d\r\n", len(body), len(body))},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := tt.headers + "\r\n" + body
			if _, err := ReadMessage(bufio.NewReader(strings.NewReader(input))); err == nil {
				t.Fatal("ReadMessage() error = nil, want duplicate Content-Length error")
			}
		})
	}
}
