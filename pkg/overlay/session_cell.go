package overlay

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/cells"
	"github.com/odvcencio/cells/workspace"
)

const cellLifecycleTimeout = 30 * time.Second

// CellSessionOptions configures optional isolation and egress settings for a Cells session.
type CellSessionOptions struct {
	GatewaySocket string
	Allowlist     []string
	MinimumTier   cells.Tier
	Backend       string
}

type pooledCellRuntime struct {
	rt     *cells.Runtime
	refs   int
	closed bool
}

var (
	cellPoolMu sync.Mutex
	cellPool   = make(map[string]*pooledCellRuntime)
)

func acquirePooledCellRuntime(absRoot, cacheDir, stateDir, backend string) (*cells.Runtime, func(), error) {
	backend = strings.TrimSpace(backend)
	key := absRoot + "\x00" + cacheDir + "\x00" + backend
	cellPoolMu.Lock()
	if entry, ok := cellPool[key]; ok && !entry.closed {
		entry.refs++
		rt := entry.rt
		cellPoolMu.Unlock()
		return rt, func() { releasePooledCellRuntime(key, entry) }, nil
	}
	cellPoolMu.Unlock()

	opts := []cells.Option{
		cells.WithWorkDir(absRoot),
		cells.WithStateDir(stateDir),
		cells.WithCacheDir(cacheDir),
		cells.WithZygoteWarmup(1),
		cells.WithVMConfig(cells.ResolveVMConfig(cells.VMConfig{})),
		cells.WithVZConfig(cells.ResolveVZConfig(cells.VZConfig{})),
	}
	if backend != "" {
		opts = append(opts, cells.WithBackend(backend))
	}
	rt, err := cells.New(opts...)
	if err != nil {
		return nil, nil, err
	}
	entry := &pooledCellRuntime{rt: rt, refs: 1}
	cellPoolMu.Lock()
	if existing, ok := cellPool[key]; ok && !existing.closed {
		existing.refs++
		cellPoolMu.Unlock()
		_ = rt.Close()
		return existing.rt, func() { releasePooledCellRuntime(key, existing) }, nil
	}
	cellPool[key] = entry
	cellPoolMu.Unlock()
	return rt, func() { releasePooledCellRuntime(key, entry) }, nil
}

func releasePooledCellRuntime(key string, entry *pooledCellRuntime) {
	cellPoolMu.Lock()
	entry.refs--
	var toClose *cells.Runtime
	if entry.refs <= 0 && !entry.closed {
		entry.closed = true
		if cellPool[key] == entry {
			delete(cellPool, key)
		}
		toClose = entry.rt
	}
	cellPoolMu.Unlock()
	if toClose != nil {
		_ = toClose.Close()
	}
}

// PrepareCellSessionWithSeed creates an isolated Cells CoW session rooted at
// workDir using TierHardened (user/mount/pid/net namespaces + Landlock + overlayfs)
// when available, or TierWorkspace otherwise, seeding any prior FileChanges.
func PrepareCellSessionWithSeed(workDir string, claims []string, seed []FileChange) (*Session, error) {
	return PrepareCellSessionWithOptions(workDir, claims, seed, CellSessionOptions{})
}

// ProbeCellCapabilities probes host isolation capabilities using the same VM/VZ
// environment configuration as PrepareCellSessionWithOptions.
func ProbeCellCapabilities(ctx context.Context, workDir string) (cells.Capabilities, error) {
	absRoot, err := filepath.Abs(strings.TrimSpace(workDir))
	if err != nil {
		return cells.Capabilities{}, fmt.Errorf("overlay: resolve workdir for cells probe: %w", err)
	}
	cellCache, err := defaultCellCacheDir()
	if err != nil {
		return cells.Capabilities{}, fmt.Errorf("overlay: prepare cells cache for probe: %w", err)
	}
	stateDir := filepath.Join(filepath.Dir(cellCache), "cells-state")
	rt, err := cells.New(
		cells.WithWorkDir(absRoot),
		cells.WithStateDir(stateDir),
		cells.WithCacheDir(cellCache),
		cells.WithZygoteWarmup(0),
		cells.WithVMConfig(cells.ResolveVMConfig(cells.VMConfig{})),
		cells.WithVZConfig(cells.ResolveVZConfig(cells.VZConfig{})),
	)
	if err != nil {
		return cells.Capabilities{}, fmt.Errorf("overlay: init cells runtime for probe: %w", err)
	}
	defer func() { _ = rt.Close() }()
	caps, err := rt.Probe(ctx)
	if err != nil {
		return cells.Capabilities{}, fmt.Errorf("overlay: probe cells runtime: %w", err)
	}
	return caps, nil
}

