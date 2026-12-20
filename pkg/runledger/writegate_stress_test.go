package runledger

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
)

func TestSQLiteStore_WriteGateStressConcurrentWorkers(t *testing.T) {
	ctx := context.Background()
	store, err := New(filepath.Join(t.TempDir(), "stress.db"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer store.Close()

	const workers = 32
	leases := make([]agentcoord.AttachmentLease, workers)
	for i := 0; i < workers; i++ {
		runID := fmt.Sprintf("run-%02d", i)
		sessID := fmt.Sprintf("sess-%02d", i)
		if _, err := store.StartRun(ctx, AgentRun{RunID: runID, SessionID: sessID}); err != nil {
			t.Fatalf("StartRun(%s): %v", runID, err)
		}
		lease, err := store.AttachRun(ctx, agentcoord.AttachmentRequest{
			SessionID:     sessID,
			RunID:         runID,
			AttemptID:     fmt.Sprintf("att-%02d", i),
			PID:           1000 + i,
			LeaseDuration: 30 * time.Second,
		})
		if err != nil {
			t.Fatalf("AttachRun(%s): %v", runID, err)
		}
		leases[i] = lease
	}

	errCh := make(chan error, workers*4)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			runID := fmt.Sprintf("run-%02d", idx)
			sessID := fmt.Sprintf("sess-%02d", idx)
			lease := leases[idx]
			for step := 0; step < 5; step++ {
				if _, err := store.HeartbeatAttachment(ctx, agentcoord.AttachmentHeartbeatRequest{
					SessionID:       sessID,
					RunID:           runID,
					AttemptID:       lease.AttemptID,
					LeaseGeneration: lease.LeaseGeneration,
					LeaseDuration:   30 * time.Second,
				}); err != nil {
					errCh <- fmt.Errorf("heartbeat worker %d step %d: %w", idx, step, err)
					return
				}
				res := []string{fmt.Sprintf("pkg/w%02d/file.go", idx)}
				if _, err := store.AcquireClaims(ctx, runID, res); err != nil {
					errCh <- fmt.Errorf("claim worker %d step %d: %w", idx, step, err)
					return
				}
				if err := store.ReleaseClaims(ctx, runID, res, "stress-test"); err != nil {
					errCh <- fmt.Errorf("release worker %d step %d: %w", idx, step, err)
					return
				}
				if _, err := store.Append(ctx, Event{
					ID:    fmt.Sprintf("ev-%02d-%02d", idx, step),
					RunID: runID,
					Type:  "heartbeat",
				}); err != nil {
					errCh <- fmt.Errorf("append worker %d step %d: %w", idx, step, err)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}
