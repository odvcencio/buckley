package builtin

import (
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/overlay"
)

func TestBuildResumedPartialBlock_SummaryAndBound(t *testing.T) {
	if got := buildResumedPartialBlock(nil); got != "" {
		t.Fatalf("expected empty block for nil changes, got %q", got)
	}
	changes := []overlay.FileChange{
		{RelPath: "pkg/a.go", After: []byte("package a\nfunc A() {}\n")},
		{RelPath: "pkg/b.go", Base: []byte("old\n"), After: []byte("new1\nnew2\n")},
		{RelPath: "pkg/c.go", Base: []byte("gone\n"), Deleted: true},
	}
	block := buildResumedPartialBlock(changes)
	for _, want := range []string{
		"## Resumed Partial Overlay",
		"`pkg/a.go` (created, +2 lines",
		"`pkg/b.go` (modified, +2/-1 lines",
		"`pkg/c.go` (deleted, -1 lines)",
		"func A() {}",
		"new1\nnew2",
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("block missing %q:\n%s", want, block)
		}
	}

	// Verify 4 KiB preview cap keeps block bounded even on large partial files.
	huge := []overlay.FileChange{
		{RelPath: "pkg/huge.go", After: []byte(strings.Repeat("x", 20000))},
	}
	bounded := buildResumedPartialBlock(huge)
	if len(bounded) > maxResumedPartialPreviewBytes+1024 {
		t.Fatalf("expected bounded preview block, got %d bytes", len(bounded))
	}
}

func TestPersistPartialOverlay_RoundTripToResumedBlock(t *testing.T) {
	dir := t.TempDir()
	partials := []overlay.FileChange{
		{RelPath: "pkg/roundtrip.go", Base: []byte("old\n"), After: []byte("new\nline2\n")},
	}
	persistPartialOverlay(dir, "w_rt", partials)
	workers := []swarmWorker{{id: "w_rt"}}
	loaded := loadPersistedPartialOverlays(dir, workers)
	if len(loaded[0]) != 1 {
		t.Fatalf("expected 1 loaded partial change, got %+v", loaded)
	}
	block := buildResumedPartialBlock(loaded[0])
	if !strings.Contains(block, "`pkg/roundtrip.go` (modified, +2/-1 lines") || !strings.Contains(block, "line2") {
		t.Fatalf("round-trip block unexpected:\n%s", block)
	}
}