// PrepareCellSessionWithOptions creates an isolated Cells CoW session with optional gateway egress.
func PrepareCellSessionWithOptions(workDir string, claims []string, seed []FileChange, opts CellSessionOptions) (*Session, error) {
	s, err := initBaseSession(workDir, claims, seed)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Session, error) {
		_ = workspace.RemoveTree(s.scratchDir)
		return nil, err
	}

	cellCache, err := defaultCellCacheDir()
	if err != nil {
		return fail(fmt.Errorf("overlay: prepare cells cache: %w", err))
	}
	stateDir := filepath.Join(filepath.Dir(cellCache), "cells-state")
	rt, releaseRT, err := acquirePooledCellRuntime(s.absRoot, cellCache, stateDir, opts.Backend)
	if err != nil {
		return fail(fmt.Errorf("overlay: init cells runtime: %w", err))
	}

	ctx := context.Background()
	caps, err := rt.Probe(ctx)
	if err != nil {
		releaseRT()
		return fail(fmt.Errorf("overlay: probe cells runtime: %w", err))
	}
	tier := opts.MinimumTier
	if tier == 0 {
		tier = cells.TierWorkspace
		if caps.MaxTier >= uint8(cells.TierHardened) {
			tier = cells.TierHardened
		}
	} else if tier >= cells.TierDedicatedVM && caps.MaxTier < uint8(cells.TierDedicatedVM) {
		releaseRT()
		reason := strings.TrimSpace(caps.UnavailableReason)
		if reason != "" {
			reason = " (" + reason + ")"
		}
		return fail(fmt.Errorf("overlay: Tier-2 hardware VM isolation is unavailable on backend %q (max_tier=%d, trust_boundary=%q)%s; configure CELLS_VM_HYPERVISOR/CELLS_VM_KERNEL/CELLS_VM_ROOTFS on Linux or CELLS_VZ_HELPER/CELLS_VZ_KERNEL/CELLS_VZ_ROOTFS on macOS", caps.Backend, caps.MaxTier, caps.TrustBoundary, reason))
	}
	netPolicy := cells.NetworkPolicy{Mode: "none"}
	if strings.TrimSpace(opts.GatewaySocket) != "" {
		netPolicy = cells.NetworkPolicy{
			Mode:          "gateway",
			GatewaySocket: strings.TrimSpace(opts.GatewaySocket),
			Allowlist:     append([]string(nil), opts.Allowlist...),
		}
	}
	resolved, err := rt.Resolve(ctx, cells.Spec{
		Workspace:      s.absRoot,
		MinimumTier:    tier,
		Network:        netPolicy,
		SkipTreeDigest: true,
		Caches: []cells.CacheMount{
			{Name: "gocache", Mode: cells.CacheShared},
		},
	})
	if err != nil {
		releaseRT()
		return fail(fmt.Errorf("overlay: resolve cell spec: %w", err))
	}

	inst, err := rt.Instantiate(ctx, resolved, resolved.RootTree)
	if err != nil {
		releaseRT()
		return fail(fmt.Errorf("overlay: instantiate cell: %w", err))
	}

	for _, rel := range sortedSeedRels(s.seedByRel) {
		sc := s.seedByRel[rel]
		if sc.Deleted {
			if _, eerr := inst.Exec(ctx, cells.Command{Argv: []string{"rm", "-f", "--", rel}}, cells.Streams{}); eerr != nil {
				_ = inst.Destroy(context.Background())
				releaseRT()
				return fail(fmt.Errorf("overlay: seed delete %q in cell: %w", rel, eerr))
			}
			continue
		}
		if werr := inst.WriteFile(rel, sc.After, sc.AfterMode); werr != nil {
			_ = inst.Destroy(context.Background())
			releaseRT()
			return fail(fmt.Errorf("overlay: seed write %q in cell: %w", rel, werr))
		}
	}

	s.backend = BackendCells
	s.cellRT = rt
	s.cellInst = inst
	s.cellRelease = releaseRT
	return s, nil
}

