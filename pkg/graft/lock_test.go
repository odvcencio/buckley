package graft

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/odvcencio/graft/pkg/coord"
	"github.com/odvcencio/graft/pkg/repo"
)

func TestBeginWorker_ConcurrentDisjointClaims(t *testing.T) {
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}

	const n = 12
	paths := make([]string, n)
	for i := 0; i < n; i++ {
		rel := fmt.Sprintf("pkg/file_%02d.go", i)
		paths[i] = rel
		writeFile(t, root, rel, fmt.Sprintf("package p%d\n", i))
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			w, err := BeginWorker(root, fmt.Sprintf("run-%02d", i), "conc-group", []string{paths[i]})
			if err != nil {
				errs <- fmt.Errorf("worker %d BeginWorker: %w", i, err)
				return
			}
			if cerr := w.Close(); cerr != nil {
				errs <- fmt.Errorf("worker %d Close: %w", i, cerr)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Error(err)
	}
}

func TestRepoMutexFor_NormalizesPathForms(t *testing.T) {
	realDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	want := repoMutexFor(realDir)
	for name, p := range map[string]string{
		"symlink":        linkDir,
		"trailing slash": realDir + string(filepath.Separator),
		"dot segment":    filepath.Join(realDir, "."),
	} {
		if got := repoMutexFor(p); got != want {
			t.Errorf("repoMutexFor(%s %q) differs from repoMutexFor(%q)", name, p, realDir)
		}
	}
	// A child addressed via the symlink must match the same child under
	// the real dir (but remain distinct from the parent itself).
	if repoMutexFor(filepath.Join(linkDir, "child")) != repoMutexFor(filepath.Join(realDir, "child")) {
		t.Error("repoMutexFor differs for child via symlink vs real parent")
	}
	if repoMutexFor(filepath.Join(linkDir, "child")) == want {
		t.Error("repoMutexFor collided for child of symlink vs parent dir")
	}
	// A not-yet-created child of the real dir must match the same child
	// addressed through the symlink.
	if repoMutexFor(filepath.Join(realDir, "newdir")) != repoMutexFor(filepath.Join(linkDir, "newdir")) {
		t.Error("repoMutexFor differs for nonexistent child via symlink vs real parent")
	}
	// Relative form (resolved against the current directory) matches abs.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if rel, err := filepath.Rel(cwd, realDir); err == nil && rel != "" {
		if got := repoMutexFor(rel); got != want {
			t.Errorf("repoMutexFor(relative %q) differs from abs form", rel)
		}
	}
	if repoMutexFor(t.TempDir()) == want {
		t.Error("repoMutexFor collided for distinct directories")
	}
}

