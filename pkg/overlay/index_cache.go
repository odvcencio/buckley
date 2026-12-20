package overlay

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/model"
)

const (
	maxCachedFileSummaries    = 2048
	maxDiskHydrateCacheBytes  = 16 << 20
	maxDiskHydrateCacheFiles  = 64
	disableHydrateDiskCacheEv = "BUCKLEY_DISABLE_HYDRATE_DISK_CACHE"
)

type cachedFileSummary struct {
	size            int64
	modTimeUnixNano int64
	contentHash     uint64
	hasHash         bool
	summary         model.FileSummary
}

type fileSummaryCache struct {
	mu      sync.Mutex
	entries map[string]cachedFileSummary
	// elems maps a key to its element in lru (front = most recently
	// used, back = eviction candidate). Values stored in the list are
	// the cache keys (string).
	elems      map[string]*list.Element
	lru        *list.List
	diskLoaded map[string]bool
}

var indexCache = &fileSummaryCache{
	entries:    make(map[string]cachedFileSummary),
	elems:      make(map[string]*list.Element),
	lru:        list.New(),
	diskLoaded: make(map[string]bool),
}

// initLocked lazily (re)initialises the LRU structures. It tolerates a
// zero-value cache and a cache whose entries map was reset externally
// (as some test helpers do) by dropping list elements with no entry.
func (c *fileSummaryCache) initLocked() {
	if c.entries == nil {
		c.entries = make(map[string]cachedFileSummary)
	}
	if c.elems == nil {
		c.elems = make(map[string]*list.Element)
	}
	if c.lru == nil {
		c.lru = list.New()
	}
	if c.diskLoaded == nil {
		c.diskLoaded = make(map[string]bool)
	}
	if len(c.elems) != len(c.entries) || len(c.elems) != c.lru.Len() {
		// Structures disagree (e.g. entries was replaced externally):
		// drop stale elements, then re-add any entry missing a node.
		for key, el := range c.elems {
			if _, ok := c.entries[key]; !ok {
				c.lru.Remove(el)
				delete(c.elems, key)
			}
		}
		for key := range c.entries {
			if _, ok := c.elems[key]; !ok {
				c.elems[key] = c.lru.PushFront(key)
			}
		}
	}
}

func (c *fileSummaryCache) get(key string) (cachedFileSummary, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	entry, ok := c.entries[key]
	if !ok {
		return entry, false
	}
	if el, ok := c.elems[key]; ok {
		c.lru.MoveToFront(el)
	}
	return entry, true
}

func (c *fileSummaryCache) store(key string, entry cachedFileSummary) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	if el, exists := c.elems[key]; exists {
		if _, has := c.entries[key]; has {
			c.entries[key] = entry
			c.lru.MoveToFront(el)
			return
		}
		c.lru.Remove(el)
		delete(c.elems, key)
	}
	// Bounded LRU eviction: drop least-recently-used entries (back of
	// the list) one at a time, preserving hot entries, instead of
	// clearing the whole cache when the bound is reached.
	for len(c.entries) >= maxCachedFileSummaries {
		back := c.lru.Back()
		if back == nil {
			break
		}
		victim, _ := back.Value.(string)
		c.lru.Remove(back)
		delete(c.elems, victim)
		delete(c.entries, victim)
	}
	if len(c.entries) >= maxCachedFileSummaries {
		// Fallback for an inconsistent list: never exceed the bound.
		for k := range c.entries {
			delete(c.entries, k)
			if el, ok := c.elems[k]; ok {
				c.lru.Remove(el)
				delete(c.elems, k)
			}
		}
	}
	c.entries[key] = entry
	c.elems[key] = c.lru.PushFront(key)
}

var hashBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 32*1024)
		return &buf
	},
}

func hashFileFNV64a(path string) (uint64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()

	bufPtr, _ := hashBufPool.Get().(*[]byte)
	if bufPtr == nil {
		buf := make([]byte, 32*1024)
		bufPtr = &buf
	}
	defer hashBufPool.Put(bufPtr)

	buf := *bufPtr
	h := fnv.New64a()
	for {
		n, err := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if err == io.EOF {
			return h.Sum64(), true
		}
		if err != nil {
			return 0, false
		}
	}
}

type cachedFileStat struct {
	cleanRel        string
	absPath         string
	size            int64
	modTime         time.Time
	modTimeUnixNano int64
}

// pathBuildCall coalesces concurrent builds of the same file: the
// leader fills summary/hasSummary (or err) before closing done, and
// followers read those fields only after done is closed.
type pathBuildCall struct {
	done       chan struct{}
	summary    model.FileSummary
	hasSummary bool
	err        error
}

