package overlay

import (
	"context"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/model"
)

const maxCachedFileSummaries = 2048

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
}

var indexCache = &fileSummaryCache{
	entries: make(map[string]cachedFileSummary),
}

func (c *fileSummaryCache) get(key string) (cachedFileSummary, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	return entry, ok
}

func (c *fileSummaryCache) store(key string, entry cachedFileSummary) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]cachedFileSummary)
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= maxCachedFileSummaries {
		c.entries = make(map[string]cachedFileSummary)
	}
	c.entries[key] = entry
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
	if len(missRels) > 0 {
		builtIdx, err := builder.BuildPaths(ctx, absRoot, missRels)
		if err != nil {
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

	return &model.Index{Root: absRoot, Files: combined}, nil
}
