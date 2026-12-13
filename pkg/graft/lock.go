package graft

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/graft/pkg/coord"
)

const repoLockRetryBudget = 15 * time.Second

var repoLockBackoffs = []time.Duration{
	10 * time.Millisecond,
	25 * time.Millisecond,
	50 * time.Millisecond,
	100 * time.Millisecond,
}

var repoLockMu sync.Map

func repoMutexFor(root string) *sync.Mutex {
	key := filepath.Clean(strings.TrimSpace(root))
	mu, _ := repoLockMu.LoadOrStore(key, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

func isRepoLockedError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "repository is locked")
}

func acquireRepoLock(c *coord.Coordinator, root, reason string) (func() error, error) {
	if c == nil || c.Repo == nil {
		return nil, fmt.Errorf("worker not configured")
	}
	mu := repoMutexFor(root)
	mu.Lock()

	deadline := time.Now().Add(repoLockRetryBudget)
	for attempt := 0; ; attempt++ {
		lock, err := c.Repo.AcquireRepositoryLock(reason)
		if err == nil {
			if lock == nil {
				mu.Unlock()
				return nil, fmt.Errorf("nil lock")
			}
			var once sync.Once
			var relErr error
			return func() error {
				once.Do(func() {
					relErr = lock.Release()
					mu.Unlock()
				})
				return relErr
			}, nil
		}
		if !isRepoLockedError(err) || !time.Now().Before(deadline) {
			mu.Unlock()
			return nil, err
		}
		idx := attempt
		if idx >= len(repoLockBackoffs) {
			idx = len(repoLockBackoffs) - 1
		}
		sleep := repoLockBackoffs[idx]
		if rem := time.Until(deadline); rem < sleep {
			sleep = rem
		}
		if sleep > 0 {
			time.Sleep(sleep)
		}
	}
}
