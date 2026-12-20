package commitmsg

import (
	"strings"
	"testing"
)

func TestRemovedOnlyHitsContinuesAfterLargeDiffLine(t *testing.T) {
	longLine := "-" + strings.Repeat(" ", (16<<20)+1) + "\n"
	diff := longLine + "-zorblax\n+other\n"

	if got := RemovedOnlyHits("rename zorblax", diff); got != 1 {
		t.Fatalf("RemovedOnlyHits after large line = %d, want 1", got)
	}
}

func TestScanDiffReadsFinalLineWithoutNewline(t *testing.T) {
	if got := RemovedOnlyHits("rename zorblax", "-zorblax"); got != 1 {
		t.Fatalf("RemovedOnlyHits with unterminated final line = %d, want 1", got)
	}
}
