package builtin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
)

const (
	// DefaultSwarmHistoryKeep bounds retained swarm control directories per repo.
	DefaultSwarmHistoryKeep = 30
	// DefaultSwarmHistoryMaxAge bounds age of retained swarm control directories.
	DefaultSwarmHistoryMaxAge = 7 * 24 * time.Hour

	swarmStateAnswerMaxBytes = 16 * 1024
	swarmZstdMaxDecodeBytes  = 64 << 20
)

// SwarmPruneReport summarizes reclaimed swarm control cache directories.
type SwarmPruneReport struct {
	ReposScanned   int   `json:"repos_scanned"`
	DirsRemoved    int   `json:"dirs_removed"`
	BytesReclaimed int64 `json:"bytes_reclaimed"`
	DryRun         bool  `json:"dry_run"`
}

var (
	swarmZstdEncMu sync.Mutex
	swarmZstdEnc   = sync.OnceValues(func() (*zstd.Encoder, error) {
		return zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(1<<20))
	})

	swarmZstdDecMu sync.Mutex
	swarmZstdDec   = sync.OnceValues(func() (*zstd.Decoder, error) {
		return zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(64<<20))
	})
)

func encodeJSONZstd(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	enc, err := swarmZstdEnc()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	swarmZstdEncMu.Lock()
	defer swarmZstdEncMu.Unlock()
	enc.Reset(&buf)
	if _, err := enc.Write(raw); err != nil {
		enc.Reset(nil)
		return nil, err
	}
	if err := enc.Close(); err != nil {
		enc.Reset(nil)
		return nil, err
	}
	enc.Reset(nil)
	return buf.Bytes(), nil
}

func decodeJSONZstd(compressed []byte, dst any) error {
	dec, err := swarmZstdDec()
	if err != nil {
		return err
	}
	swarmZstdDecMu.Lock()
	defer swarmZstdDecMu.Unlock()
	if err := dec.Reset(bytes.NewReader(compressed)); err != nil {
		return err
	}
	defer func() { _ = dec.Reset(nil) }()
	limited := io.LimitReader(dec, swarmZstdMaxDecodeBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return err
	}
	if len(raw) > swarmZstdMaxDecodeBytes {
		return fmt.Errorf("zstd payload exceeds %d byte decode limit", swarmZstdMaxDecodeBytes)
	}
	return json.Unmarshal(raw, dst)
}

func truncateSwarmSnapshotText(s string, maxBytes int, workerID string) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	marker := "\n... [truncated in state snapshot]"
	if workerID != "" {
		marker = "\n... [truncated in state snapshot; full answer in answers/" + workerID + ".txt]"
	}
	cut := maxBytes - len(marker)
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.ValidString(s[:cut]) {
		cut--
	}
	return s[:cut] + marker
}

func compactSwarmStateForDisk(snap SwarmStateSnapshot) SwarmStateSnapshot {
	if len(snap.Workers) == 0 {
		return snap
	}
	workers := make([]swarmRecord, len(snap.Workers))
	copy(workers, snap.Workers)
	for i := range workers {
		workerID := ""
		if swarmWorkerIDRegexp.MatchString(workers[i].ID) && workers[i].ID != "." && workers[i].ID != ".." {
			workerID = workers[i].ID
		}
		ans := truncateSwarmSnapshotText(workers[i].Answer, swarmStateAnswerMaxBytes, workerID)
		sum := truncateSwarmSnapshotText(workers[i].Summary, swarmStateAnswerMaxBytes, "")
		if sum == ans {
			sum = ""
		}
		workers[i].Answer = ans
		workers[i].Summary = sum
	}
	snap.Workers = workers
	return snap
}

func restoreSwarmStateFromDisk(snap *SwarmStateSnapshot) {
	if snap == nil {
		return
	}
	for i := range snap.Workers {
		if snap.Workers[i].Summary == "" && snap.Workers[i].Answer != "" {
			snap.Workers[i].Summary = snap.Workers[i].Answer
		}
	}
}

func removePartialOverlay(controlDir, workerLabel string) {
	if strings.TrimSpace(controlDir) == "" {
		return
	}
	safeLabel := sanitizePartialLabel(workerLabel)
	dir := filepath.Join(controlDir, "partials")
	_ = os.Remove(filepath.Join(dir, safeLabel+".json.zst"))
	_ = os.Remove(filepath.Join(dir, safeLabel+".json"))
}

