//go:build linux || darwin

package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/subagent"
)

func BenchmarkBuckleySubagentRunnerRunCaptured(b *testing.B) {
	dir := b.TempDir()
	script := filepath.Join(dir, "fixture-child.sh")
	body := "#!/bin/sh\necho fixture-answer\n# ignore runner args\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		b.Fatal(err)
	}
	workDir := filepath.Join(dir, "work")
	if err := os.Mkdir(workDir, 0o755); err != nil {
		b.Fatal(err)
	}
	runner := &buckleySubagentRunner{command: script, workDir: workDir}
	for _, workers := range []int{1, 4, 8, 32} {
		workers := workers
		b.Run(fmt.Sprintf("workers=%d/concurrency=4", workers), func(b *testing.B) {
			var completed atomic.Int64
			var capturedBytes atomic.Int64
			var observedBytes atomic.Int64
			var firstStartedNs atomic.Int64
			var before, after syscall.Rusage
			_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &before)
			b.ResetTimer()
			total := workers * b.N
			sem := make(chan struct{}, 4)
			var wg sync.WaitGroup
			var firstErr error
			var first sync.Once
			for i := 0; i < total; i++ {
				i := i
				wg.Add(1)
				sem <- struct{}{}
				go func() {
					defer wg.Done()
					defer func() { <-sem }()
					startedAt := time.Now()
					var once sync.Once
					req := subagent.Request{ID: fmt.Sprintf("bench-%d-%d", workers, i), SessionID: "bench-session", Task: "fixture task", AllowedTools: []string{"graft_coord"}}
					capture, err := runner.runCaptured(context.Background(), req, func(pid int) {
						once.Do(func() { firstStartedNs.Add(time.Since(startedAt).Nanoseconds()) })
					}, nil)
					if capture.SpoolPath != "" {
						_ = os.Remove(capture.SpoolPath)
					}
					if err != nil {
						first.Do(func() { firstErr = err })
						return
					}
					if capture.Answer == nil || *capture.Answer == "" {
						first.Do(func() { firstErr = fmt.Errorf("missing captured answer") })
						return
					}
					capturedBytes.Add(capture.CapturedBytes)
					observedBytes.Add(capture.ObservedBytes)
					completed.Add(1)
				}()
			}
			wg.Wait()
			b.StopTimer()
			if firstErr != nil {
				b.Fatal(firstErr)
			}
			if completed.Load() != int64(total) {
				b.Fatalf("completed=%d want %d", completed.Load(), total)
			}
			_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &after)
			cpuSec := float64(after.Utime.Sec-before.Utime.Sec) + float64(after.Utime.Usec-before.Utime.Usec)/1e6 + float64(after.Stime.Sec-before.Stime.Sec) + float64(after.Stime.Usec-before.Stime.Usec)/1e6
			b.ReportMetric(float64(completed.Load()), "completed")
			b.ReportMetric(float64(capturedBytes.Load()), "capturedBytes")
			b.ReportMetric(float64(observedBytes.Load()), "observedBytes")
			if total > 0 {
				b.ReportMetric(float64(firstStartedNs.Load())/float64(total)/1e6, "firstStartedMs/op")
				b.ReportMetric(cpuSec/float64(total), "cpuSec/op")
			}
		})
	}
}
