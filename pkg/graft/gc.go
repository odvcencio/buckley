package graft

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/odvcencio/graft/pkg/coord"
	"github.com/odvcencio/graft/pkg/object"
	"github.com/odvcencio/graft/pkg/repo"
)

const (
	coordAutoGCInterval      = 10 * time.Minute
	coordStaleTempMaxAge     = 1 * time.Hour
	coordLooseObjectGraceAge = 1 * time.Hour
	coordIdleRemoveGrace     = 30 * time.Second
	coordIdleDryRunFloor     = 64 * 1024
	coordIdleResidualBytes   = 16 * 1024
)

// PruneReport summarizes Graft coordination cache reclamation.
type PruneReport struct {
	ReposScanned        int   `json:"repos_scanned"`
	ReposCompacted      int   `json:"repos_compacted"`
	ReposReset          int   `json:"repos_reset"`
	ReposRemoved        int   `json:"repos_removed"`
	StaleAgentsRemoved  int   `json:"stale_agents_removed"`
	DeadFeedRefsRemoved int   `json:"dead_feed_refs_removed"`
	TempDirsRemoved     int   `json:"temp_dirs_removed"`
	BytesReclaimed      int64 `json:"bytes_reclaimed"`
	DryRun              bool  `json:"dry_run"`
}

func defaultCoordCacheBaseDir() (string, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("finding user cache directory: %w", err)
	}
	return filepath.Join(cacheDir, "buckley", "coord"), nil
}

// PruneAllCoordinationRepos compacts or resets stale Buckley-managed Graft
// backing repositories under cacheBaseDir (default ~/.cache/buckley/coord).
// Native workspace .graft repositories are never touched.
func PruneAllCoordinationRepos(cacheBaseDir string, dryRun bool) (PruneReport, error) {
	report := PruneReport{DryRun: dryRun}
	base := strings.TrimSpace(cacheBaseDir)
	if base == "" {
		var err error
		base, err = defaultCoordCacheBaseDir()
		if err != nil {
			return report, err
		}
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return report, nil
		}
		return report, fmt.Errorf("reading coord cache dir %q: %w", base, err)
	}

	now := time.Now()
	for _, entry := range entries {
		name := entry.Name()
		fullPath := filepath.Join(base, name)
		info, lerr := os.Lstat(fullPath)
		if lerr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if strings.HasPrefix(name, ".tmp-") {
			if now.Sub(info.ModTime()) >= coordStaleTempMaxAge {
				bytes := dirSizeBytes(fullPath)
				if !dryRun {
					if rerr := os.RemoveAll(fullPath); rerr != nil {
						return report, fmt.Errorf("removing stale temp coord dir %q: %w", fullPath, rerr)
					}
				}
				report.TempDirsRemoved++
				report.BytesReclaimed += bytes
			}
			continue
		}
		if strings.HasPrefix(name, ".") {
			continue
		}
		graftMarker := filepath.Join(fullPath, ".graft")
		if gInfo, gerr := os.Lstat(graftMarker); gerr != nil || !gInfo.IsDir() {
			continue
		}
		report.ReposScanned++
		single, perr := pruneSingleBackingRepo(fullPath, dryRun, true, now)
		if perr != nil {
			return report, perr
		}
		report.ReposCompacted += single.ReposCompacted
		report.ReposReset += single.ReposReset
		report.ReposRemoved += single.ReposRemoved
		report.StaleAgentsRemoved += single.StaleAgentsRemoved
		report.DeadFeedRefsRemoved += single.DeadFeedRefsRemoved
		report.BytesReclaimed += single.BytesReclaimed
	}
	return report, nil
}

