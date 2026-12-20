package policy

import "testing"

func TestMatchesException_RejectsShellChaining(t *testing.T) {
	excs := []Exception{{Command: "go test *"}}
	for _, cmd := range []string{
		"go test ./...; touch /tmp/pwn",
		"go test ./... && id",
		"go test ./... || id",
		"go test ./... | cat",
		"go test $(whoami)",
		"go test `id`",
		"go test ./... > /tmp/out",
		"go test ./...\nid",
	} {
		call := ToolCall{Input: map[string]any{"command": cmd}}
		if matchesException(call, excs) {
			t.Fatalf("command %q must not match %q exception", cmd, excs[0].Command)
		}
	}
	for _, cmd := range []string{
		"go test ./...",
		"go test -run 'a|b' ./pkg/...",
	} {
		call := ToolCall{Input: map[string]any{"command": cmd}}
		if !matchesException(call, excs) {
			t.Fatalf("command %q should still match %q exception", cmd, excs[0].Command)
		}
	}
}
