package overlay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/odvcencio/graft/pkg/merge"

	"m31labs.dev/buckley/internal/textdiff"
)

type stagedWorker struct {
	workerID  string
	dependsOn []string
	backend   BackendKind
	changes   []FileChange
}

// Reconciler stages per-worker file changes and reconciles them into a
// single batch before promoting the result to the live workdir.
type Reconciler struct {
	absRoot           string
	mu                sync.Mutex
	backends          []BackendKind
	staged            []stagedWorker
	stagedWorkerCount int
}

// NewReconciler creates a Reconciler rooted at workDir.
func NewReconciler(workDir string) (*Reconciler, error) {
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return nil, err
	}
	return &Reconciler{absRoot: absRoot}, nil
}

// Stage records a worker's changes for a later batch commit.
func (r *Reconciler) Stage(workerID string, backend BackendKind, changes []FileChange) error {
	return r.StageWithDeps(workerID, nil, backend, changes)
}

// StageWithDeps records a worker's changes for a later batch commit,
// noting the workers this worker depends on. Dependencies are
// deduplicated (trimmed, non-empty, excluding the worker itself)
// while preserving order.
func (r *Reconciler) StageWithDeps(workerID string, dependsOn []string, backend BackendKind, changes []FileChange) error {
	if r == nil {
		return fmt.Errorf("overlay: nil reconciler")
	}

	seenDeps := make(map[string]bool, len(dependsOn))
	var deps []string
	self := strings.TrimSpace(workerID)
	for _, dep := range dependsOn {
		dep = strings.TrimSpace(dep)
		if dep == "" || dep == self || dep == workerID || seenDeps[dep] {
			continue
		}
		seenDeps[dep] = true
		deps = append(deps, dep)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for _, ch := range changes {
		if err := ValidateRelPath(stripDeclSuffix(ch.RelPath)); err != nil {
			return fmt.Errorf("overlay: invalid staged path %q: %w", ch.RelPath, err)
		}
	}

	copied := make([]FileChange, len(changes))
	for i, ch := range changes {
		cp := ch
		cp.RelPath = stripDeclSuffix(ch.RelPath)
		cp.Base = slices.Clone(ch.Base)
		cp.After = slices.Clone(ch.After)
		copied[i] = cp
	}

	r.staged = append(r.staged, stagedWorker{
		workerID:  workerID,
		dependsOn: deps,
		backend:   backend,
		changes:   copied,
	})
	if len(changes) > 0 {
		r.stagedWorkerCount++
	}
	if backend != "" {
		r.backends = append(r.backends, backend)
	}
	return nil
}

// StagedWorkerCount returns how many workers have staged changes.
func (r *Reconciler) StagedWorkerCount() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stagedWorkerCount
}

// DiscardWorker removes any staged entries for workerID and decrements the
// staged worker count accordingly.
func (r *Reconciler) DiscardWorker(workerID string) bool {
	if r == nil || strings.TrimSpace(workerID) == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	removed := false
	kept := r.staged[:0]
	for _, sw := range r.staged {
		if sw.workerID == workerID {
			removed = true
			if len(sw.changes) > 0 && r.stagedWorkerCount > 0 {
				r.stagedWorkerCount--
			}
			continue
		}
		kept = append(kept, sw)
	}
	if !removed {
		return false
	}
	r.staged = kept
	return true
}