func defaultCellCacheDir() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir := filepath.Join(os.TempDir(), fmt.Sprintf("buckley-cells-cache-%d", os.Getuid()))
		_ = os.MkdirAll(dir, 0o700)
		return dir, nil
	}
	dir = filepath.Join(dir, "buckley", "cells-cache")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func sortedSeedRels(m map[string]FileChange) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (s *Session) hostPathToLiveCell(clean string) (string, bool) {
	s.mu.Lock()
	inst := s.cellInst
	s.mu.Unlock()
	if inst == nil {
		return "", false
	}
	upper := inst.UpperDir()
	if upper == "" {
		return "", false
	}
	if rel, err := filepath.Rel(upper, clean); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.Join(s.absRoot, rel), true
	}
	return "", false
}

func (s *Session) resolveCellHostPath(rel string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cellInst == nil {
		return "", false, fmt.Errorf("overlay: cell instance closed")
	}
	if len(s.claimedSet) > 0 && !sessionClaimCovers(s.claimedSet, rel) {
		return joinRel(s.absRoot, rel), false, nil
	}
	upperDir := strings.TrimSpace(s.cellInst.UpperDir())
	if upperDir == "" {
		return "", false, fmt.Errorf("overlay: empty cell upper directory")
	}
	upperPath := joinRel(upperDir, rel)
	if err := ensureConfinedHostTarget(upperDir, upperPath); err != nil {
		return "", false, err
	}
	if s.cellInst.UsesOverlay() {
		if _, err := os.Lstat(upperPath); os.IsNotExist(err) {
			livePath := joinRel(s.absRoot, rel)
			if err := ensureConfinedHostTarget(s.absRoot, livePath); err != nil {
				return "", false, err
			}
			if info, lerr := os.Lstat(livePath); lerr == nil && info.Mode().IsRegular() {
				if data, rerr := os.ReadFile(livePath); rerr == nil {
					if derr := os.MkdirAll(filepath.Dir(upperPath), 0o755); derr == nil {
						_ = os.WriteFile(upperPath, data, info.Mode().Perm())
					}
				}
			}
		}
	}
	return upperPath, true, nil
}

// ExecCommand executes a shell command inside the Cell sandbox (or returns an
// error if called on a non-Cell session).
func (s *Session) ExecCommand(ctx context.Context, command, dir string, env []string, stdout, stderr io.Writer) (int, error) {
	if s == nil {
		return -1, fmt.Errorf("overlay: ExecCommand requires active cells session")
	}
	s.mu.Lock()
	inst := s.cellInst
	backend := s.backend
	s.mu.Unlock()
	if backend != BackendCells || inst == nil {
		return -1, fmt.Errorf("overlay: ExecCommand requires active cells session")
	}
	envMap := make(map[string]string, len(env))
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		// Never leak host temp/cache paths outside Landlock/overlay bounds.
		switch k {
		case "TMPDIR", "TEMP", "TMP", "GOTMPDIR", "GOCACHE":
			continue
		}
		envMap[k] = v
	}
	execDir := "."
	if strings.TrimSpace(dir) != "" {
		cleanDir := filepath.Clean(dir)
		if rel, err := filepath.Rel(s.absRoot, cleanDir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			execDir = filepath.ToSlash(rel)
		} else if upper := inst.UpperDir(); upper != "" {
			if rel, err := filepath.Rel(upper, cleanDir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				execDir = filepath.ToSlash(rel)
			}
		}
	}
	exit, err := inst.Exec(ctx, cells.Command{
		Command: command,
		Dir:     execDir,
		Env:     envMap,
	}, cells.Streams{
		Stdout: stdout,
		Stderr: stderr,
	})
	return exit.Code, err
}

