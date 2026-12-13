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
	defer r.mu.Unlock()

	staged := append([]stagedWorker(nil), r.staged...)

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
		return receipt, fmt.Errorf("overlay reconciliation conflict on %v", receipt.ConflictFiles)
	}

	if verifyFn != nil && len(combinedChanges) > 0 {
		combined, err := PrepareCombinedSession(r.absRoot, combinedChanges)
		if err != nil {
			receipt.Patch = buildPatch(combinedChanges)
			return receipt, fmt.Errorf("overlay: prepare combined session: %w", err)
		}
		err = verifyFn(ctx, combined, delta)
		_ = combined.Close()
		if err != nil {
			receipt.Patch = buildPatch(combinedChanges)
			return receipt, fmt.Errorf("combined overlay verification failed: %w", err)
		}
	}

	for _, ch := range combinedChanges {
		rel := stripDeclSuffix(ch.RelPath)
		target := joinRel(r.absRoot, rel)
		if ch.Deleted {
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				return receipt, fmt.Errorf("overlay: promote delete %q: %w", rel, err)
			}
			receipt.PromotedFiles = append(receipt.PromotedFiles, rel)
			continue
		}
		dir := filepath.Dir(target)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return receipt, fmt.Errorf("overlay: promote mkdir %q: %w", rel, err)
		}
		mode := ch.AfterMode.Perm()
		if mode == 0 {
			mode = 0o644
		}
		tmpFile, err := os.CreateTemp(dir, ".buckley-promote-*")
		if err != nil {
			return receipt, fmt.Errorf("overlay: promote create temp %q: %w", rel, err)
		}
		tmpPath := tmpFile.Name()
		if _, err := tmpFile.Write(ch.After); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			return receipt, fmt.Errorf("overlay: promote write %q: %w", rel, err)
		}
		if err := tmpFile.Close(); err != nil {
			_ = os.Remove(tmpPath)
			return receipt, fmt.Errorf("overlay: promote close %q: %w", rel, err)
		}
		if err := os.Chmod(tmpPath, mode); err != nil {
			_ = os.Remove(tmpPath)
			return receipt, fmt.Errorf("overlay: promote chmod %q: %w", rel, err)
		}
		if err := os.Rename(tmpPath, target); err != nil {
			_ = os.Remove(tmpPath)
			return receipt, fmt.Errorf("overlay: promote rename %q: %w", rel, err)
		}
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
