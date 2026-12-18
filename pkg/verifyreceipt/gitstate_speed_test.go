package verifyreceipt

import (
	"context"
	"testing"
)

func TestStateOfUsesSingleRevisionLookup(t *testing.T) {
	repo := newRepo(t)
	state, err := StateOf(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := git(context.Background(), repo, "rev-parse", "--verify", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := git(context.Background(), repo, "rev-parse", "--verify", "HEAD^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	if state.Commit != commit || state.Tree != tree {
		t.Fatalf("StateOf commit/tree = %q/%q, want %q/%q", state.Commit, state.Tree, commit, tree)
	}
}

func TestStateOfPropagatesCancellation(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := StateOf(ctx, repo); err == nil {
		t.Fatal("StateOf succeeded with a canceled context")
	}
}

func TestStateOfRejectsUnbornBranch(t *testing.T) {
	repo := t.TempDir()
	if _, err := git(context.Background(), repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if _, err := StateOf(context.Background(), repo); err == nil {
		t.Fatal("StateOf succeeded without a HEAD commit")
	}
}
