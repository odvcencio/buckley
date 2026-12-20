package terminal

import (
	"bytes"
	"strings"
	"testing"
)

func TestSanitizeTerminalText(t *testing.T) {
	input := "a\x1b[31mred\x1b[0m\x1b]0;title\x07b\x1b]x\x1b\\c\x1bd\x00\r\x7f\n\t!"
	want := "aredbcd\n\t!"
	if got := sanitizeTerminalText(input); got != want {
		t.Fatalf("sanitizeTerminalText() = %q, want %q", got, want)
	}
}

func TestWriterMethodsSanitizeUserText(t *testing.T) {
	SetNoColor(true)
	t.Cleanup(func() { SetNoColor(false) })
	var buf bytes.Buffer
	w := NewWithOutput(&buf)
	for _, write := range []func(string, ...interface{}){
		w.Println, w.Error, w.Warn, w.Success, w.Info,
	} {
		buf.Reset()
		write("safe\x1b[2J\x00text")
		got := buf.String()
		if strings.ContainsAny(got, "\x1b\x00") || !strings.Contains(got, "safetext") {
			t.Errorf("unsafe output: %q", got)
		}
	}
}

func TestSanitizeTerminalTextPreservesNewlineTab(t *testing.T) {
	if got := sanitizeTerminalText("a\n\tb\r\x01"); got != "a\n\tb" {
		t.Fatalf("got %q", got)
	}
}
