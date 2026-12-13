package overlay

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReconciler_CommitWithBisect_IsolatesCulpritAndPromotesGood(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("orig\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rec, err := NewReconciler(dir)
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}
	stage := func(id, file, content string) {
		t.Helper()
		if err := rec.Stage(id, BackendSnapshotDir, []FileChange{{
			RelPath:    file,
			Base:       []byte("orig\n"),
			BaseExists: true,
			BaseMode:   0o644,
			After:      []byte(content),
			AfterMode:  0o644,
		}}); err != nil {
			t.Fatalf("Stage %s: %v", id, err)
		}
	}

	stage("w1", "a.txt", "good-a\n")
	stage("w2", "b.txt", "good-b\n")
	stage("w3", "c.txt", "BAD-c\n")
	stage("w4", "d.txt", "good-d\n")

	verifyFn := func(ctx context.Context, combined *Session, _ StructuralDelta) error {
		bin, args, cmdDir := combined.WrapCommand("cat", []string{"c.txt"})
		cmd := exec.CommandContext(ctx, bin, args...)
		if cmdDir != "" {
			cmd.Dir = cmdDir
		}
		out, rerr := cmd.Output()
		if rerr == nil && strings.Contains(string(out), "BAD-c") {
			return fmt.Errorf("c.txt failed verification")
		}
		return nil
	}

	res, err := rec.CommitWithBisect(context.Background(), verifyFn)
	if err != nil {
		t.Fatalf("CommitWithBisect error: %v (res=%+v)", err, res)
	}
	if !res.Bisected {
		t.Fatal("expected Bisected=true")
	}
	if !slices.Equal(res.CulpritWorkers, []string{"w3"}) {
		t.Fatalf("CulpritWorkers = %v, want [w3]", res.CulpritWorkers)
	}
	if !slices.Equal(res.CommittedWorkers, []string{"w1", "w2", "w4"}) {
		t.Fatalf("CommittedWorkers = %v, want [w1 w2 w4]", res.CommittedWorkers)
	}

	// Verify passing files promoted and culprit file left at orig.
	for _, good := range []struct {
		file string
		want string
	}{
		{"a.txt", "good-a\n"},
		{"b.txt", "good-b\n"},
		{"d.txt", "good-d\n"},
		{"c.txt", "orig\n"},
	} {
		got, rerr := os.ReadFile(filepath.Join(dir, good.file))
		if rerr != nil {
			t.Fatal(rerr)
		}
		if string(got) != good.want {
			t.Errorf("%s = %q, want %q", good.file, string(got), good.want)
		}
	}
}
