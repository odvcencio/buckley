package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadLogTailBoundsLargeSingleLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", maxReadLogTailBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}

	lines, err := readLogTail(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1", len(lines))
	}
	if len(lines[0]) > maxReadLogTailBytes {
		t.Fatalf("tail is %d bytes, exceeds limit %d", len(lines[0]), maxReadLogTailBytes)
	}
}

func TestReadLogTailReturnsExactSmallTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "small.log")
	if err := os.WriteFile(path, []byte("first\nsecond\nthird\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	lines, err := readLogTail(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"second", "third"}
	if len(lines) != len(want) {
		t.Fatalf("got %q, want %q", lines, want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("got %q, want %q", lines, want)
		}
	}
}