func pruneSingleBackingRepo(repoDir string, dryRun, removeIdle bool, now time.Time) (PruneReport, error) {
	report := PruneReport{DryRun: dryRun, ReposScanned: 1}
	preBytes := dirSizeBytes(repoDir)

	r, err := openExactRepo(repoDir)
	if err != nil {
		return report, err
	}
	c := coord.New(r, coord.DefaultConfig)

	if dryRun {
		agents, err := c.ListAgents()
		if err != nil {
			return report, fmt.Errorf("listing graft agents in %q: %w", repoDir, err)
		}
		cutoff := now.UTC().Add(-coord.DefaultConfig.StaleThreshold)
		liveIDs := make(map[string]bool)
		for _, a := range agents {
			if a.HeartbeatAt.Before(cutoff) {
				report.StaleAgentsRemoved++
			} else {
				liveIDs[a.ID] = true
				if san := sanitizeFeedShardID(a.ID); san != "" {
					liveIDs[san] = true
				}
			}
		}
		feedRefs := listCoordFeedRefsSafe(r)
		for shard := range feedRefs {
			if len(liveIDs) == 0 || (!strings.HasPrefix(shard, "_epoch/") && !liveIDs[shard]) {
				report.DeadFeedRefsRemoved++
			}
		}
		claims, err := c.ListClaims()
		if err != nil {
			return report, fmt.Errorf("listing graft claims in %q: %w", repoDir, err)
		}
		liveClaims := 0
		for _, cl := range claims {
			if liveIDs[cl.Agent] {
				liveClaims++
			}
		}
		if len(liveIDs) == 0 && liveClaims == 0 {
			if removeIdle && !hasNonFeedRefs(r) && isIdleBackingRepoRemovable(repoDir, now, coordIdleRemoveGrace) {
				report.ReposRemoved++
				report.BytesReclaimed += preBytes
			} else if preBytes > coordIdleDryRunFloor {
				report.ReposReset++
				report.BytesReclaimed += preBytes - coordIdleResidualBytes
			}
		} else {
			if unreachableLooseBytes(r, now.Add(-coordLooseObjectGraceAge)) > 0 {
				report.ReposCompacted++
			}
		}
		return report, nil
	}

	// Hold the repo lock for stale eviction and live-repo pruning so GC
	// cannot race worker registration/claims in another process. The idle
	// branch below releases this lock before delegating to
	// resetOrRemoveIdleBackingRepo, which acquires the same lock itself
	// (holding it across that call would deadlock on the in-process mutex)
	// and re-checks agents/claims/watches under its own lock. The release
	// func is once-guarded, so the deferred call after an explicit release
	// is a no-op.
	//
	// Capture idle removability before acquiring the repo lock / evicting
	// stale agents: those operations create lock files and delete refs,
	// which freshen the mtimes isIdleBackingRepoRemovable inspects and
	// would wrongly keep an aged idle repo from ever being removed.
	// Liveness is still re-checked under the lock below (and again in
	// resetOrRemoveIdleBackingRepo), so a repo that became active in the
	// meantime is not removed.
	idleRemovable := removeIdle && isIdleBackingRepoRemovable(repoDir, now, coordIdleRemoveGrace)

	release, err := acquireRepoLock(c, repoDir, "buckley coord gc")
	if err != nil {
		return report, fmt.Errorf("locking graft coord repo %q: %w", repoDir, err)
	}
	defer func() { _ = release() }()

	evicted, err := c.GCStaleAgents()
	if err != nil {
		return report, fmt.Errorf("evicting stale graft agents in %q: %w", repoDir, err)
	}
	report.StaleAgentsRemoved = len(evicted)

	liveAgents, err := c.ListAgents()
	if err != nil {
		return report, fmt.Errorf("listing live graft agents in %q: %w", repoDir, err)
	}
	liveIDs := make(map[string]bool, len(liveAgents)*2)
	for _, a := range liveAgents {
		liveIDs[a.ID] = true
		if san := sanitizeFeedShardID(a.ID); san != "" {
			liveIDs[san] = true
		}
	}

	claims, err := c.ListClaims()
	if err != nil {
		return report, fmt.Errorf("listing graft claims in %q: %w", repoDir, err)
	}
	if len(liveAgents) == 0 && len(claims) == 0 {
		removable := idleRemovable
		_ = release()
		removed, reset, feedDeleted, err := resetOrRemoveIdleBackingRepo(r, c, repoDir, removable)
		if err != nil {
			return report, err
		}
		report.DeadFeedRefsRemoved += feedDeleted
		if removed {
			report.ReposRemoved++
			report.BytesReclaimed += preBytes
			return report, nil
		}
		if reset {
			report.ReposReset++
		}
	} else {
		feedRefs := listCoordFeedRefsSafe(r)
		for shard, h := range feedRefs {
			if strings.HasPrefix(shard, "_epoch/") || liveIDs[shard] {
				continue
			}
			if r.DeleteRefCAS("refs/coord/feeds/"+shard, h) == nil {
				report.DeadFeedRefsRemoved++
			}
		}
		if len(liveAgents) > 0 {
			_, _ = c.PruneFeed(64)
		}
		_ = removeGraftLogs(repoDir)
		_, _ = r.GC()
		_ = pruneUnreachableLooseObjects(r, now.Add(-coordLooseObjectGraceAge))
		report.ReposCompacted++
	}

	postBytes := dirSizeBytes(repoDir)
	if preBytes > postBytes {
		report.BytesReclaimed += preBytes - postBytes
	}
	return report, nil
}

