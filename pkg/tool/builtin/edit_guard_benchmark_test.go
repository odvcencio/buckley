package builtin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// mutexEditGuard is a real per-file mutex guard for benchmarks. It records
// lock-wait time (LockEdit call to acquisition) and hold time (acquisition
// to unlock) so BenchmarkEditFileTool_* can report them per edit. Disjoint
// files use distinct mutexes and proceed in parallel; edits to one file
// serialize on that file's mutex, matching the production EditGuard contract.
type mutexEditGuard struct {
	mu       sync.Mutex
	locks    map[string]*sync.Mutex
	waitNS   atomic.Int64
	holdNS   atomic.Int64
	edits    atomic.Int64
	validate atomic.Int64
}

func newMutexEditGuard() *mutexEditGuard {
	return &mutexEditGuard{locks: make(map[string]*sync.Mutex)}
}

func (g *mutexEditGuard) lockFor(absPath string) *sync.Mutex {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.locks == nil {
		g.locks = make(map[string]*sync.Mutex)
	}
	lk, ok := g.locks[absPath]
	if !ok {
		lk = &sync.Mutex{}
		g.locks[absPath] = lk
	}
	return lk
}

func (g *mutexEditGuard) LockEdit(absPath string) (func() error, error) {
	lk := g.lockFor(absPath)
	start := time.Now()
	lk.Lock()
	acquired := time.Now()
	g.waitNS.Add(acquired.Sub(start).Nanoseconds())
	var once sync.Once
	return func() error {
		once.Do(func() {
			g.holdNS.Add(time.Since(acquired).Nanoseconds())
			g.edits.Add(1)
			lk.Unlock()
		})
		return nil
	}, nil
}

func (g *mutexEditGuard) ValidateEdit(absPath, before, after string) error {
	g.validate.Add(1)
	return nil
}

func (g *mutexEditGuard) report(b *testing.B) {
	b.Helper()
	edits := g.edits.Load()
	if edits == 0 {
		return
	}
	b.ReportMetric(float64(g.waitNS.Load())/float64(edits), "wait-ns/edit")
	b.ReportMetric(float64(g.holdNS.Load())/float64(edits), "hold-ns/edit")
}

const editBenchConcurrency = 4

func runConcurrentEdits(b *testing.B, tool *EditFileTool, edits []map[string]any) {
	b.Helper()
	sem := make(chan struct{}, editBenchConcurrency)
	var wg sync.WaitGroup
	errs := make(chan error, len(edits))
	for _, params := range edits {
		params := params
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			res, err := tool.Execute(params)
			if err != nil {
				errs <- fmt.Errorf("execute %v: %w", params["path"], err)
				return
			}
			if res == nil || !res.Success {
				errs <- fmt.Errorf("edit failed for %v: %+v", params["path"], res)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		b.Fatal(err)
	}
}

func BenchmarkEditFileTool_GuardedConcurrentDisjointFiles(b *testing.B) {
	dir := b.TempDir()
	tool := &EditFileTool{Guard: newMutexEditGuard()}
	tool.workDir = dir
	paths := make([]string, editBenchConcurrency)
	for i := range paths {
		paths[i] = filepath.Join(dir, fmt.Sprintf("file%d.txt", i))
	}
	reset := func() {
		for i, p := range paths {
			content := fmt.Sprintf("token%d\n", i)
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		reset()
		edits := make([]map[string]any, editBenchConcurrency)
		for i, p := range paths {
			edits[i] = map[string]any{
				"path":       p,
				"old_string": fmt.Sprintf("token%d", i),
				"new_string": fmt.Sprintf("edited%d", i),
			}
		}
		runConcurrentEdits(b, tool, edits)
		for i, p := range paths {
			data, err := os.ReadFile(p)
			if err != nil {
				b.Fatal(err)
			}
			if !strings.Contains(string(data), fmt.Sprintf("edited%d", i)) {
				b.Fatalf("file %d = %q, want edited%d", i, data, i)
			}
		}
	}
	tool.Guard.(*mutexEditGuard).report(b)
}

func BenchmarkEditFileTool_GuardedConcurrentSameFileIndependentDeclarations(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "decls.go")
	guard := newMutexEditGuard()
	tool := &EditFileTool{Guard: guard}
	tool.workDir = dir
	original := func() string {
		var sb strings.Builder
		for i := 0; i < editBenchConcurrency; i++ {
			fmt.Fprintf(&sb, "var decl%d = %d\n", i, i)
		}
		return sb.String()
	}
	reset := func() {
		if err := os.WriteFile(path, []byte(original()), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		reset()
		edits := make([]map[string]any, editBenchConcurrency)
		for i := 0; i < editBenchConcurrency; i++ {
			edits[i] = map[string]any{
				"path":       path,
				"old_string": fmt.Sprintf("var decl%d = %d", i, i),
				"new_string": fmt.Sprintf("var decl%d = %d", i, i+100),
			}
		}
		runConcurrentEdits(b, tool, edits)
		data, err := os.ReadFile(path)
		if err != nil {
			b.Fatal(err)
		}
		for i := 0; i < editBenchConcurrency; i++ {
			if !strings.Contains(string(data), fmt.Sprintf("var decl%d = %d", i, i+100)) {
				b.Fatalf("file missing edited decl%d: %q", i, data)
			}
		}
	}
	guard.report(b)
}