var pathBuildFlights struct {
	mu    sync.Mutex
	calls map[string]*pathBuildCall
}

func tryStartPathBuild(key string) (*pathBuildCall, bool) {
	pathBuildFlights.mu.Lock()
	defer pathBuildFlights.mu.Unlock()
	if pathBuildFlights.calls == nil {
		pathBuildFlights.calls = make(map[string]*pathBuildCall)
	}
	if call, ok := pathBuildFlights.calls[key]; ok {
		return call, false
	}
	call := &pathBuildCall{done: make(chan struct{})}
	pathBuildFlights.calls[key] = call
	return call, true
}

func finishPathBuild(key string, call *pathBuildCall) {
	pathBuildFlights.mu.Lock()
	if pathBuildFlights.calls[key] == call {
		delete(pathBuildFlights.calls, key)
	}
	pathBuildFlights.mu.Unlock()
	close(call.done)
}

type diskHydrateCacheEntry struct {
	Path            string            `json:"path"`
	Size            int64             `json:"size"`
	ModTimeUnixNano int64             `json:"mod_time_unix_nano"`
	ContentHash     uint64            `json:"content_hash,omitempty"`
	HasHash         bool              `json:"has_hash,omitempty"`
	Summary         model.FileSummary `json:"summary"`
}

type diskHydrateCacheFile struct {
	Version int                     `json:"version"`
	Root    string                  `json:"root"`
	Entries []diskHydrateCacheEntry `json:"entries"`
}

func hydrateDiskCacheDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(disableHydrateDiskCacheEv))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func hydrateDiskCacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(base) == "" {
		return "", err
	}
	return filepath.Join(base, "buckley", "hydrate-cache"), nil
}

func hydrateDiskCachePath(absRoot string) (string, string, bool) {
	if hydrateDiskCacheDisabled() || strings.TrimSpace(absRoot) == "" {
		return "", "", false
	}
	dir, err := hydrateDiskCacheDir()
	if err != nil || dir == "" {
		return "", "", false
	}
	sum := sha256.Sum256([]byte(filepath.Clean(absRoot)))
	name := hex.EncodeToString(sum[:])[:24] + ".json"
	return dir, filepath.Join(dir, name), true
}