func resetOrRemoveIdleBackingRepo(r *repo.Repo, c *coord.Coordinator, repoDir string, removeIdle bool) (removed bool, reset bool, feedDeleted int, err error) {
	release, err := acquireRepoLock(c, repoDir, "buckley coord gc")
	if err != nil {
		return false, false, 0, fmt.Errorf("locking idle coord repo %q: %w", repoDir, err)
	}
	released := false
	unlock := func() {
		if !released {
			released = true
			_ = release()
		}
	}
	defer unlock()

	// Fail closed on any query error: a listing error must never be
	// mistaken for an empty (idle) repo. Query all three listings before
	// any early return so a corrupt claim/watch store errors even when a
	// live agent exists.
	agents, qerr := c.ListAgents()
	if qerr != nil {
		return false, false, 0, fmt.Errorf("listing graft agents in %q: %w", repoDir, qerr)
	}
	claims, qerr := c.ListClaims()
	if qerr != nil {
		return false, false, 0, fmt.Errorf("listing graft claims in %q: %w", repoDir, qerr)
	}
	watches, qerr := c.ListWatches()
	if qerr != nil {
		return false, false, 0, fmt.Errorf("listing graft watches in %q: %w", repoDir, qerr)
	}
	if len(agents) > 0 || len(claims) > 0 || len(watches) > 0 {
		return false, false, 0, nil
	}

	feedRefs := listCoordFeedRefsSafe(r)
	feedDeleted = len(feedRefs)
	feedsDir := filepath.Join(repoDir, ".graft", "refs", "coord", "feeds")
	if rerr := os.RemoveAll(feedsDir); rerr != nil {
		return false, false, 0, fmt.Errorf("removing idle feed refs in %q: %w", repoDir, rerr)
	}

	// Only clear objects or delete repo if zero non-feed refs remain.
	if hasNonFeedRefs(r) {
		_ = removeGraftLogs(repoDir)
		_ = pruneUnreachableLooseObjects(r, time.Now().Add(-coordLooseObjectGraceAge))
		return false, false, feedDeleted, nil
	}

	if removeIdle {
		tombstoneDir, rerr := moveRepoToTombstone(repoDir)
		if rerr != nil {
			return false, false, feedDeleted, fmt.Errorf("moving idle coord repo %q aside: %w", repoDir, rerr)
		}
		unlock()
		if rerr := os.RemoveAll(tombstoneDir); rerr != nil {
			return false, false, feedDeleted, fmt.Errorf("removing idle coord repo %q: %w", repoDir, rerr)
		}
		return true, false, feedDeleted, nil
	}

	_ = os.MkdirAll(feedsDir, 0o755)
	_ = removeGraftLogs(repoDir)
	objRoot := filepath.Join(repoDir, ".graft", "objects")
	if entries, rerr := os.ReadDir(objRoot); rerr == nil {
		for _, e := range entries {
			name := e.Name()
			if name == "pack" || isTwoHexDir(name) {
				if err := os.RemoveAll(filepath.Join(objRoot, name)); err != nil {
					return false, false, feedDeleted, fmt.Errorf("cleaning objects in %q: %w", repoDir, err)
				}
			}
		}
	}
	_ = os.RemoveAll(filepath.Join(objRoot, "info"))
	_ = os.MkdirAll(filepath.Join(objRoot, "pack"), 0o755)
	return false, true, feedDeleted, nil
}

