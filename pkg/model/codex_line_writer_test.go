package model

import (
	"testing"
)

func TestCodexLineWriter_CallbackRetainsSlicesWhileInputOverwritten(t *testing.T) {
	var lines [][]byte
	w := &codexLineWriter{onLine: func(line []byte) { lines = append(lines, line) }}

	input := []byte("hello\r\n\xe2\x82")
	if _, err := w.Write(input); err != nil {
		t.Fatal(err)
	}
	for i := range input {
		input[i] = 'X'
	}
	// Split UTF-8 rune (\xe2\x82\xac = €) across writes and a split line.
	if _, err := w.Write([]byte("\xac world\npartial")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(" line\nlast")); err != nil {
		t.Fatal(err)
	}
	w.Flush()

	want := []string{"hello\r", "\u20ac world", "partial line", "last"}
	if len(lines) != len(want) {
		t.Fatalf("got %d lines %q, want %d", len(lines), lines, len(want))
	}
	for i, line := range lines {
		if string(line) != want[i] {
			t.Errorf("line %d = %q, want %q", i, line, want[i])
		}
	}
	// Ownership: later writes must not mutate earlier retained slices.
	if _, err := w.Write([]byte("another\n")); err != nil {
		t.Fatal(err)
	}
	for i, line := range lines[:len(want)] {
		if string(line) != want[i] {
			t.Errorf("after later write line %d = %q, want %q", i, line, want[i])
		}
	}

}
