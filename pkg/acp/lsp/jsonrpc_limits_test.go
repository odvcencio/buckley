package lsp

import (
	"bufio"
	"fmt"
	"strings"
	"testing"
)

func TestReadMessage_HeaderLimits(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	valid := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	msg, err := ReadMessage(bufio.NewReader(strings.NewReader(valid)))
	if err != nil || msg.Method != "ping" {
		t.Fatalf("valid message failed: msg=%+v err=%v", msg, err)
	}

	oversized := "X-Big: " + strings.Repeat("a", MaxJSONRPCHeaderBytes+16)
	if _, err := ReadMessage(bufio.NewReader(strings.NewReader(oversized))); err == nil {
		t.Fatal("expected oversized header line error")
	}

	var many strings.Builder
	for i := 0; i < MaxJSONRPCHeaderCount+2; i++ {
		fmt.Fprintf(&many, "X-H%d: v\r\n", i)
	}
	many.WriteString("Content-Length: 0\r\n\r\n")
	if _, err := ReadMessage(bufio.NewReader(strings.NewReader(many.String()))); err == nil {
		t.Fatal("expected header count overflow error")
	}
}