// moveRepoToTombstone atomically detaches a repo from its live path. The
// temporary sibling keeps the tombstone name unique without replacing an
// existing path, and the returned directory can be removed after releasing
// the repo lock.
func moveRepoToTombstone(repoDir string) (string, error) {
	repoDir = filepath.Clean(repoDir)
	parent := filepath.Dir(repoDir)
	tombstoneDir, err := os.MkdirTemp(parent, ".graft-gc-tombstone-")
	if err != nil {
		return "", err
	}
	tombstonePath := filepath.Join(tombstoneDir, filepath.Base(repoDir))
	if err := os.Rename(repoDir, tombstonePath); err != nil {
		_ = os.Remove(tombstoneDir)
		return "", err
	}
	return tombstoneDir, nil
}

func hasNonFeedRefs(r *repo.Repo) bool {
	for ref := range listAllRefsSafe(r) {
		if !strings.HasPrefix(ref, "coord/feeds/") {
			return true
		}
	}
	return false
}

func isIdleBackingRepoRemovable(repoDir string, now time.Time, grace time.Duration) bool {
	if grace <= 0 {
		return true
	}
	for _, p := range []string{
		repoDir,
		filepath.Join(repoDir, ".graft"),
		filepath.Join(repoDir, ".graft", "refs"),
		filepath.Join(repoDir, ".graft", "refs", "coord"),
	} {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) < grace {
			return false
		}
	}
	return true
}

func maybeAutoGCBackingRepo(repoDir string) {
	if strings.TrimSpace(repoDir) == "" {
		return
	}
	base, err := defaultCoordCacheBaseDir()
	if err != nil {
		return
	}
	cleanBase, err := canonicalPathOrClean(base)
	if err != nil {
		return
	}
	cleanRepo, err := canonicalPathOrClean(repoDir)
	if err != nil {
		return
	}
	rel, err := filepath.Rel(cleanBase, cleanRepo)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || strings.ContainsRune(rel, filepath.Separator) {
		return
	}
	lease, claimed := claimAutoGCStamp(cleanRepo)
	if !claimed {
		return
	}
	defer func() {
		if data, err := os.ReadFile(lease); err == nil && strings.TrimSpace(string(data)) == strconv.Itoa(os.Getpid()) {
			_ = os.Remove(lease)
		}
	}()
	now := time.Now()
	_, _ = pruneSingleBackingRepo(cleanRepo, false, false, now)
}

// claimAutoGCStamp atomically claims the right to run one auto-GC pass for
// cleanRepo. The in-process repo mutex serializes the check-and-claim
// between goroutines in this process (concurrent Worker.Close calls), and
// an O_CREATE|O_EXCL lease file extends the same guarantee across
// processes. The mutex is released before the caller runs GC:
// pruneSingleBackingRepo acquires the same repo mutex, so holding it
// across the GC run would deadlock. The fresh stamp written here (plus
// the lease's presence) makes concurrent callers stand down meanwhile.
// A lease older than the GC interval is treated as abandoned by a crashed
// claimant and may be reclaimed.
func claimAutoGCStamp(cleanRepo string) (lease string, claimed bool) {
	mu := repoMutexFor(cleanRepo)
	mu.Lock()
	defer mu.Unlock()

	stamp := filepath.Join(cleanRepo, ".graft", ".buckley-gc-stamp")
	if info, err := os.Stat(stamp); err == nil && time.Since(info.ModTime()) < coordAutoGCInterval {
		return "", false
	}
	leasePath := stamp + ".lease"
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(leasePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_, _ = fmt.Fprintln(f, os.Getpid())
			_ = f.Close()
			now := time.Now()
			_ = os.WriteFile(stamp, []byte("ok\n"), 0o600)
			_ = os.Chtimes(stamp, now, now)
			return leasePath, true
		}
		if !errors.Is(err, os.ErrExist) {
			return "", false
		}
		info, serr := os.Stat(leasePath)
		if serr != nil {
			if errors.Is(serr, os.ErrNotExist) {
				continue
			}
			return "", false
		}
		if time.Since(info.ModTime()) < coordAutoGCInterval {
			return "", false
		}
		if rerr := os.Remove(leasePath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return "", false
		}
	}
	return "", false
}

