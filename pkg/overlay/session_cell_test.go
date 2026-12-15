package overlay

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCellSessionIsolationExecAndPromote(t *testing.T) {
	ws := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "escape.txt")

	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/celloverlay\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "a.go"), []byte("package celloverlay\n\nfunc Value() string { return \"orig\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "a_test.go"), []byte("package celloverlay\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) {\n\tif Value() != \"updated\" {\n\t\tt.Fatalf(\"got %q\", Value())\n\t}\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "unclaimed.txt"), []byte("host-ro"), 0o644); err != nil {
		t.Fatal(err)
	}

	seed := []FileChange{{
		RelPath: "seed.txt",
		After:   []byte("from-upstream"),
	}}
	sess, err := PrepareCellSessionWithSeed(ws, []string{"a.go"}, seed)
	if err != nil {
		t.Fatalf("PrepareCellSessionWithSeed: %v", err)
	}
	defer func() {
		if cerr := sess.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	}()

	if sess.Backend() != BackendCells {
		t.Fatalf("Backend() = %q, want %q", sess.Backend(), BackendCells)
	}

	unclaimedHost, writable, err := sess.ResolveHostPath("unclaimed.txt")
	if err != nil {
		t.Fatalf("ResolveHostPath unclaimed: %v", err)
	}
	if writable {
		t.Fatalf("expected unclaimed.txt to be read-only")
	}
	if got, _ := os.ReadFile(unclaimedHost); string(got) != "host-ro" {
		t.Fatalf("unclaimed content = %q", string(got))
	}

	claimedHost, writable, err := sess.ResolveHostPath("a.go")
	if err != nil {
		t.Fatalf("ResolveHostPath claimed: %v", err)
	}
	if !writable {
		t.Fatalf("expected a.go to be writable inside Cell upperdir")
	}
	liveBack, mappedOK := sess.HostPathToLive(claimedHost)
	if !mappedOK || liveBack != filepath.Join(ws, "a.go") {
		t.Fatalf("HostPathToLive = (%q, %v), want %q", liveBack, mappedOK, filepath.Join(ws, "a.go"))
	}

	// Copy-up must have copied existing a.go before edits, leaving host unchanged on modify.
	if origCopy, err := os.ReadFile(claimedHost); err != nil || !strings.Contains(string(origCopy), `"orig"`) {
		t.Fatalf("expected copied-up orig content in %s, got (%q, %v)", claimedHost, string(origCopy), err)
	}
	if err := os.WriteFile(claimedHost, []byte("package celloverlay\n\nfunc Value() string { return \"updated\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Host must remain untouched prior to promotion.
	if gotHost, _ := os.ReadFile(filepath.Join(ws, "a.go")); !strings.Contains(string(gotHost), `"orig"`) {
		t.Fatalf("host a.go mutated before promote: %q", string(gotHost))
	}

	// Verification runs inside the Cell (seeing updated a.go and passing TestValue!).
	var out, errB bytes.Buffer
	code, err := sess.ExecCommand(context.Background(), "go test ./...", ws, nil, &out, &errB)
	if err != nil || code != 0 {
		t.Fatalf("ExecCommand go test failed: code=%d err=%v out=%s err=%s", code, err, out.String(), errB.String())
	}

	if runtime.GOOS == "linux" {
		out.Reset()
		errB.Reset()
		escCode, _ := sess.ExecCommand(context.Background(), "printf escape > "+outsideFile, ws, nil, &out, &errB)
		if escCode == 0 {
			t.Fatalf("expected Landlock inside Cell to reject write to %s", outsideFile)
		}
		if _, serr := os.Stat(outsideFile); !os.IsNotExist(serr) {
			t.Fatalf("outside file %s created despite Landlock", outsideFile)
		}
	}

	// Unmodified seeded unclaimed file must NOT trigger fail-closed unclaimed mutation error.
	changes, err := sess.Changes()
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	if len(changes) != 1 || changes[0].RelPath != "a.go" {
		t.Fatalf("Changes = %+v, want [a.go]", changes)
	}

	rec, err := NewReconciler(ws)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := rec.PromoteSingle("cell-w1", sess)
	if err != nil {
		t.Fatalf("PromoteSingle: %v", err)
	}
	if len(receipt.PromotedFiles) != 1 || receipt.PromotedFiles[0] != "a.go" {
		t.Fatalf("receipt = %+v", receipt)
	}
	if gotPromoted, _ := os.ReadFile(filepath.Join(ws, "a.go")); !strings.Contains(string(gotPromoted), `"updated"`) {
		t.Fatalf("promoted host a.go = %q, want updated", string(gotPromoted))
	}
}

func TestOverlayHardening_SymlinkContainmentWritableErrorAndRollback(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "keep.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "escape_dir")); err != nil {
		t.Skipf("symlink creation skipped: %v", err)
	}

	s := &Session{absRoot: ws, backend: BackendSnapshotDir}
	if _, err := s.writablePathFor("keep.txt"); err == nil {
		t.Fatal("expected error when snapshotTree is empty instead of host fallback")
	}

	cellSess := &Session{absRoot: ws, backend: BackendCells}
	if _, _, err := cellSess.resolveCellHostPath("keep.txt"); err == nil {
		t.Fatal("expected error when cell instance is closed")
	}

	snapDir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(snapDir, "escape_dir")); err != nil {
		t.Fatal(err)
	}
	snapSess := &Session{absRoot: ws, snapshotTree: snapDir, backend: BackendSnapshotDir}
	if _, _, err := snapSess.ResolveHostPath("escape_dir/pwn.txt"); err == nil {
		t.Fatal("expected symlink escape error in ResolveHostPath")
	}

	rec, err := NewReconciler(ws)
	if err != nil {
		t.Fatal(err)
	}
	changes := []FileChange{
		{RelPath: "keep.txt", Base: []byte("v1"), BaseExists: true, BaseMode: 0o644, After: []byte("v2"), AfterMode: 0o644},
		{RelPath: "escape_dir/bad.txt", After: []byte("pwn"), AfterMode: 0o644},
	}
	if _, perr := rec.promoteCombinedChangesLocked(changes, OverlayReceipt{}); perr == nil {
		t.Fatal("expected promote error on symlink escape target")
	}
	gotKeep, err := os.ReadFile(filepath.Join(ws, "keep.txt"))
	if err != nil || string(gotKeep) != "v1" {
		t.Fatalf("keep.txt = (%q, %v), want rolled-back v1", string(gotKeep), err)
	}
}
