package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"m31labs.dev/buckley/pkg/graft"
)

func TestGraftAutoWorker_ConcurrentDeclarationClaims(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	if info, err := os.Stat(filepath.Join(root, ".git")); err != nil || !info.IsDir() {
		t.Fatalf("expected git-only repo .git dir: info=%v err=%v", info, err)
	}
	if err := os.WriteFile(filepath.Join(root, "pair.go"), []byte(pairSource), 0o644); err != nil {
		t.Fatal(err)
	}
	wA, err := graft.BeginWorker(root, "run-a", "g1", nil)
	if err != nil {
		t.Fatalf("BeginWorker A: %v", err)
	}
	defer wA.Close()
	wB, err := graft.BeginWorker(root, "run-b", "g2", nil)
	if err != nil {
		t.Fatalf("BeginWorker B: %v", err)
	}
	defer wB.Close()

	start := make(chan struct{})
	results := make([]*Result, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		results[0] = runEdit(wA, root, "return \"alpha\"", "return \"alpha-v2\"")
	}()
	go func() {
		defer wg.Done()
		<-start
		results[1] = runEdit(wB, root, "return \"beta\"", "return \"beta-v2\"")
	}()
	close(start)
	wg.Wait()
	for i, r := range results {
		if r == nil || !r.Success {
			t.Fatalf("concurrent edit %d failed: %+v", i, r)
		}
	}
	got, err := os.ReadFile(filepath.Join(root, "pair.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "alpha-v2") || !strings.Contains(string(got), "beta-v2") {
		t.Fatalf("both outputs expected:\n%s", got)
	}

	status, err := graft.WorkspaceStatus(root)
	if err != nil {
		t.Fatalf("WorkspaceStatus: %v", err)
	}
	entityClaims := 0
	for _, c := range status.Claims {
		if c.EntityKey != "" {
			entityClaims++
			if c.Level != "entity" {
				t.Fatalf("entity-level claim has unexpected level: %+v", c)
			}
		}
	}
	if entityClaims != 2 {
		t.Fatalf("entity-level claims = %d (%+v), want 2", entityClaims, status.Claims)
	}

	wC, err := graft.BeginWorker(root, "run-c", "g3", nil)
	if err != nil {
		t.Fatalf("BeginWorker C: %v", err)
	}
	defer wC.Close()
	if res := runEdit(wC, root, "return \"alpha-v2\"", "return \"alpha-blocked\""); res == nil || res.Success {
		t.Fatalf("third worker edit of claimed Alpha should be denied: %+v", res)
	}

	if wWhole, err := graft.BeginWorker(root, "run-d", "g4", []string{"pair.go"}); err == nil {
		_ = wWhole.Close()
		t.Fatalf("whole-file BeginWorker should conflict with active entity claims")
	}

	for _, w := range []*graft.Worker{wA, wB, wC} {
		if err := w.Close(); err != nil {
			t.Fatalf("Release %s: %v", w.ID(), err)
		}
	}

	wPlain, err := graft.BeginWorker(root, "run-e", "g5", []string{"pair.go"})
	if err != nil {
		t.Fatalf("plain file BeginWorker after release: %v", err)
	}
	defer wPlain.Close()

	wAuto, err := graft.BeginWorker(root, "run-f", "g6", nil)
	if err != nil {
		t.Fatalf("BeginWorker automatic after plain claim: %v", err)
	}
	defer wAuto.Close()
	if res := runEdit(wAuto, root, "return \"alpha-v2\"", "return \"alpha-blocked-2\""); res == nil || res.Success {
		t.Fatalf("automatic declaration edit should be blocked by plain file claim: %+v", res)
	}

	got, err = os.ReadFile(filepath.Join(root, "pair.go"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "blocked") {
		t.Fatalf("blocked edits modified file:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".graft")); !os.IsNotExist(err) {
		t.Fatalf("expected no .graft in checkout, stat err=%v", err)
	}
}
