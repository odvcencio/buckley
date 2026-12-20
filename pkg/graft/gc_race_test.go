package graft

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/odvcencio/graft/pkg/coord"
	"github.com/odvcencio/graft/pkg/repo"
)

func TestMoveRepoToTombstoneDoesNotDeleteRecreatedRepo(t *testing.T) {
	parent := t.TempDir()
	repoDir := filepath.Join(parent, "coord-repo")
	if err := os.Mkdir(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "old"), []byte("old repo"), 0o644); err != nil {
		t.Fatal(err)
	}

	tombstoneDir, err := moveRepoToTombstone(repoDir)
	if err != nil {
		t.Fatalf("moveRepoToTombstone: %v", err)
	}
	defer os.RemoveAll(tombstoneDir)
	if _, err := os.Stat(repoDir); !os.IsNotExist(err) {
		t.Fatalf("live repo path should be detached, stat error = %v", err)
	}

	// A repo recreated at the original path after the move must not be
	// affected by cleanup of the old, renamed repo.
	if err := os.Mkdir(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(repoDir, "fresh")
	if err := os.WriteFile(fresh, []byte("fresh repo"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(tombstoneDir); err != nil {
		t.Fatalf("remove tombstone: %v", err)
	}
	if contents, err := os.ReadFile(fresh); err != nil || string(contents) != "fresh repo" {
		t.Fatalf("recreated repo was affected by tombstone cleanup: contents=%q err=%v", contents, err)
	}
}

func TestResetOrRemoveIdleBackingRepo_RemovesViaTombstone(t *testing.T) {
	repoDir := t.TempDir()
	r, err := repo.Init(repoDir)
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	c := coord.New(r, coord.DefaultConfig)

	removed, reset, _, err := resetOrRemoveIdleBackingRepo(r, c, repoDir, true)
	if err != nil {
		t.Fatalf("resetOrRemoveIdleBackingRepo: %v", err)
	}
	if !removed || reset {
		t.Fatalf("expected repo removal, got removed=%v reset=%v", removed, reset)
	}
	if _, err := os.Stat(repoDir); !os.IsNotExist(err) {
		t.Fatalf("repo still exists after removal, stat error = %v", err)
	}
}
