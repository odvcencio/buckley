package graft

import (
	"fmt"
	"sync"
	"testing"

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
