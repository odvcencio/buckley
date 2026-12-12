package graft

import (
	"fmt"

	"github.com/odvcencio/graft/pkg/coord"
)

// claimLocked acquires claims for rel; caller holds the repo lock.
// Keys are trusted internal decl:... keys, distinct and sorted.
// Nil keys claims the whole file as "file:<rel>".
// Foreign conflicts are rejected; own same-file claims are reused.
func (w *Worker) claimLocked(rel string, keys []string) error {
	return w.claimLockedInternal(rel, keys, true)
}

func (w *Worker) claimLockedInternal(rel string, keys []string, allowGC bool) error {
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

	fileKey := "file:" + rel
	wantFile := len(keys) == 0
	effective := keys
	if wantFile {
		effective = []string{fileKey}
	}

	claims, err := w.c.ListClaims()
	if err != nil {
		return fmt.Errorf("graft worker: listing claims for %q: %w", rel, err)
	}

	// Already-held keys by this worker for this file: reuse without re-acquiring.
	held := make(map[string]coord.ClaimMode, len(claims))
	for _, cl := range claims {
		if cl.Agent == id && cl.File == rel {
			held[cl.EntityKey] = cl.Mode
		}
	}

	var conflictErr error
claimsLoop:
	for _, cl := range claims {
		for _, ek := range effective {
			if cl.EntityKey == ek && (cl.Agent != id || cl.File != rel) {
				conflictErr = fmt.Errorf("graft worker: claim key %q in file %q held by agent %q for file %q", ek, rel, cl.Agent, cl.File)
				break claimsLoop
			}
			if cl.Agent != id && ((wantFile && cl.File == rel) || (!wantFile && cl.EntityKey == fileKey)) {
				conflictErr = fmt.Errorf("graft worker: claim key %q in file %q held by agent %q via claim key %q in file %q", ek, rel, cl.Agent, cl.EntityKey, cl.File)
				break claimsLoop
			}
		}
	}
	if conflictErr != nil {
		if allowGC && w.c.Repo != nil && w.c.Repo.RootDir != w.root {
			if removed, gcErr := w.c.GCStaleAgents(); gcErr == nil && len(removed) > 0 {
				return w.claimLockedInternal(rel, keys, false)
			}
		}
		return conflictErr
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
	}
	return nil
}