func (c *fileSummaryCache) ensureWorkspaceLoaded(absRoot string) {
	if c == nil || hydrateDiskCacheDisabled() {
		return
	}
	cleanRoot := filepath.Clean(absRoot)
	c.mu.Lock()
	c.initLocked()
	if c.diskLoaded[cleanRoot] {
		c.mu.Unlock()
		return
	}
	c.diskLoaded[cleanRoot] = true
	c.mu.Unlock()

	_, path, ok := hydrateDiskCachePath(cleanRoot)
	if !ok {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxDiskHydrateCacheBytes {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var payload diskHydrateCacheFile
	if err := json.Unmarshal(raw, &payload); err != nil {
		return
	}
	if payload.Version != 1 || filepath.Clean(payload.Root) != cleanRoot || len(payload.Entries) == 0 {
		return
	}
	limit := len(payload.Entries)
	if limit > maxCachedFileSummaries {
		limit = maxCachedFileSummaries
	}
	for _, item := range payload.Entries[:limit] {
		if item.Path == "" {
			continue
		}
		if _, exists := c.get(item.Path); exists {
			continue
		}
		c.store(item.Path, cachedFileSummary{
			size:            item.Size,
			modTimeUnixNano: item.ModTimeUnixNano,
			contentHash:     item.ContentHash,
			hasHash:         item.HasHash,
			summary:         item.Summary,
		})
	}
}

func (c *fileSummaryCache) saveWorkspaceToDisk(absRoot string) {
	if c == nil || hydrateDiskCacheDisabled() {
		return
	}
	cleanRoot := filepath.Clean(absRoot)
	dir, path, ok := hydrateDiskCachePath(cleanRoot)
	if !ok {
		return
	}
	prefix := cleanRoot + string(filepath.Separator)

	c.mu.Lock()
	c.initLocked()
	entries := make([]diskHydrateCacheEntry, 0)
	for el := c.lru.Front(); el != nil && len(entries) < maxCachedFileSummaries; el = el.Next() {
		key, _ := el.Value.(string)
		if key != cleanRoot && !strings.HasPrefix(key, prefix) {
			continue
		}
		entry, ok := c.entries[key]
		if !ok {
			continue
		}
		entries = append(entries, diskHydrateCacheEntry{
			Path:            key,
			Size:            entry.size,
			ModTimeUnixNano: entry.modTimeUnixNano,
			ContentHash:     entry.contentHash,
			HasHash:         entry.hasHash,
			Summary:         entry.summary,
		})
	}
	c.mu.Unlock()

	if len(entries) == 0 {
		return
	}
	data, err := json.Marshal(diskHydrateCacheFile{
		Version: 1,
		Root:    cleanRoot,
		Entries: entries,
	})
	if err != nil || len(data) > maxDiskHydrateCacheBytes {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, "hydrate-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	pruneHydrateDiskCacheDir(dir, maxDiskHydrateCacheFiles)
}

func pruneHydrateDiskCacheDir(dir string, maxFiles int) {
	if maxFiles <= 0 {
		return
	}
	dirEntries, err := os.ReadDir(dir)
	if err != nil || len(dirEntries) <= maxFiles {
		return
	}
	type cacheFile struct {
		path    string
		modTime time.Time
	}
	var files []cacheFile
	for _, de := range dirEntries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		files = append(files, cacheFile{
			path:    filepath.Join(dir, de.Name()),
			modTime: info.ModTime(),
		})
	}
	if len(files) <= maxFiles {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})
	for i := 0; i < len(files)-maxFiles; i++ {
		_ = os.Remove(files[i].path)
	}
}

// cachedBuildPaths returns an index for relPaths, reusing cached
// FileSummary entries for unchanged files and invoking
// builder.BuildPaths only for cache misses.
func cachedBuildPaths(ctx context.Context, builder *index.Builder, absRoot string, relPaths []string) (*model.Index, error) {
	if builder == nil || len(relPaths) == 0 {
		return &model.Index{Root: absRoot}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	indexCache.ensureWorkspaceLoaded(absRoot)

	seen := make(map[string]bool, len(relPaths))
	orderedClean := make([]string, 0, len(relPaths))
	hitFiles := make([]model.FileSummary, 0, len(relPaths))
	var statByClean map[string]cachedFileStat
	var missRels []string

	recordMissStat := func(cleanRel string, stat cachedFileStat) {
		if statByClean == nil {
			statByClean = make(map[string]cachedFileStat, len(relPaths))
		}
		statByClean[cleanRel] = stat
	}

	for _, rel := range relPaths {
		cleanRel := cleanOverlayRel(rel)
		if seen[cleanRel] {
			continue
		}
		seen[cleanRel] = true
		orderedClean = append(orderedClean, cleanRel)

		absPath := filepath.Join(absRoot, filepath.FromSlash(cleanRel))
		info, err := os.Stat(joinRel(absRoot, rel))
		if err != nil || !info.Mode().IsRegular() {
			missRels = append(missRels, rel)
			continue
		}
		stat := cachedFileStat{
			cleanRel:        cleanRel,
			absPath:         absPath,
			size:            info.Size(),
			modTime:         info.ModTime(),
			modTimeUnixNano: info.ModTime().UnixNano(),
		}

		entry, ok := indexCache.get(absPath)
		if !ok || entry.size != stat.size || entry.modTimeUnixNano != stat.modTimeUnixNano {
			recordMissStat(cleanRel, stat)
			missRels = append(missRels, rel)
			continue
		}
		if time.Since(stat.modTime) < 2*time.Second {
			h, hashOK := hashFileFNV64a(absPath)
			if !hashOK || !entry.hasHash || entry.contentHash != h {
				recordMissStat(cleanRel, stat)
				missRels = append(missRels, rel)
				continue
			}
		}
		summary := entry.summary
		summary.Path = cleanRel
		hitFiles = append(hitFiles, summary)
	}

	if len(missRels) == 0 {
		return &model.Index{Root: absRoot, Files: hitFiles}, nil
	}

	hitByClean := make(map[string]model.FileSummary, len(hitFiles))
	for _, f := range hitFiles {
		hitByClean[f.Path] = f
	}

	builtByClean := make(map[string]model.FileSummary)
	var builtOrder []string

	// Per-path singleflight: concurrent callers missing the same file
	// coalesce onto one leader's BuildPaths call instead of each
	// re-parsing the identical file. A caller claims leadership of the
	// misses it can, builds those in one batch, releases the followers
	// waiting on them, and only then waits for files owned by others
	// (claiming ownership itself on a later pass if a leader failed).
	// Building owned files before waiting prevents cyclic waits.
	type pendingMiss struct {
		rel     string
		clean   string
		absPath string
	}
	type waitItem struct {
		item pendingMiss
		call *pathBuildCall
	}
	pending := make([]pendingMiss, 0, len(missRels))
	for _, rel := range missRels {
		cleanRel := cleanOverlayRel(rel)
		pending = append(pending, pendingMiss{
			rel: rel, clean: cleanRel,
			absPath: filepath.Join(absRoot, filepath.FromSlash(cleanRel)),
		})
	}
	for len(pending) > 0 {
		var owned []pendingMiss
		ownedCalls := make(map[string]*pathBuildCall, len(pending))
		var waits []waitItem
		for _, p := range pending {
			call, leader := tryStartPathBuild(p.absPath)
			if leader {
				owned = append(owned, p)
				ownedCalls[p.clean] = call
			} else {
				waits = append(waits, waitItem{item: p, call: call})
			}
		}

		if len(owned) > 0 {
			ownedRels := make([]string, 0, len(owned))
			for _, p := range owned {
				ownedRels = append(ownedRels, p.rel)
			}
			builtIdx, err := builder.BuildPaths(ctx, absRoot, ownedRels)
			if err != nil {
				for _, p := range owned {
					call := ownedCalls[p.clean]
					call.err = err
					finishPathBuild(p.absPath, call)
				}
				return nil, err
			}
			if builtIdx != nil {
				for _, f := range builtIdx.Files {
					requestedClean := cleanOverlayRel(f.Path)
					if filepath.IsAbs(f.Path) {
						if relToRoot, rerr := filepath.Rel(absRoot, f.Path); rerr == nil {
							requestedClean = cleanOverlayRel(relToRoot)
						}
					}
					summary := f
					summary.Path = requestedClean
					if _, dup := builtByClean[requestedClean]; !dup {
						builtOrder = append(builtOrder, requestedClean)
					}
					builtByClean[requestedClean] = summary

					stat, hasStat := statByClean[requestedClean]
					if !hasStat {
						freshAbs := filepath.Join(absRoot, filepath.FromSlash(requestedClean))
						if info, serr := os.Stat(freshAbs); serr == nil && info.Mode().IsRegular() {
							stat = cachedFileStat{
								cleanRel:        requestedClean,
								absPath:         freshAbs,
								size:            info.Size(),
								modTime:         info.ModTime(),
								modTimeUnixNano: info.ModTime().UnixNano(),
							}
							hasStat = true
						}
					}
					if hasStat {
						var h uint64
						var hasHash bool
						if time.Since(stat.modTime) < 2*time.Second {
							h, hasHash = hashFileFNV64a(stat.absPath)
						}
						indexCache.store(stat.absPath, cachedFileSummary{
							size:            stat.size,
							modTimeUnixNano: stat.modTimeUnixNano,
							contentHash:     h,
							hasHash:         hasHash,
							summary:         summary,
						})
					}
				}
			}
			for _, p := range owned {
				call := ownedCalls[p.clean]
				if summary, ok := builtByClean[p.clean]; ok {
					call.summary = summary
					call.hasSummary = true
				}
				finishPathBuild(p.absPath, call)
			}
		}

		var next []pendingMiss
		for _, w := range waits {
			select {
			case <-w.call.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if w.call.err != nil {
				next = append(next, w.item)
				continue
			}
			if w.call.hasSummary {
				summary := w.call.summary
				summary.Path = w.item.clean
				if _, dup := builtByClean[w.item.clean]; !dup {
					builtOrder = append(builtOrder, w.item.clean)
				}
				builtByClean[w.item.clean] = summary
			}
			// No summary and no error: the leader attempted this path
			// and produced no file (missing/unsupported), so drop it
			// rather than rebuilding it in every waiter.
		}
		pending = next
	}

	combined := make([]model.FileSummary, 0, len(orderedClean))
	used := make(map[string]bool, len(orderedClean))
	for _, cleanRel := range orderedClean {
		if summary, ok := hitByClean[cleanRel]; ok {
			combined = append(combined, summary)
			used[cleanRel] = true
			continue
		}
		if summary, ok := builtByClean[cleanRel]; ok {
			combined = append(combined, summary)
			used[cleanRel] = true
		}
	}
	for _, cleanRel := range builtOrder {
		if used[cleanRel] {
			continue
		}
		combined = append(combined, builtByClean[cleanRel])
	}

	indexCache.saveWorkspaceToDisk(absRoot)
	return &model.Index{Root: absRoot, Files: combined}, nil
}
