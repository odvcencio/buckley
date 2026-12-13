package scratch

import (
	"context"
	"strings"
	"testing"
)

func TestStartGRPCServerAndOpenRemote_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	serverStore, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer serverStore.Close()

	srv, err := StartGRPCServer(serverStore)
	if err != nil {
		t.Fatalf("StartGRPCServer: %v", err)
	}
	defer srv.Close()

	if !strings.HasPrefix(srv.Addr(), "127.0.0.1:") {
		t.Fatalf("unexpected grpc addr %q", srv.Addr())
	}

	remote, err := OpenRemote(srv.Addr(), Options{})
	if err != nil {
		t.Fatalf("OpenRemote: %v", err)
	}
	defer remote.Close()

	if got := remote.Backend(); got != "corkscrewdb-grpc" {
		t.Fatalf("Backend() = %q, want corkscrewdb-grpc", got)
	}

	ctx := context.Background()
	saved, err := remote.Put(ctx, Entry{
		SwarmID:  "swarm-grpc",
		WorkerID: "w1",
		Kind:     "finding",
		File:     "pkg/a.go",
		Text:     "overlay reconcile uses sorted resource locks",
	})
	if err != nil {
		t.Fatalf("remote Put: %v", err)
	}

	hits, err := remote.Query(ctx, QueryOptions{Query: "sorted resource locks", SwarmID: "swarm-grpc", Limit: 5})
	if err != nil {
		t.Fatalf("remote Query: %v", err)
	}
	if len(hits) == 0 || hits[0].Entry.ID != saved.ID {
		t.Fatalf("remote Query hits = %+v, want %s", hits, saved.ID)
	}

	hist, err := remote.History(ctx, saved.ID)
	if err != nil || len(hist) != 1 {
		t.Fatalf("remote History = (%+v, %v), want 1 version", hist, err)
	}

	if err := remote.Delete(ctx, saved.ID); err != nil {
		t.Fatalf("remote Delete: %v", err)
	}
}

func TestRepoMemory_PutAndRecallGotchas(t *testing.T) {
	workDir := t.TempDir()
	if RepoMemoryExists(workDir) {
		t.Fatal("RepoMemoryExists should be false before opening")
	}

	store, err := OpenRepoMemory(workDir, Options{})
	if err != nil {
		t.Fatalf("OpenRepoMemory: %v", err)
	}
	defer store.Close()

	if !RepoMemoryExists(workDir) {
		t.Fatal("RepoMemoryExists should be true after opening")
	}

	ctx := context.Background()
	saved, err := PutGotcha(ctx, store, "pkg/overlay/reconcile.go", "Reconciler.CommitBatch", "never hold lock across slow verify", map[string]string{"source": "test"})
	if err != nil {
		t.Fatalf("PutGotcha: %v", err)
	}

	hits, err := RecallGotchas(ctx, store, []string{"pkg/overlay/reconcile.go::decl:Reconciler.CommitBatch"}, 5)
	if err != nil {
		t.Fatalf("RecallGotchas: %v", err)
	}
	if len(hits) == 0 || hits[0].Entry.ID != saved.ID {
		t.Fatalf("RecallGotchas hits = %+v, want %s", hits, saved.ID)
	}
}
