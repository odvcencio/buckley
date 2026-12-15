package graft

import (
	"fmt"

	"github.com/odvcencio/graft/pkg/coord"
)

// claimBatchItem is one file's worth of keys in a batch claim acquisition.
type claimBatchItem struct {
	rel  string
	keys []string
}

// claimSnapshotEntry is the subset of a listed claim that batch conflict
// and held-claim checks need. Claims acquired earlier in a batch are
// appended to the snapshot so later items observe them.
type claimSnapshotEntry struct {
	agent     string
	file      string
	entityKey string
	mode      coord.ClaimMode
}

// claimLocked acquires claims for rel; caller holds the repo lock.
// Keys are trusted internal decl:... keys, distinct and sorted.
// Nil keys claims the whole file as "file:<rel>".
// Foreign conflicts are rejected; own same-file claims are reused.
func (w *Worker) claimLocked(rel string, keys []string) error {
	return w.claimLockedInternal(rel, keys, true)
}

func (w *Worker) claimLockedInternal(rel string, keys []string, allowGC bool) error {
	return w.claimBatchLockedInternal([]claimBatchItem{{rel: rel, keys: keys}}, allowGC)
}

// claimBatchLocked acquires claims for every item; caller holds the repo
// lock. Listing claims happens once for the whole batch (instead of once
// per file), and claims acquired earlier in the batch are visible to later
// items exactly as if each file had been claimed sequentially. On any
// failure, claims newly acquired by this batch are rolled back.
func (w *Worker) claimBatchLocked(items []claimBatchItem) error {
	return w.claimBatchLockedInternal(items, true)
}

func (w *Worker) claimBatchLockedInternal(items []claimBatchItem, allowGC bool) error {
	if w == nil || w.c == nil {
		return fmt.Errorf("graft worker: claim worker is not initialized")
	}
	id := w.ID()
	if id == "" {
		return fmt.Errorf("graft worker: claim agent ID is required")
	}
	if _, err := w.c.GetAgent(id); err != nil {
		return fmt.Errorf("graft worker: checking live agent %q: %w", id, err)
	}

	claims, err := w.c.ListClaims()
	if err != nil {
		return fmt.Errorf("graft worker: listing claims: %w", err)
	}
	snapshot := make([]claimSnapshotEntry, 0, len(claims))
	for _, cl := range claims {
		snapshot = append(snapshot, claimSnapshotEntry{agent: cl.Agent, file: cl.File, entityKey: cl.EntityKey, mode: cl.Mode})
	}

	var newly []string
	rollback := func(cause error) error {
		if len(newly) == 0 {
			return cause
		}
		var firstErr error
		for i := len(newly) - 1; i >= 0; i-- {
			if rerr := w.c.ReleaseClaimIfOwned(coord.EntityKeyHash(newly[i]), id); rerr != nil && firstErr == nil {
				firstErr = rerr
			}
		}
		if firstErr != nil {
			return fmt.Errorf("%w (rolling back graft claims %q: %v)", cause, newly, firstErr)
		}
		return cause
	}

	for _, item := range items {
		rel, keys := item.rel, item.keys
		fileKey := "file:" + rel
		wantFile := len(keys) == 0
		effective := keys
		if wantFile {
			effective = []string{fileKey}
		}

		// Already-held keys by this worker for this file: reuse without re-acquiring.
		held := make(map[string]coord.ClaimMode, len(snapshot))
		for _, cl := range snapshot {
			if cl.agent == id && cl.file == rel {
				held[cl.entityKey] = cl.mode
			}
		}

		var conflictErr error
	claimsLoop:
		for _, cl := range snapshot {
			for _, ek := range effective {
				if cl.entityKey == ek && (cl.agent != id || cl.file != rel) {
					conflictErr = fmt.Errorf("graft worker: claim key %q in file %q held by agent %q for file %q", ek, rel, cl.agent, cl.file)
					break claimsLoop
				}
				if cl.agent != id && ((wantFile && cl.file == rel) || (!wantFile && cl.entityKey == fileKey)) {
					conflictErr = fmt.Errorf("graft worker: claim key %q in file %q held by agent %q via claim key %q in file %q", ek, rel, cl.agent, cl.entityKey, cl.file)
					break claimsLoop
				}
			}
		}
		if conflictErr != nil {
			if allowGC && w.c.Repo != nil && w.c.Repo.RootDir != w.root {
				if removed, gcErr := w.c.GCStaleAgents(); gcErr == nil && len(removed) > 0 {
					if rbErr := rollback(conflictErr); rbErr != conflictErr {
						return rbErr
					}
					return w.claimBatchLockedInternal(items, false)
				}
			}
			return rollback(conflictErr)
		}

		for _, ek := range effective {
			if mode, ok := held[ek]; ok {
				if mode != coord.ClaimEditing {
					return rollback(fmt.Errorf("graft worker: claim key %q in file %q held by agent %q with mode %q, want editing", ek, rel, id, mode))
				}
				continue
			}
			if err := w.c.AcquireClaim(id, coord.ClaimRequest{EntityKey: ek, File: rel, Mode: coord.ClaimEditing}); err != nil {
				return rollback(fmt.Errorf("graft worker: acquiring claim for key %q in %q: %w", ek, rel, err))
			}
			newly = append(newly, ek)
			// Make the new claim visible to later items in this batch,
			// matching sequential per-file acquisition.
			snapshot = append(snapshot, claimSnapshotEntry{agent: id, file: rel, entityKey: ek, mode: coord.ClaimEditing})
		}
	}
	return nil
}