func canonicalPathOrClean(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}
	// The full path may not exist yet (e.g. a not-yet-created child of a
	// symlinked parent). Resolve the nearest existing ancestor and append
	// the remaining components so such paths canonicalize consistently
	// with existing ones.
	var rest []string
	dir := abs
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return abs, nil
		}
		rest = append([]string{filepath.Base(dir)}, rest...)
		dir = parent
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			parts := append([]string{resolved}, rest...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

func sanitizeFeedShardID(agentID string) string {
	raw := strings.TrimSpace(agentID)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(&b, "_x%02x_", ch)
		}
	}
	id := b.String()
	if id == "_epoch" {
		return "_agent_epoch"
	}
	return id
}

func listCoordFeedRefsSafe(r *repo.Repo) map[string]object.Hash {
	out := make(map[string]object.Hash)
	if r == nil {
		return out
	}
	base := filepath.Join(r.RootDir, ".graft", "refs", "coord", "feeds")
	_ = filepath.WalkDir(base, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || strings.HasSuffix(d.Name(), ".lock") {
			return nil
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		hStr := strings.TrimSpace(string(data))
		if object.ValidateHash(hStr) != nil {
			return nil
		}
		out[filepath.ToSlash(rel)] = object.Hash(hStr)
		return nil
	})
	return out
}

func listAllRefsSafe(r *repo.Repo) map[string]object.Hash {
	out := make(map[string]object.Hash)
	if r == nil {
		return out
	}
	root := filepath.Join(r.RootDir, ".graft", "refs")
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || strings.HasSuffix(d.Name(), ".lock") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		hStr := strings.TrimSpace(string(data))
		if object.ValidateHash(hStr) != nil {
			return nil
		}
		out[filepath.ToSlash(rel)] = object.Hash(hStr)
		return nil
	})
	return out
}

func reachableObjectSet(r *repo.Repo) map[object.Hash]struct{} {
	if r == nil || r.Store == nil {
		return nil
	}
	refs := listAllRefsSafe(r)
	if len(refs) == 0 {
		return map[object.Hash]struct{}{}
	}
	roots := make([]object.Hash, 0, len(refs))
	for _, h := range refs {
		if h != "" {
			roots = append(roots, h)
		}
	}
	slices.Sort(roots)
	roots = slices.Compact(roots)
	reachable, err := r.Store.ReachableSet(roots)
	if err != nil {
		return nil
	}
	return reachable
}

func unreachableLooseBytes(r *repo.Repo, olderThan time.Time) int64 {
	reachable := reachableObjectSet(r)
	if reachable == nil {
		return 0
	}
	var total int64
	walkLooseObjects(r.RootDir, func(hash object.Hash, path string, info os.FileInfo) {
		if _, keep := reachable[hash]; keep {
			return
		}
		if info.ModTime().After(olderThan) {
			return
		}
		total += info.Size()
	})
	return total
}

func pruneUnreachableLooseObjects(r *repo.Repo, olderThan time.Time) error {
	reachable := reachableObjectSet(r)
	if reachable == nil {
		return nil
	}
	walkLooseObjects(r.RootDir, func(hash object.Hash, path string, info os.FileInfo) {
		if _, keep := reachable[hash]; keep {
			return
		}
		if info.ModTime().After(olderThan) {
			return
		}
		_ = os.Remove(path)
	})
	return nil
}

func walkLooseObjects(repoDir string, visit func(hash object.Hash, path string, info os.FileInfo)) {
	objRoot := filepath.Join(repoDir, ".graft", "objects")
	buckets, err := os.ReadDir(objRoot)
	if err != nil {
		return
	}
	for _, b := range buckets {
		if !b.IsDir() || !isTwoHexDir(b.Name()) {
			continue
		}
		subDir := filepath.Join(objRoot, b.Name())
		files, err := os.ReadDir(subDir)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			hashStr := b.Name() + f.Name()
			if object.ValidateHash(hashStr) != nil {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			visit(object.Hash(hashStr), filepath.Join(subDir, f.Name()), info)
		}
	}
}

func removeGraftLogs(repoDir string) error {
	logsDir := filepath.Join(repoDir, ".graft", "logs")
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(logsDir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func isTwoHexDir(name string) bool {
	if len(name) != 2 {
		return false
	}
	for i := 0; i < 2; i++ {
		c := name[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			total += 4096
			return nil
		}
		if info, err := d.Info(); err == nil && info.Size() > 0 {
			blocks := (info.Size() + 4095) / 4096
			total += blocks * 4096
		}
		return nil
	})
	return total
}
