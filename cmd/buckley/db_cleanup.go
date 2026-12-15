package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/retention"
	"m31labs.dev/buckley/pkg/runledger"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

const staleTempDirMaxAge = 24 * time.Hour

type dbCacheCleanupReport struct {
	GraftCoord          graft.PruneReport        `json:"graft_coord"`
	Swarms              builtin.SwarmPruneReport `json:"swarms"`
	StaleTempDirs       int                      `json:"stale_temp_dirs"`
	StaleTempBytes      int64                    `json:"stale_temp_bytes"`
	TotalBytesReclaimed int64                    `json:"total_bytes_reclaimed"`
	DryRun              bool                     `json:"dry_run"`
}

func runDBCleanup(args []string) error {
	cfg, err := loadConfiguredConfig()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("db cleanup", flag.ContinueOnError)
	dbFlag := fs.String("db", "", "Database path (default: session database and goal ledger)")
	dryRun := fs.Bool("dry-run", false, "Show history eligible for cleanup without deleting it")
	vacuum := fs.Bool("vacuum", false, "Reclaim legacy SQLite free space and enable incremental vacuum")
	cachesFlag := fs.Bool("caches", true, "Prune stale Graft coordination, swarm control, and temporary overlay caches")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: buckley db cleanup [--db path] [--dry-run] [--vacuum] [--caches=true|false]")
	}
	if *dryRun && *vacuum {
		return fmt.Errorf("--vacuum cannot be combined with --dry-run")
	}
	cachesExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "caches" {
			cachesExplicit = true
		}
	})
	runCaches := strings.TrimSpace(*dbFlag) == ""
	if cachesExplicit {
		runCaches = *cachesFlag
	}
	paths := []string{strings.TrimSpace(*dbFlag)}
	if paths[0] == "" {
		primary, err := resolveDBPath()
		if err != nil {
			return err
		}
		ledger, err := resolveLedgerDBPath()
		if err != nil {
			return err
		}
		paths = []string{primary}
		if ledger != primary {
			paths = append(paths, ledger)
		}
	}
	for _, path := range paths {
		path, err = expandHomePath(path)
		if err != nil {
			return err
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if *dbFlag != "" {
				return err
			}
			continue
		} else if err != nil {
			return err
		}
		if err := cleanupDatabase(path, historyRetentionPolicy(cfg.Retention), *dryRun, *vacuum); err != nil {
			return err
		}
	}
	if runCaches {
		report, err := cleanupCaches(*dryRun)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(struct {
			Caches dbCacheCleanupReport `json:"caches"`
		}{Caches: report})
	}
	return nil
}

func cleanupCaches(dryRun bool) (dbCacheCleanupReport, error) {
	coordReport, err := graft.PruneAllCoordinationRepos("", dryRun)
	if err != nil {
		return dbCacheCleanupReport{}, err
	}
	swarmReport, err := builtin.PruneAllSwarmControlDirs("", 0, 0, dryRun)
	if err != nil {
		return dbCacheCleanupReport{}, err
	}
	tempDirs, tempBytes, err := pruneStaleBuckleyTempDirs(os.TempDir(), staleTempDirMaxAge, dryRun)
	if err != nil {
		return dbCacheCleanupReport{}, err
	}
	return dbCacheCleanupReport{
		GraftCoord:          coordReport,
		Swarms:              swarmReport,
		StaleTempDirs:       tempDirs,
		StaleTempBytes:      tempBytes,
		TotalBytesReclaimed: coordReport.BytesReclaimed + swarmReport.BytesReclaimed + tempBytes,
		DryRun:              dryRun,
	}, nil
}

func pruneStaleBuckleyTempDirs(tmpDir string, maxAge time.Duration, dryRun bool) (int, int64, error) {
	if strings.TrimSpace(tmpDir) == "" {
		return 0, 0, nil
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("reading temp dir %q: %w", tmpDir, err)
	}
	prefixes := []string{"buckley-overlay-", "buckley-inproc-gotmp-", "buckley-diagnostics-"}
	now := time.Now()
	count := 0
	var reclaimed int64
	for _, entry := range entries {
		name := entry.Name()
		matched := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(name, prefix) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		full := filepath.Join(tmpDir, name)
		info, lerr := os.Lstat(full)
		if lerr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if maxAge > 0 && now.Sub(info.ModTime()) <= maxAge {
			continue
		}
		size := dirTreeSizeBytes(full)
		if !dryRun {
			if rerr := os.RemoveAll(full); rerr != nil {
				return count, reclaimed, fmt.Errorf("removing stale temp dir %q: %w", full, rerr)
			}
		}
		count++
		reclaimed += size
	}
	return count, reclaimed, nil
}

func dirTreeSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, walkErr error) error {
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

func cleanupDatabase(path string, policy retention.Policy, dryRun, vacuum bool) error {
	// Opening evidence alone preserves a standalone goal ledger's schema.
	store, err := evidence.New(path, evidence.WithBlobRoot(filepath.Join(filepath.Dir(path), "evidence")))
	if err != nil {
		return err
	}
	defer store.Close()
	if _, err := runledger.NewWithDB(store.DB()); err != nil {
		return err
	}
	cleaner, err := retention.New(store.DB(), store)
	if err != nil {
		return err
	}
	report, err := cleaner.Clean(context.Background(), policy, time.Now(), dryRun)
	if err != nil {
		return err
	}
	if vacuum {
		if err := storage.ReclaimSQLite(context.Background(), store.DB(), true); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Database string `json:"database"`
		retention.Report
	}{path, report})
}
