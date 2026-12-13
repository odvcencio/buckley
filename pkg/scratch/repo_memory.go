package scratch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// RepoMemoryCollection is the CorkScrewDB collection name used for persistent
// per-repository memory stored under <workDir>/.buckley/repo.csdb.
const RepoMemoryCollection = "repo_memory"

// RepoMemoryPath returns the persistent CorkScrewDB directory for workDir.
func RepoMemoryPath(workDir string) string {
	return filepath.Join(strings.TrimSpace(workDir), ".buckley", "repo.csdb")
}

// RepoMemoryExists reports whether persistent repository memory already exists
// on disk for workDir. Callers can check this to avoid eagerly creating
// .buckley/repo.csdb during read-only hydration.
func RepoMemoryExists(workDir string) bool {
	if strings.TrimSpace(workDir) == "" {
		return false
	}
	_, err := os.Stat(RepoMemoryPath(workDir))
	return err == nil
}

// OpenRepoMemory opens the persistent CorkScrewDB repository memory store
// rooted at <workDir>/.buckley/repo.csdb.
func OpenRepoMemory(workDir string, opts Options) (Store, error) {
	if opts.Disabled || IsDisabledByEnv() {
		return NewDisabledStore(), nil
	}
	if strings.TrimSpace(workDir) == "" {
		return nil, fmt.Errorf("scratch: workDir is required for repo memory")
	}
	if strings.TrimSpace(opts.Collection) == "" {
		opts.Collection = RepoMemoryCollection
	}
	return Open(RepoMemoryPath(workDir), opts)
}

// PutGotcha records a persistent kind="gotcha" note tied optionally to a file
// and symbol so future swarms targeting that area can hydrate it automatically.
func PutGotcha(ctx context.Context, store Store, file, symbol, text string, meta map[string]string) (Entry, error) {
	if store == nil {
		return Entry{}, fmt.Errorf("scratch: store is required")
	}
	if strings.TrimSpace(text) == "" {
		return Entry{}, fmt.Errorf("scratch: gotcha text is required")
	}
	return store.Put(ctx, Entry{
		Kind:     "gotcha",
		File:     strings.TrimSpace(file),
		Symbol:   strings.TrimSpace(symbol),
		Text:     strings.TrimSpace(text),
		Metadata: cloneMetadata(meta),
	})
}

// RecallGotchas queries stored gotchas relevant to resources (files or
// "path::decl:Symbol" targets), returning deduplicated top hits up to limit.
func RecallGotchas(ctx context.Context, store Store, resources []string, limit int) ([]Hit, error) {
	if store == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}

	byID := map[string]Hit{}
	record := func(hits []Hit) {
		for _, h := range hits {
			if prev, ok := byID[h.Entry.ID]; !ok || h.Score > prev.Score {
				byID[h.Entry.ID] = h
			}
		}
	}

	type targetQuery struct {
		file  string
		sym   string
		query string
	}
	var queries []targetQuery
	seenKey := map[string]bool{}
	var fallbackTerms []string
	for _, raw := range resources {
		file := strings.TrimSpace(raw)
		var sym string
		if idx := strings.Index(file, "::decl:"); idx >= 0 {
			sym = strings.TrimSpace(file[idx+len("::decl:"):])
			file = strings.TrimSpace(file[:idx])
		}
		if file == "" && sym == "" {
			continue
		}
		key := file + "\x00" + sym
		if seenKey[key] {
			continue
		}
		seenKey[key] = true
		qText := strings.TrimSpace(strings.TrimSpace(file) + " " + sym)
		queries = append(queries, targetQuery{file: file, sym: sym, query: qText})
		if file != "" {
			fallbackTerms = append(fallbackTerms, filepath.Base(file))
		}
		if sym != "" {
			fallbackTerms = append(fallbackTerms, sym)
		}
		if len(queries) >= 8 {
			break
		}
	}

	if len(queries) == 0 {
		hits, err := store.Query(ctx, QueryOptions{Query: "gotcha", Kind: "gotcha", Limit: limit})
		if err != nil {
			return nil, err
		}
		record(hits)
	} else {
		for _, tq := range queries {
			if tq.file != "" || tq.sym != "" {
				hits, err := store.Query(ctx, QueryOptions{
					Query:  tq.query,
					Kind:   "gotcha",
					File:   tq.file,
					Symbol: tq.sym,
					Limit:  limit,
				})
				if err == nil {
					record(hits)
				}
			}
		}
		if len(byID) < limit && len(fallbackTerms) > 0 {
			hits, err := store.Query(ctx, QueryOptions{
				Query: strings.Join(fallbackTerms, " "),
				Kind:  "gotcha",
				Limit: limit,
			})
			if err == nil {
				record(hits)
			}
		}
	}

	out := make([]Hit, 0, len(byID))
	for _, h := range byID {
		out = append(out, h)
	}
	slices.SortFunc(out, func(a, b Hit) int {
		if a.Score > b.Score {
			return -1
		}
		if a.Score < b.Score {
			return 1
		}
		return strings.Compare(a.Entry.ID, b.Entry.ID)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
