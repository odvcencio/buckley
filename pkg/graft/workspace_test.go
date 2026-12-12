package graft

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/odvcencio/graft/pkg/repo"
)

func TestWorkspace_GitBoundaryAndConcurrentWorkers(t *testing.T) {
	temp := t.TempDir()
	home := filepath.Join(temp, "home")
	cache := filepath.Join(temp, "cache")
	for _, d := range []string{home, cache} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", cache)
	parent := filepath.Join(temp, "parent")
	root := filepath.Join(parent, "repo")
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Init(parent); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	r, _, err := coordinationRepo(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if r != nil {
		t.Fatalf("coordinationRepo created repo %v", r)
	}
	if _, err := os.Stat(filepath.Join(root, ".graft")); !os.IsNotExist(err) {
		t.Fatalf("unexpected .graft in git root: %v", err)
	}
	if entries, err := os.ReadDir(cache); err != nil || len(entries) != 0 {
		if !os.IsNotExist(err) {
			t.Fatalf("cache created by read-only lookup: entries=%v err=%v", entries, err)
		}
	}
	starts := []string{root, sub, root, sub}
	workers := make([]*Worker, 4)
	errs := make([]error, 4)
	var wg sync.WaitGroup
	for i := range starts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			workers[i], errs[i] = BeginWorker(starts[i], fmt.Sprintf("run-%d", i), "group", nil)
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("BeginWorker %d: %v", i, errs[i])
		}
	}
	st, err := WorkspaceStatus(sub)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Agents) != 4 {
		t.Fatalf("agents=%d want 4: %+v", len(st.Agents), st.Agents)
	}
	seen := map[string]bool{}
	for _, a := range st.Agents {
		seen[a.RunID] = true
		if a.Status != "running" || a.HeartbeatAt.IsZero() {
			t.Fatalf("agent not running: %+v", a)
		}
	}
	for i := range workers {
		if !seen[fmt.Sprintf("run-%d", i)] {
			t.Fatalf("missing run-%d in %v", i, seen)
		}
		if err := workers[i].Close(); err != nil {
			t.Fatal(err)
		}
	}
	st, err = WorkspaceStatus(sub)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Agents) != 0 || len(st.Claims) != 0 {
		t.Fatalf("want empty status, got %+v", st)
	}
	if _, err := os.Stat(filepath.Join(root, ".graft")); !os.IsNotExist(err) {
		t.Fatalf("unexpected .graft in git root: %v", err)
	}
}