// PruneSwarmControlDirs removes old or excess swarm control directories beneath
// repoRoot while keeping active running/paused swarms owned by live processes.
func PruneSwarmControlDirs(repoRoot string, maxKeep int, maxAge time.Duration, dryRun bool) (SwarmPruneReport, error) {
	report := SwarmPruneReport{DryRun: dryRun}
	if strings.TrimSpace(repoRoot) == "" {
		return report, nil
	}
	if maxKeep <= 0 {
		maxKeep = DefaultSwarmHistoryKeep
	}
	if maxAge <= 0 {
		maxAge = DefaultSwarmHistoryMaxAge
	}
	entries, err := os.ReadDir(repoRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return report, nil
		}
		return report, fmt.Errorf("reading swarm control root %q: %w", repoRoot, err)
	}
	report.ReposScanned = 1

	type candidate struct {
		path            string
		ts              time.Time
		orphanedWorkDir bool
	}
	candidates := make([]candidate, 0, len(entries))
	for _, entry := range entries {
		full := filepath.Join(repoRoot, entry.Name())
		info, lerr := os.Lstat(full)
		if lerr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		ts := info.ModTime()
		orphaned := false
		if snap, serr := ReadSwarmStateFile(filepath.Join(full, "state.json")); serr == nil {
			if !snap.UpdatedAt.IsZero() {
				ts = snap.UpdatedAt
			}
			activeState := snap.State == "running" || snap.State == "paused"
			if activeState && swarmProcessAlive(snap.PID) {
				continue
			}
			if wd := strings.TrimSpace(snap.WorkDir); wd != "" {
				if _, werr := os.Stat(wd); errors.Is(werr, os.ErrNotExist) {
					orphaned = true
				}
			}
		}
		candidates = append(candidates, candidate{path: full, ts: ts, orphanedWorkDir: orphaned})
	}

	slices.SortFunc(candidates, func(a, b candidate) int {
		if !a.ts.Equal(b.ts) {
			if a.ts.After(b.ts) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.path, b.path)
	})

	now := time.Now()
	for idx, item := range candidates {
		if !item.orphanedWorkDir && idx < maxKeep && now.Sub(item.ts) <= maxAge {
			continue
		}
		bytes := swarmDirSizeBytes(item.path)
		if !dryRun {
			if err := os.RemoveAll(item.path); err != nil {
				return report, fmt.Errorf("removing swarm control dir %q: %w", item.path, err)
			}
		}
		report.DirsRemoved++
		report.BytesReclaimed += bytes
	}
	if !dryRun && report.DirsRemoved > 0 {
		if rem, err := os.ReadDir(repoRoot); err == nil && len(rem) == 0 {
			_ = os.Remove(repoRoot)
		}
	}
	return report, nil
}

// PruneAllSwarmControlDirs prunes stale swarm directories across every repo key
// beneath cacheBaseDir (default ~/.cache/buckley/swarms).
func PruneAllSwarmControlDirs(cacheBaseDir string, maxKeep int, maxAge time.Duration, dryRun bool) (SwarmPruneReport, error) {
	report := SwarmPruneReport{DryRun: dryRun}
	base := strings.TrimSpace(cacheBaseDir)
	if base == "" {
		cacheDir, err := os.UserCacheDir()
		if err != nil {
			return report, fmt.Errorf("finding user cache directory: %w", err)
		}
		base = filepath.Join(cacheDir, "buckley", "swarms")
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return report, nil
		}
		return report, fmt.Errorf("reading swarms cache dir %q: %w", base, err)
	}
	for _, entry := range entries {
		repoDir := filepath.Join(base, entry.Name())
		info, lerr := os.Lstat(repoDir)
		if lerr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		sub, err := PruneSwarmControlDirs(repoDir, maxKeep, maxAge, dryRun)
		if err != nil {
			return report, err
		}
		report.ReposScanned += sub.ReposScanned
		report.DirsRemoved += sub.DirsRemoved
		report.BytesReclaimed += sub.BytesReclaimed
	}
	return report, nil
}

func swarmDirSizeBytes(root string) int64 {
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
