package graft

import (
	"fmt"
	"slices"

	"github.com/odvcencio/graft/pkg/coord"
)

// LockFiles atomically reserves each path as a whole-file claim.
// On any failure, only claims newly acquired by this call are rolled back.
func (w *Worker) LockFiles(paths []string) (func() error, error) {
	if w == nil || w.c == nil || w.c.Repo == nil {
		return nil, fmt.Errorf("worker not configured")
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no files to lock")
	}
	lock, err := w.c.Repo.AcquireRepositoryLock("buckley edit")
	if err != nil {
		return nil, err
	}
	fail := func(err error) (func() error, error) {
		_ = lock.Release()
		return nil, err
	}
	rels := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, path := range paths {
		rel, err := w.relFor(path)
		if err != nil {
			return fail(err)
		}
		if len(w.targets[rel]) > 0 {
			return fail(fmt.Errorf("%s has explicit entity targets; use LockEdit", rel))
		}
		if seen[rel] {
			continue
		}
		seen[rel] = true
		rels = append(rels, rel)
	}
	slices.Sort(rels)
	claims, err := w.c.ListClaims()
	if err != nil {
		return fail(fmt.Errorf("listing claims: %w", err))
	}
	preexisting := make(map[string]bool, len(claims))
	for _, cl := range claims {
		preexisting[cl.EntityKey] = true
	}
	var newly []string
	rollback := func() {
		for _, rel := range newly {
			_ = w.c.ReleaseClaimIfOwned(coord.EntityKeyHash("file:"+rel), w.ID())
		}
	}
	for _, rel := range rels {
		if err := w.claimLocked(rel, nil); err != nil {
			rollback()
			return fail(fmt.Errorf("locking %s: %w", rel, err))
		}
		if !preexisting["file:"+rel] {
			newly = append(newly, rel)
		}
	}
	return lock.Release, nil
}
