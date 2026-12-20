package gts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

type indexRefreshCall struct {
	done chan struct{}
	err  error
}

// IndexCache tracks the gts index freshness and triggers rebuilds.
type IndexCache struct {
	indexPath string
	maxAge    time.Duration

	mu       sync.Mutex
	inFlight *indexRefreshCall
}

// EnsureFresh checks the index age and rebuilds via gts index if stale or missing.
// Concurrent callers share a single in-flight rebuild.
func (c *IndexCache) EnsureFresh(ctx context.Context, runner *Runner) error {
	if c == nil {
		return nil
	}

	info, err := os.Stat(c.indexPath)
	if err == nil && time.Since(info.ModTime()) < c.maxAge {
		return nil // index exists and is fresh
	}

	retried := false
	for {
		c.mu.Lock()
		if call := c.inFlight; call != nil {
			c.mu.Unlock()
			select {
			case <-call.done:
				if call.err == nil {
					return nil
				}
				if !retried && (errors.Is(call.err, context.Canceled) || errors.Is(call.err, context.DeadlineExceeded)) && ctx.Err() == nil {
					retried = true
					continue
				}
				return call.err
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		call := &indexRefreshCall{done: make(chan struct{})}
		c.inFlight = call
		c.mu.Unlock()

		_, runErr := runner.Run(ctx, "index")
		if runErr != nil {
			call.err = fmt.Errorf("rebuilding gts index: %w", runErr)
		}
		c.mu.Lock()
		c.inFlight = nil
		close(call.done)
		c.mu.Unlock()
		return call.err
	}
}

// IsFresh returns true if the index exists and is within maxAge.
func (c *IndexCache) IsFresh() bool {
	if c == nil {
		return false
	}
	info, err := os.Stat(c.indexPath)
	if err != nil {
		return false
	}
	return time.Since(info.ModTime()) < c.maxAge
}