func TestAcquireRepoLock_SharedKeyAndIdempotentRelease(t *testing.T) {
	rootDir := t.TempDir()
	r, err := repo.Init(rootDir)
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	c := coord.New(r, coord.DefaultConfig)

	// Deliberately pass unrelated root hints: acquisitions for the same
	// repo must serialize on the canonical repo mutex regardless.
	release, err := acquireRepoLock(c, "/workspace/one", "buckley test")
	if err != nil {
		t.Fatalf("acquireRepoLock first: %v", err)
	}
	type acquired struct {
		release func() error
		err     error
	}
	got := make(chan acquired, 1)
	go func() {
		rel, err := acquireRepoLock(c, "/workspace/two", "buckley test")
		got <- acquired{release: rel, err: err}
	}()
	select {
	case first := <-got:
		if first.release != nil {
			_ = first.release()
		}
		t.Fatalf("second acquireRepoLock proceeded while first lock held (err=%v)", first.err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	// Releasing again must be a safe no-op (no double-unlock panic).
	if err := release(); err != nil {
		t.Fatalf("second release: %v", err)
	}
	select {
	case second := <-got:
		if second.err != nil {
			t.Fatalf("second acquireRepoLock after release: %v", second.err)
		}
		if err := second.release(); err != nil {
			t.Fatalf("second release func: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second acquireRepoLock did not proceed after first release")
	}
}

func TestHeartbeatDelay_JitterWithinBounds(t *testing.T) {
	lo := workerHeartbeatInterval + workerHeartbeatJitter
	hi := workerHeartbeatInterval - workerHeartbeatJitter
	seen := make(map[time.Duration]bool)
	for i := 0; i < 200; i++ {
		d := heartbeatDelay()
		if d < workerHeartbeatInterval-workerHeartbeatJitter || d > workerHeartbeatInterval+workerHeartbeatJitter {
			t.Fatalf("heartbeatDelay() = %v, want within [%v, %v]", d, workerHeartbeatInterval-workerHeartbeatJitter, workerHeartbeatInterval+workerHeartbeatJitter)
		}
		if d < lo {
			lo = d
		}
		if d > hi {
			hi = d
		}
		seen[d] = true
	}
	if len(seen) < 2 {
		t.Fatalf("heartbeatDelay produced no jitter variation over 200 samples (min=%v max=%v)", lo, hi)
	}
}

func TestBeginWorker_BatchClaimsAcrossFilesAndRollback(t *testing.T) {
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	writeFile(t, root, "a.go", "package p\n\nfunc Alpha() {}\n")
	writeFile(t, root, "m.txt", "m\n")
	writeFile(t, root, "z.txt", "z\n")
	writeFile(t, root, "b.txt", "b\n")

	entities, err := EntityResources(root, "a.go")
	if err != nil {
		t.Fatalf("EntityResources: %v", err)
	}
	alpha := ""
	for _, e := range entities {
		if strings.Contains(e, "Alpha") {
			alpha = e
		}
	}
	if alpha == "" {
		t.Fatalf("Alpha entity not discovered in %v", entities)
	}

	w, err := BeginWorker(root, "run-a", "batch-group", []string{"z.txt", alpha, "m.txt"})
	if err != nil {
		t.Fatalf("BeginWorker batch: %v", err)
	}
	defer func() { _ = w.Close() }()

	claims, err := w.c.ListClaims()
	if err != nil {
		t.Fatalf("ListClaims: %v", err)
	}
	if len(claims) != 3 {
		t.Fatalf("batch claims = %+v, want 3 claims", claims)
	}
	byFile := make(map[string]string)
	for _, cl := range claims {
		byFile[cl.File] = cl.EntityKey
	}
	for _, f := range []string{"a.go", "m.txt", "z.txt"} {
		if _, ok := byFile[f]; !ok {
			t.Errorf("missing claim for %q in %+v", f, claims)
		}
	}
	if !strings.HasPrefix(byFile["a.go"], "decl:") {
		t.Errorf("a.go claim = %q, want decl: entity key", byFile["a.go"])
	}

	// Conflicting batch: b.txt sorts before z.txt, so the batch tentatively
	// claims b.txt before hitting the z.txt conflict; rollback must release
	// b.txt and deregistration must remove the failed worker's agent.
	if _, err := BeginWorker(root, "run-b", "batch-group", []string{"b.txt", "z.txt"}); err == nil {
		t.Fatal("BeginWorker with conflicting z.txt: expected error")
	}
	claims, err = w.c.ListClaims()
	if err != nil {
		t.Fatalf("ListClaims after failed batch: %v", err)
	}
	if len(claims) != 3 {
		t.Fatalf("claims after failed batch = %+v, want only the original 3", claims)
	}
	for _, cl := range claims {
		if cl.File == "b.txt" {
			t.Fatalf("tentative b.txt claim leaked after batch rollback: %+v", claims)
		}
	}
	agents, err := w.c.ListAgents()
	if err != nil {
		t.Fatalf("ListAgents: %v", err)
	}
	for _, a := range agents {
		if strings.Contains(a.Name, "run-b") {
			t.Fatalf("failed worker agent still registered: %+v", agents)
		}
	}
}