func (s *Session) cellChanges() ([]FileChange, error) {
	// Caller (Session.Changes) holds s.mu.
	inst := s.cellInst
	if inst == nil {
		return nil, fmt.Errorf("overlay: cell instance closed")
	}
	upperDir := strings.TrimSpace(inst.UpperDir())
	if upperDir == "" {
		return nil, fmt.Errorf("overlay: empty cell upper directory")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cellLifecycleTimeout)
	defer cancel()
	patch, err := inst.Diff(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("overlay: cell diff: %w", err)
	}
	failClosed := len(s.claimedSet) > 0
	changes := make([]FileChange, 0, len(patch.Changes))
	for _, ch := range patch.Changes {
		rel := ch.Path
		claimed := sessionClaimCovers(s.claimedSet, rel)
		sc, seeded := s.seedByRel[rel]
		if ch.Kind == cells.ChangeDelete {
			if seeded && sc.Deleted {
				continue
			}
			if failClosed && !claimed {
				return nil, fmt.Errorf("overlay modified unclaimed path %q", rel)
			}
			base := s.baseFor(rel)
			if !base.exists {
				continue
			}
			changes = append(changes, FileChange{
				RelPath:    rel,
				Base:       base.data,
				BaseExists: true,
				BaseMode:   base.mode,
				Deleted:    true,
			})
			continue
		}
		upperPath := joinRel(upperDir, rel)
		if err := ensureConfinedHostTarget(upperDir, upperPath); err != nil {
			return nil, fmt.Errorf("overlay: unsafe cell changed path %q: %w", rel, err)
		}
		info, lerr := os.Lstat(upperPath)
		if lerr != nil {
			return nil, fmt.Errorf("overlay: stat cell changed file %q: %w", rel, lerr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("overlay: refusing symlink cell changed file %q", rel)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, rerr := os.ReadFile(upperPath)
		if rerr != nil {
			return nil, fmt.Errorf("overlay: read cell changed file %q: %w", rel, rerr)
		}
		if seeded && !sc.Deleted && bytes.Equal(data, sc.After) {
			continue
		}
		if failClosed && !claimed {
			return nil, fmt.Errorf("overlay modified unclaimed path %q", rel)
		}
		base := s.baseFor(rel)
		afterMode := os.FileMode(ch.AfterMode)
		if afterMode == 0 {
			afterMode = 0o644
		}
		if base.exists && bytes.Equal(data, base.data) && afterMode == base.mode {
			continue
		}
		changes = append(changes, FileChange{
			RelPath:    rel,
			Base:       base.data,
			BaseExists: base.exists,
			BaseMode:   base.mode,
			After:      data,
			AfterMode:  afterMode,
		})
	}
	return changes, nil
}

func (s *Session) cellClose() error {
	// Caller (Session.Close) holds s.mu.
	inst := s.cellInst
	release := s.cellRelease
	s.cellInst = nil
	s.cellRT = nil
	s.cellRelease = nil

	var err error
	if inst != nil {
		ctx, cancel := context.WithTimeout(context.Background(), cellLifecycleTimeout)
		err = inst.Destroy(ctx)
		cancel()
	}
	if release != nil {
		release()
	}
	if s.scratchDir != "" {
		if rerr := workspace.RemoveTree(s.scratchDir); rerr != nil && err == nil {
			err = rerr
		}
	}
	return err
}
