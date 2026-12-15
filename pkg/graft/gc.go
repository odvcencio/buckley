package graft

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	coordIdleDryRunFloor     = 64 * 1024
	coordIdleResidualBytes   = 16 * 1024
)

// PruneReport summarizes Graft coordination cache reclamation.
type PruneReport struct {
	ReposScanned        int   `json:"repos_scanned"`
	ReposCompacted      int   `json:"repos_compacted"`
	ReposReset          int   `json:"repos_reset"`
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
		single, perr := pruneSingleBackingRepo(fullPath, dryRun, now)
		if perr != nil {
			return report, perr
		}
		report.ReposCompacted += single.ReposCompacted
		report.ReposReset += single.ReposReset
		report.StaleAgentsRemoved += single.StaleAgentsRemoved
		report.DeadFeedRefsRemoved += single.DeadFeedRefsRemoved
		report.BytesReclaimed += single.BytesReclaimed
	}
	return report, nil
}

func pruneSingleBackingRepo(repoDir string, dryRun bool, now time.Time) (PruneReport, error) {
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
		claims, _ := c.ListClaims()
		liveClaims := 0
		for _, cl := range claims {
			if liveIDs[cl.Agent] {
				liveClaims++
			}
		}
		if len(liveIDs) == 0 && liveClaims == 0 {
			if preBytes > coordIdleDryRunFloor {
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

	claims, _ := c.ListClaims()
	if len(liveAgents) == 0 && len(claims) == 0 {
		reset, feedDeleted, err := resetIdleBackingRepo(r, c, repoDir)
		if err != nil {
			return report, err
		}
		report.DeadFeedRefsRemoved += feedDeleted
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

func resetIdleBackingRepo(r *repo.Repo, c *coord.Coordinator, repoDir string) (bool, int, error) {
	release, err := acquireRepoLock(c, repoDir, "buckley coord gc")
	if err != nil {
		return false, 0, fmt.Errorf("locking idle coord repo %q: %w", repoDir, err)
	}
	defer func() { _ = release() }()

	if agents, err := c.ListAgents(); err == nil && len(agents) > 0 {
		return false, 0, nil
	}
	if claims, err := c.ListClaims(); err == nil && len(claims) > 0 {
		return false, 0, nil
	}
	if watches, err := c.ListWatches(); err == nil && len(watches) > 0 {
		return false, 0, nil
	}

	feedRefs := listCoordFeedRefsSafe(r)
	feedDeleted := 0
	for shard, h := range feedRefs {
		if r.DeleteRefCAS("refs/coord/feeds/"+shard, h) == nil {
			feedDeleted++
		}
	}

	// Only clear objects if zero refs remain after cleanup.
	remainingRefs := listAllRefsSafe(r)
	if len(remainingRefs) > 0 {
		_ = removeGraftLogs(repoDir)
		_ = pruneUnreachableLooseObjects(r, time.Now().Add(time.Minute))
		return false, feedDeleted, nil
	}

	_ = removeGraftLogs(repoDir)
	objRoot := filepath.Join(repoDir, ".graft", "objects")
	if entries, rerr := os.ReadDir(objRoot); rerr == nil {
		for _, e := range entries {
			name := e.Name()
			if name == "pack" || isTwoHexDir(name) {
				if err := os.RemoveAll(filepath.Join(objRoot, name)); err != nil {
					return false, feedDeleted, fmt.Errorf("cleaning objects in %q: %w", repoDir, err)
				}
			}
		}
	}
	_ = os.RemoveAll(filepath.Join(objRoot, "info"))
	_ = os.MkdirAll(filepath.Join(objRoot, "pack"), 0o755)
	return true, feedDeleted, nil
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
	stamp := filepath.Join(cleanRepo, ".graft", ".buckley-gc-stamp")
	if info, err := os.Stat(stamp); err == nil && time.Since(info.ModTime()) < coordAutoGCInterval {
		return
	}
	_ = os.WriteFile(stamp, []byte("ok\n"), 0o600)
	now := time.Now()
	_ = os.Chtimes(stamp, now, now)
	_, _ = pruneSingleBackingRepo(cleanRepo, false, now)
}

func canonicalPathOrClean(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}
	return filepath.Clean(abs), nil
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
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