// ExportStagedChanges reconciles either the specified workers (+ transitive
// dependencies) or all staged workers when workerIDs is empty into a sorted
// slice of FileChange values suitable for snapshots or resume.
func (r *Reconciler) ExportStagedChanges(workerIDs []string) ([]FileChange, error) {
	if r == nil {
		return nil, fmt.Errorf("overlay: nil reconciler")
	}
	if len(workerIDs) > 0 {
		return r.SeedChangesForWorkers(workerIDs)
	}
	r.mu.Lock()
	staged := append([]stagedWorker(nil), r.staged...)
	r.mu.Unlock()
	if len(staged) == 0 {
		return nil, nil
	}
	accByRel, _, conflicts := reconcileStagedWorkers(staged)
	if len(conflicts) > 0 {
		keys := make([]string, 0, len(conflicts))
		for rel := range conflicts {
			keys = append(keys, rel)
		}
		sort.Strings(keys)
		return nil, fmt.Errorf("overlay: conflicting staged changes in %s", strings.Join(keys, ", "))
	}
	keys := make([]string, 0, len(accByRel))
	for rel := range accByRel {
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	out := make([]FileChange, 0, len(keys))
	for _, rel := range keys {
		ch := accByRel[rel]
		ch.RelPath = rel
		ch.Base = slices.Clone(ch.Base)
		ch.After = slices.Clone(ch.After)
		out = append(out, ch)
	}
	return out, nil
}

// ImportStagedChanges restores pre-staged changes (for example from a resume snapshot).
func (r *Reconciler) ImportStagedChanges(workerID string, dependsOn []string, changes []FileChange) error {
	return r.StageWithDeps(workerID, dependsOn, BackendSnapshotDir, changes)
}

// PromoteSingle promotes the changes from a single session without
// combined-overlay verification.
func (r *Reconciler) PromoteSingle(workerID string, s *Session) (OverlayReceipt, error) {
	if r == nil {
		return OverlayReceipt{}, fmt.Errorf("overlay: nil reconciler")
	}
	changes, err := s.Changes()
	if err != nil {
		return OverlayReceipt{}, err
	}
	fresh, err := NewReconciler(r.absRoot)
	if err != nil {
		return OverlayReceipt{}, err
	}
	backend := s.Backend()
	if err := fresh.Stage(workerID, backend, changes); err != nil {
		return OverlayReceipt{}, err
	}
	return fresh.CommitBatch(context.Background(), nil)
}

func reconcileStagedWorkers(staged []stagedWorker) (accByRel map[string]FileChange, merged map[string]bool, conflicts map[string]bool) {
	accByRel = make(map[string]FileChange)
	merged = make(map[string]bool)
	conflicts = make(map[string]bool)
	if len(staged) == 0 {
		return accByRel, merged, conflicts
	}

	indexByID := map[string]int{}
	for i, sw := range staged {
		if _, ok := indexByID[sw.workerID]; !ok {
			indexByID[sw.workerID] = i
		}
	}

	ancestors := map[string]map[string]bool{}
	for _, sw := range staged {
		set, ok := ancestors[sw.workerID]
		if !ok {
			set = map[string]bool{}
			ancestors[sw.workerID] = set
		}
		processed := map[string]bool{}
		stack := append([]string(nil), sw.dependsOn...)
		for len(stack) > 0 {
			dep := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if dep == sw.workerID || processed[dep] {
				continue
			}
			processed[dep] = true
			idx, ok := indexByID[dep]
			if !ok {
				continue
			}
			set[dep] = true
			stack = append(stack, staged[idx].dependsOn...)
		}
	}

	indegree := make([]int, len(staged))
	dependents := make([][]int, len(staged))
	for i, sw := range staged {
		seenDepIdx := map[int]bool{}
		for _, dep := range sw.dependsOn {
			depIdx, ok := indexByID[dep]
			if !ok || depIdx == i || seenDepIdx[depIdx] {
				continue
			}
			seenDepIdx[depIdx] = true
			dependents[depIdx] = append(dependents[depIdx], i)
			indegree[i]++
		}
	}
	order := make([]int, 0, len(staged))
	emitted := make([]bool, len(staged))
	for len(order) < len(staged) {
		nextIdx := -1
		for i := range staged {
			if !emitted[i] && indegree[i] == 0 {
				nextIdx = i
				break
			}
		}
		if nextIdx < 0 {
			for i := range staged {
				if !emitted[i] {
					order = append(order, i)
					emitted[i] = true
				}
			}
			break
		}
		emitted[nextIdx] = true
		order = append(order, nextIdx)
		for _, dependent := range dependents[nextIdx] {
			indegree[dependent]--
		}
	}

	type fileAcc struct {
		change FileChange
		owners map[string]bool
	}
	accMap := map[string]*fileAcc{}

	for _, idx := range order {
		sw := staged[idx]
		for _, next := range sw.changes {
			rel := stripDeclSuffix(next.RelPath)
			acc, ok := accMap[rel]
			if !ok {
				cp := next
				cp.RelPath = rel
				cp.Base = slices.Clone(next.Base)
				cp.After = slices.Clone(next.After)
				accMap[rel] = &fileAcc{change: cp, owners: map[string]bool{sw.workerID: true}}
				continue
			}
			allAncestors := len(acc.owners) > 0
			for owner := range acc.owners {
				if !ancestors[sw.workerID][owner] {
					allAncestors = false
					break
				}
			}
			if allAncestors {
				if !acc.change.BaseExists && next.Deleted {
					delete(accMap, rel)
					delete(merged, rel)
					delete(conflicts, rel)
					continue
				}
				acc.change.After = slices.Clone(next.After)
				acc.change.AfterMode = next.AfterMode
				acc.change.Deleted = next.Deleted
				acc.owners = map[string]bool{sw.workerID: true}
				continue
			}
			if acc.change.Deleted || next.Deleted {
				if acc.change.Deleted && next.Deleted {
					continue
				}
				conflicts[rel] = true
				continue
			}
			if bytes.Equal(acc.change.After, next.After) && acc.change.AfterMode == next.AfterMode {
				continue
			}
			var mergeBase []byte
			if next.BaseExists {
				mergeBase = next.Base
			} else if acc.change.BaseExists {
				mergeBase = acc.change.Base
			} else {
				mergeBase = nil
			}
			res, err := merge.MergeFiles(rel, mergeBase, acc.change.After, next.After)
			if err != nil || res == nil || res.HasConflicts {
				conflicts[rel] = true
				continue
			}
			acc.change.After = res.Merged
			acc.owners[sw.workerID] = true
			merged[rel] = true
		}
	}

	for rel, acc := range accMap {
		cp := acc.change
		cp.RelPath = rel
		cp.Base = slices.Clone(acc.change.Base)
		cp.After = slices.Clone(acc.change.After)
		accByRel[rel] = cp
	}
	return accByRel, merged, conflicts
}

// SeedChangesForWorkers returns the combined staged changes for the
// given workers plus their transitive dependencies, reconciled into
// a sorted set of file changes suitable for seeding a downstream
// worker. It returns an error if upstream changes conflict.
func (r *Reconciler) SeedChangesForWorkers(workerIDs []string) ([]FileChange, error) {
	if len(workerIDs) == 0 {
		return nil, nil
	}
	if r == nil {
		return nil, fmt.Errorf("overlay: nil reconciler")
	}
	r.mu.Lock()
	staged := append([]stagedWorker(nil), r.staged...)
	r.mu.Unlock()

	indexByID := map[string]int{}
	for i, sw := range staged {
		if _, ok := indexByID[sw.workerID]; !ok {
			indexByID[sw.workerID] = i
		}
	}

	needed := map[string]bool{}
	stack := make([]string, 0, len(workerIDs))
	for _, id := range workerIDs {
		id = strings.TrimSpace(id)
		if id == "" || needed[id] {
			continue
		}
		needed[id] = true
		stack = append(stack, id)
	}
	processed := map[string]bool{}
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if processed[id] {
			continue
		}
		processed[id] = true
		idx, ok := indexByID[id]
		if !ok {
			continue
		}
		for _, dep := range staged[idx].dependsOn {
			if !needed[dep] {
				needed[dep] = true
				stack = append(stack, dep)
			}
		}
	}

	subset := make([]stagedWorker, 0, len(staged))
	for _, sw := range staged {
		if needed[sw.workerID] {
			subset = append(subset, sw)
		}
	}

	accByRel, _, conflicts := reconcileStagedWorkers(subset)
	if len(conflicts) > 0 {
		keys := make([]string, 0, len(conflicts))
		for rel := range conflicts {
			keys = append(keys, rel)
		}
		sort.Strings(keys)
		return nil, fmt.Errorf("overlay: conflicting upstream changes in %s", strings.Join(keys, ", "))
	}

	keys := make([]string, 0, len(accByRel))
	for rel := range accByRel {
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	out := make([]FileChange, 0, len(keys))
	for _, rel := range keys {
		ch := accByRel[rel]
		ch.RelPath = rel
		ch.Base = slices.Clone(ch.Base)
		ch.After = slices.Clone(ch.After)
		out = append(out, ch)
	}
	return out, nil
}

// CommitBatch merges all staged changes, checks the live workdir for
// drift, optionally verifies the combined overlay, and atomically
// promotes the result. On conflict or verification failure the live
// workdir is left untouched and the receipt carries a patch.
func (r *Reconciler) CommitBatch(ctx context.Context, verifyFn func(ctx context.Context, combined *Session, delta StructuralDelta) error) (OverlayReceipt, error) {
	if r == nil {
		return OverlayReceipt{}, fmt.Errorf("overlay: nil reconciler")
	}
	r.mu.Lock()
	staged := append([]stagedWorker(nil), r.staged...)
	r.mu.Unlock()
	return r.commitStagedUnlocked(ctx, staged, verifyFn)
}

// BisectResult describes the outcome of CommitWithBisect, separating the
// passing subset promoted to disk from isolated failing workers.
type BisectResult struct {
	Receipt          OverlayReceipt
	CommittedWorkers []string
	CulpritWorkers   []string
	Bisected         bool
}

// CommitSelected merges and promotes only the staged workers present in allowedWorkerIDs.
func (r *Reconciler) CommitSelected(ctx context.Context, allowedWorkerIDs map[string]bool, verifyFn func(ctx context.Context, combined *Session, delta StructuralDelta) error) (OverlayReceipt, error) {
	if r == nil {
		return OverlayReceipt{}, fmt.Errorf("overlay: nil reconciler")
	}
	r.mu.Lock()
	var staged []stagedWorker
	for _, sw := range r.staged {
		if allowedWorkerIDs[sw.workerID] {
			staged = append(staged, sw)
		}
	}
	r.mu.Unlock()
	return r.commitStagedUnlocked(ctx, staged, verifyFn)
}

// CommitWithBisect attempts CommitBatch first; if combined verification or
// reconciliation fails with multiple staged workers, it binary-searches the
// failing subset to isolate CulpritWorkers and commits the remaining passing
// workers via CommitSelected.
func (r *Reconciler) CommitWithBisect(ctx context.Context, verifyFn func(ctx context.Context, combined *Session, delta StructuralDelta) error) (BisectResult, error) {
	if r == nil {
		return BisectResult{}, fmt.Errorf("overlay: nil reconciler")
	}

	r.mu.Lock()
	ordered := orderedStagedWorkers(append([]stagedWorker(nil), r.staged...))
	ids := make([]string, 0, len(ordered))
	for _, sw := range ordered {
		ids = append(ids, sw.workerID)
	}
	r.mu.Unlock()

	receipt, err := r.CommitBatch(ctx, verifyFn)
	if err == nil {
		return BisectResult{
			Receipt:          receipt,
			CommittedWorkers: ids,
		}, nil
	}
	if len(ids) <= 1 {
		return BisectResult{
			Receipt:        receipt,
			CulpritWorkers: ids,
		}, err
	}

	checkSubset := func(cand []string) error {
		if len(cand) == 0 {
			return nil
		}
		allowed := make(map[string]bool, len(cand))
		for _, id := range cand {
			allowed[id] = true
		}
		r.mu.Lock()
		var sub []stagedWorker
		for _, sw := range r.staged {
			if allowed[sw.workerID] {
				sub = append(sub, sw)
			}
		}
		combinedChanges, subReceipt, _, prepErr := r.prepareStagedLocked(ctx, sub, nil)
		r.mu.Unlock()
		if prepErr != nil {
			return prepErr
		}
		if len(subReceipt.ConflictFiles) > 0 {
			return fmt.Errorf("overlay reconciliation conflict on %v", subReceipt.ConflictFiles)
		}
		if verifyFn != nil && len(combinedChanges) > 0 {
			delta, _ := AnalyzeChanges(r.absRoot, combinedChanges)
			combined, cerr := PrepareCombinedSession(r.absRoot, combinedChanges)
			if cerr != nil {
				return fmt.Errorf("overlay: prepare combined session: %w", cerr)
			}
			verr := func() error {
				defer func() { _ = combined.Close() }()
				return verifyFn(ctx, combined, delta)
			}()
			if verr != nil {
				return verr
			}
		}
		return nil
	}

	var isolate func(goodPrefix, failing []string) (string, bool)
	isolate = func(goodPrefix, failing []string) (string, bool) {
		if len(failing) == 0 {
			return "", false
		}
		if len(failing) == 1 {
			return failing[0], true
		}
		mid := len(failing) / 2
		left := failing[:mid]
		right := failing[mid:]
		probe := append(append([]string(nil), goodPrefix...), left...)
		if checkSubset(probe) != nil {
			return isolate(goodPrefix, left)
		}
		nextGood := append(append([]string(nil), goodPrefix...), left...)
		return isolate(nextGood, right)
	}

	remaining := slices.Clone(ids)
	var culprits []string
	for len(remaining) > 0 && checkSubset(remaining) != nil {
		culprit, ok := isolate(nil, remaining)
		if !ok {
			break
		}
		culprits = append(culprits, culprit)
		next := make([]string, 0, len(remaining)-1)
		for _, id := range remaining {
			if id != culprit {
				next = append(next, id)
			}
		}
		remaining = next
	}

	if len(remaining) == 0 {
		return BisectResult{
			Receipt:        receipt,
			CulpritWorkers: culprits,
			Bisected:       true,
		}, err
	}

	allowed := make(map[string]bool, len(remaining))
	for _, id := range remaining {
		allowed[id] = true
	}
	selReceipt, selErr := r.CommitSelected(ctx, allowed, verifyFn)
	if selErr != nil {
		return BisectResult{
			Receipt:        selReceipt,
			CulpritWorkers: culprits,
			Bisected:       true,
		}, selErr
	}
	return BisectResult{
		Receipt:          selReceipt,
		CommittedWorkers: remaining,
		CulpritWorkers:   culprits,
		Bisected:         true,
	}, nil
}

// PrepareRepairChanges reconciles staged changes and synthesizes explicit conflict
// markers for any file that has conflicting worker edits or live-disk drift so
// a combined-overlay repair worker can resolve them cleanly.
func (r *Reconciler) PrepareRepairChanges() (changes []FileChange, conflictFiles []string, err error) {
	if r == nil {
		return nil, nil, fmt.Errorf("overlay: nil reconciler")
	}
	r.mu.Lock()
	staged := append([]stagedWorker(nil), r.staged...)
	r.mu.Unlock()

	accByRel, _, conflicts := reconcileStagedWorkers(staged)

	// Recompute explicit conflict-marked content for conflicted staged files.
	if len(conflicts) > 0 {
		ordered := orderedStagedWorkers(staged)
		ancestors := stagedWorkerAncestors(staged)
		type repairAcc struct {
			change FileChange
			owners map[string]bool
			owner  string
		}
		byRel := map[string]*repairAcc{}
		for _, sw := range ordered {
			for _, next := range sw.changes {
				rel := stripDeclSuffix(next.RelPath)
				if !conflicts[rel] {
					continue
				}
				acc, ok := byRel[rel]
				if !ok {
					cp := next
					cp.RelPath = rel
					cp.Base = slices.Clone(next.Base)
					cp.After = slices.Clone(next.After)
					byRel[rel] = &repairAcc{change: cp, owners: map[string]bool{sw.workerID: true}, owner: sw.workerID}
					continue
				}
				allAncestors := len(acc.owners) > 0
				for owner := range acc.owners {
					if !ancestors[sw.workerID][owner] {
						allAncestors = false
						break
					}
				}
				if allAncestors {
					acc.change.After = slices.Clone(next.After)
					acc.change.AfterMode = next.AfterMode
					acc.change.Deleted = next.Deleted
					acc.owners = map[string]bool{sw.workerID: true}
					acc.owner = sw.workerID
					continue
				}
				marked := formatConflictMarkers(acc.owner, acc.change.After, acc.change.Deleted, sw.workerID, next.After, next.Deleted)
				acc.change.After = marked
				acc.change.Deleted = false
				acc.owners[sw.workerID] = true
				acc.owner = acc.owner + "+" + sw.workerID
			}
		}
		for rel, ra := range byRel {
			accByRel[rel] = ra.change
		}
	}

	// Check live-disk drift against repair candidates too.
	for rel, acc := range accByRel {
		target := joinRel(r.absRoot, rel)
		liveBytes, liveErr := os.ReadFile(target)
		liveExists := liveErr == nil
		if liveErr != nil && !os.IsNotExist(liveErr) {
			conflicts[rel] = true
			continue
		}
		if liveExists && !acc.BaseExists {
			conflicts[rel] = true
			acc.After = formatConflictMarkers("disk", liveBytes, false, "staged", acc.After, acc.Deleted)
			acc.Base = liveBytes
			acc.BaseExists = true
			acc.Deleted = false
			accByRel[rel] = acc
			continue
		}
		if !liveExists && acc.BaseExists && !acc.Deleted {
			conflicts[rel] = true
			acc.Base = nil
			acc.BaseExists = false
			accByRel[rel] = acc
			continue
		}
		if liveExists && acc.BaseExists && !bytes.Equal(liveBytes, acc.Base) {
			if acc.Deleted {
				conflicts[rel] = true
				acc.After = formatConflictMarkers("disk", liveBytes, false, "staged", nil, true)
				acc.Base = liveBytes
				acc.Deleted = false
				accByRel[rel] = acc
				continue
			}
			res, merr := merge.MergeFiles(rel, acc.Base, liveBytes, acc.After)
			if merr != nil || res == nil || res.HasConflicts {
				conflicts[rel] = true
				acc.After = formatConflictMarkers("disk", liveBytes, false, "staged", acc.After, false)
				acc.Base = liveBytes
				accByRel[rel] = acc
				continue
			}
			acc.After = res.Merged
			acc.Base = liveBytes
			accByRel[rel] = acc
		}
	}

	keys := make([]string, 0, len(accByRel))
	for rel := range accByRel {
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	changes = make([]FileChange, 0, len(keys))
	for _, rel := range keys {
		ch := accByRel[rel]
		ch.RelPath = rel
		ch.Base = slices.Clone(ch.Base)
		ch.After = slices.Clone(ch.After)
		changes = append(changes, ch)
	}
	for rel := range conflicts {
		conflictFiles = append(conflictFiles, rel)
	}
	sort.Strings(conflictFiles)
	return changes, conflictFiles, nil
}

// ReplaceAllStaged replaces all currently staged workers with a single
// reconciled/repaired change set so a subsequent CommitBatch promotes it cleanly.
func (r *Reconciler) ReplaceAllStaged(workerID string, changes []FileChange) error {
	if r == nil {
		return fmt.Errorf("overlay: nil reconciler")
	}
	copied := make([]FileChange, len(changes))
	for i, ch := range changes {
		rel := stripDeclSuffix(ch.RelPath)
		if err := ValidateRelPath(rel); err != nil {
			return fmt.Errorf("overlay: invalid repair path %q: %w", ch.RelPath, err)
		}
		cp := ch
		cp.RelPath = rel
		cp.Base = slices.Clone(ch.Base)
		cp.After = slices.Clone(ch.After)
		copied[i] = cp
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.staged = []stagedWorker{{
		workerID: workerID,
		backend:  BackendSnapshotDir,
		changes:  copied,
	}}
	r.backends = []BackendKind{BackendSnapshotDir}
	if len(copied) > 0 {
		r.stagedWorkerCount = 1
	} else {
		r.stagedWorkerCount = 0
	}
	return nil
}

func formatConflictMarkers(leftLabel string, left []byte, leftDeleted bool, rightLabel string, right []byte, rightDeleted bool) []byte {
	leftText := string(left)
	if leftDeleted {
		leftText = "[DELETED BY " + leftLabel + "]\n"
	} else if leftText != "" && !strings.HasSuffix(leftText, "\n") {
		leftText += "\n"
	}
	rightText := string(right)
	if rightDeleted {
		rightText = "[DELETED BY " + rightLabel + "]\n"
	} else if rightText != "" && !strings.HasSuffix(rightText, "\n") {
		rightText += "\n"
	}
	return []byte(fmt.Sprintf("<<<<<<< %s\n%s=======\n%s>>>>>>> %s\n", leftLabel, leftText, rightText, rightLabel))
}

func stagedWorkerAncestors(staged []stagedWorker) map[string]map[string]bool {
	indexByID := map[string]int{}
	for i, sw := range staged {
		if _, ok := indexByID[sw.workerID]; !ok {
			indexByID[sw.workerID] = i
		}
	}
	ancestors := map[string]map[string]bool{}
	for _, sw := range staged {
		set, ok := ancestors[sw.workerID]
		if !ok {
			set = map[string]bool{}
			ancestors[sw.workerID] = set
		}
		processed := map[string]bool{}
		stack := append([]string(nil), sw.dependsOn...)
		for len(stack) > 0 {
			dep := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if dep == sw.workerID || processed[dep] {
				continue
			}
			processed[dep] = true
			idx, ok := indexByID[dep]
			if !ok {
				continue
			}
			set[dep] = true
			stack = append(stack, staged[idx].dependsOn...)
		}
	}
	return ancestors
}

func orderedStagedWorkers(staged []stagedWorker) []stagedWorker {
	if len(staged) <= 1 {
		return staged
	}
	indexByID := map[string]int{}
	for i, sw := range staged {
		if _, ok := indexByID[sw.workerID]; !ok {
			indexByID[sw.workerID] = i
		}
	}
	indegree := make([]int, len(staged))
	dependents := make([][]int, len(staged))
	for i, sw := range staged {
		seenDepIdx := map[int]bool{}
		for _, dep := range sw.dependsOn {
			depIdx, ok := indexByID[dep]
			if !ok || depIdx == i || seenDepIdx[depIdx] {
				continue
			}
			seenDepIdx[depIdx] = true
			dependents[depIdx] = append(dependents[depIdx], i)
			indegree[i]++
		}
	}
	order := make([]int, 0, len(staged))
	emitted := make([]bool, len(staged))
	for len(order) < len(staged) {
		nextIdx := -1
		for i := range staged {
			if !emitted[i] && indegree[i] == 0 {
				nextIdx = i
				break
			}
		}
		if nextIdx < 0 {
			for i := range staged {
				if !emitted[i] {
					order = append(order, i)
					emitted[i] = true
				}
			}
			break
		}
		emitted[nextIdx] = true
		order = append(order, nextIdx)
		for _, dependent := range dependents[nextIdx] {
			indegree[dependent]--
		}
	}
	out := make([]stagedWorker, len(order))
	for i, idx := range order {
		out[i] = staged[idx]
	}
	return out
}

func (r *Reconciler) prepareStagedLocked(ctx context.Context, staged []stagedWorker, verifyFn func(ctx context.Context, combined *Session, delta StructuralDelta) error) ([]FileChange, OverlayReceipt, StructuralDelta, error) {
	backendName := string(BackendBwrapDirs)
	if len(r.backends) > 0 {
		uniform := true
		for _, b := range r.backends[1:] {
			if b != r.backends[0] {
				uniform = false
				break
			}
		}
		if uniform {
			backendName = string(r.backends[0])
		}
	}

	receipt := OverlayReceipt{Backend: backendName}

	accByRel, merged, conflicts := reconcileStagedWorkers(staged)

	// Live-disk drift detection.
	for rel, acc := range accByRel {
		target := joinRel(r.absRoot, rel)
		liveBytes, liveErr := os.ReadFile(target)
		liveExists := liveErr == nil
		if liveErr != nil && !os.IsNotExist(liveErr) {
			conflicts[rel] = true
			continue
		}
		if liveExists && !acc.BaseExists {
			conflicts[rel] = true
			continue
		}
		if !liveExists && acc.BaseExists && !acc.Deleted {
			conflicts[rel] = true
			continue
		}
		if liveExists && acc.BaseExists && !bytes.Equal(liveBytes, acc.Base) {
			if acc.Deleted {
				conflicts[rel] = true
				continue
			}
			res, err := merge.MergeFiles(rel, acc.Base, liveBytes, acc.After)
			if err != nil || res == nil || res.HasConflicts {
				conflicts[rel] = true
				continue
			}
			acc.After = res.Merged
			acc.Base = liveBytes
			accByRel[rel] = acc
			merged[rel] = true
		}
	}

	for rel := range merged {
		receipt.MergedFiles = append(receipt.MergedFiles, rel)
	}
	for rel := range conflicts {
		receipt.ConflictFiles = append(receipt.ConflictFiles, rel)
	}
	sort.Strings(receipt.MergedFiles)
	sort.Strings(receipt.ConflictFiles)

	combinedChanges := make([]FileChange, 0, len(accByRel))
	for _, ch := range accByRel {
		combinedChanges = append(combinedChanges, ch)
	}
	sort.Slice(combinedChanges, func(i, j int) bool {
		return combinedChanges[i].RelPath < combinedChanges[j].RelPath
	})

	var delta StructuralDelta
	if len(combinedChanges) > 0 {
		delta, _ = AnalyzeChanges(r.absRoot, combinedChanges)
		receipt.SignatureChanged = delta.SignatureChanged
		receipt.ImpactedFiles = delta.ImpactedFiles
		receipt.SuggestedTests = delta.SuggestedTests
	}

	if len(receipt.ConflictFiles) > 0 {
		receipt.Patch = buildPatch(combinedChanges)
		return combinedChanges, receipt, delta, fmt.Errorf("overlay reconciliation conflict on %v", receipt.ConflictFiles)
	}

	if verifyFn != nil && len(combinedChanges) > 0 {
		combined, err := PrepareCombinedSession(r.absRoot, combinedChanges)
		if err != nil {
			receipt.Patch = buildPatch(combinedChanges)
			return combinedChanges, receipt, delta, fmt.Errorf("overlay: prepare combined session: %w", err)
		}
		err = func() error {
			defer func() { _ = combined.Close() }()
			return verifyFn(ctx, combined, delta)
		}()
		if err != nil {
			receipt.Patch = buildPatch(combinedChanges)
			return combinedChanges, receipt, delta, fmt.Errorf("combined overlay verification failed: %w", err)
		}
	}
	return combinedChanges, receipt, delta, nil
}

func (r *Reconciler) commitStagedUnlocked(ctx context.Context, staged []stagedWorker, verifyFn func(ctx context.Context, combined *Session, delta StructuralDelta) error) (OverlayReceipt, error) {
	r.mu.Lock()
	combinedChanges, receipt, delta, err := r.prepareStagedLocked(ctx, staged, nil)
	r.mu.Unlock()
	if err != nil {
		return receipt, err
	}
	if verifyFn != nil && len(combinedChanges) > 0 {
		combined, err := PrepareCombinedSession(r.absRoot, combinedChanges)
		if err != nil {
			receipt.Patch = buildPatch(combinedChanges)
			return receipt, fmt.Errorf("overlay: prepare combined session: %w", err)
		}
		err = func() error {
			defer func() { _ = combined.Close() }()
			return verifyFn(ctx, combined, delta)
		}()
		if err != nil {
			receipt.Patch = buildPatch(combinedChanges)
			return receipt, fmt.Errorf("combined overlay verification failed: %w", err)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.promoteCombinedChangesLocked(combinedChanges, receipt)
}

func (r *Reconciler) promoteCombinedChangesLocked(combinedChanges []FileChange, receipt OverlayReceipt) (OverlayReceipt, error) {
	type promoteBackup struct {
		target  string
		existed bool
		data    []byte
		mode    os.FileMode
	}
	backups := make([]promoteBackup, 0, len(combinedChanges))
	rollback := func() {
		for i := len(backups) - 1; i >= 0; i-- {
			b := backups[i]
			if !b.existed {
				_ = os.Remove(b.target)
				continue
			}
			_ = os.MkdirAll(filepath.Dir(b.target), 0o755)
			_ = os.WriteFile(b.target, b.data, b.mode)
		}
	}

	for _, ch := range combinedChanges {
		rel := stripDeclSuffix(ch.RelPath)
		target := joinRel(r.absRoot, rel)
		if err := ensureConfinedHostTarget(r.absRoot, target); err != nil {
			rollback()
			receipt.PromotedFiles = nil
			return receipt, err
		}
		var b promoteBackup
		b.target = target
		if info, serr := os.Lstat(target); serr == nil {
			if data, rerr := os.ReadFile(target); rerr == nil {
				b.existed = true
				b.data = data
				b.mode = info.Mode().Perm()
				if b.mode == 0 {
					b.mode = 0o644
				}
			}
		}

		if ch.Deleted {
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				rollback()
				receipt.PromotedFiles = nil
				return receipt, fmt.Errorf("overlay: promote delete %q: %w", rel, err)
			}
			backups = append(backups, b)
			receipt.PromotedFiles = append(receipt.PromotedFiles, rel)
			continue
		}
		dir := filepath.Dir(target)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			rollback()
			receipt.PromotedFiles = nil
			return receipt, fmt.Errorf("overlay: promote mkdir %q: %w", rel, err)
		}
		mode := ch.AfterMode.Perm()
		if mode == 0 {
			mode = 0o644
		}
		tmpFile, err := os.CreateTemp(dir, ".buckley-promote-*")
		if err != nil {
			rollback()
			receipt.PromotedFiles = nil
			return receipt, fmt.Errorf("overlay: promote create temp %q: %w", rel, err)
		}
		tmpPath := tmpFile.Name()
		if _, err := tmpFile.Write(ch.After); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			rollback()
			receipt.PromotedFiles = nil
			return receipt, fmt.Errorf("overlay: promote write %q: %w", rel, err)
		}
		if err := tmpFile.Close(); err != nil {
			_ = os.Remove(tmpPath)
			rollback()
			receipt.PromotedFiles = nil
			return receipt, fmt.Errorf("overlay: promote close %q: %w", rel, err)
		}
		if err := os.Chmod(tmpPath, mode); err != nil {
			_ = os.Remove(tmpPath)
			rollback()
			receipt.PromotedFiles = nil
			return receipt, fmt.Errorf("overlay: promote chmod %q: %w", rel, err)
		}
		if err := os.Rename(tmpPath, target); err != nil {
			_ = os.Remove(tmpPath)
			rollback()
			receipt.PromotedFiles = nil
			return receipt, fmt.Errorf("overlay: promote rename %q: %w", rel, err)
		}
		backups = append(backups, b)
		receipt.PromotedFiles = append(receipt.PromotedFiles, rel)
	}
	sort.Strings(receipt.PromotedFiles)

	return receipt, nil
}

func buildPatch(changes []FileChange) string {
	var b strings.Builder
	for _, ch := range changes {
		patch := textdiff.Unified(ch.RelPath, string(ch.Base), string(ch.After))
		if patch == "" {
			continue
		}
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteString("\n")
		}
		b.WriteString(patch)
		if !strings.HasSuffix(patch, "\n") {
			b.WriteString("\n")
		}
	}
	return b.String()
}
