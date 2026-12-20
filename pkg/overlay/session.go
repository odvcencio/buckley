package overlay

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/cells"
)

var (
	bwrapOnce              sync.Once
	bwrapAvailable         bool
	bwrapResolvedPath      string
	fuseOnce               sync.Once
	fuseAvailable          bool
	fuseResolvedPath       string
	fusermountResolvedPath string
)

// Test seams: when set, PrepareSession honours the forced backend if it
// can be built (falling back to a snapshot otherwise). Tests in this
// package use these to exercise the pure-Go snapshot path on hosts where
// bwrap is available.
var (
	forceBackend         BackendKind
	forcedBackend        BackendKind
	forceSnapshotBackend bool
)

func effectiveForceBackend() BackendKind {
	if forceSnapshotBackend {
		return BackendSnapshotDir
	}
	if forceBackend != "" {
		return forceBackend
	}
	return forcedBackend
}

// DetectBwrap probes for a working bubblewrap once and caches the result
// together with the resolved binary path.
func DetectBwrap() bool {
	bwrapOnce.Do(func() {
		p, err := exec.LookPath("bwrap")
		if err != nil {
			return
		}
		tmp, err := os.MkdirTemp("", "buckley-bwrap-probe-*")
		if err != nil {
			return
		}
		defer os.RemoveAll(tmp)
		cmd := exec.Command(p, "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp", "--die-with-parent", "--ro-bind", tmp, tmp, "true")
		if err := cmd.Run(); err != nil {
			return
		}
		bwrapResolvedPath = p
		bwrapAvailable = true
	})
	return bwrapAvailable
}

func getBwrapPath() string {
	if DetectBwrap() && bwrapResolvedPath != "" {
		return bwrapResolvedPath
	}
	if p, err := exec.LookPath("bwrap"); err == nil {
		return p
	}
	return "bwrap"
}

func findFusermount() (string, bool) {
	if p, err := exec.LookPath("fusermount3"); err == nil {
		return p, true
	}
	if p, err := exec.LookPath("fusermount"); err == nil {
		return p, true
	}
	return "", false
}

func unmountFuse(merged string) error {
	var candidates []string
	if p, err := exec.LookPath("fusermount3"); err == nil {
		candidates = append(candidates, p)
	}
	if p, err := exec.LookPath("fusermount"); err == nil {
		candidates = append(candidates, p)
	}
	if len(candidates) == 0 && fusermountResolvedPath != "" {
		candidates = append(candidates, fusermountResolvedPath)
	}
	if len(candidates) == 0 {
		return fmt.Errorf("overlay: fusermount not found")
	}
	var lastErr error
	for _, p := range candidates {
		if err := exec.Command(p, "-u", "-z", merged).Run(); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

// DetectFuseOverlayFS probes for fuse-overlayfs once, verifying that a
// temp lower/upper/work/merged mount+unmount succeeds.
func DetectFuseOverlayFS() bool {
	fuseOnce.Do(func() {
		fusePath, err := exec.LookPath("fuse-overlayfs")
		if err != nil {
			return
		}
		fusermountPath, ok := findFusermount()
		if !ok {
			return
		}
		tmp, err := os.MkdirTemp("", "buckley-fuse-probe-*")
		if err != nil {
			return
		}
		defer os.RemoveAll(tmp)
		lower := filepath.Join(tmp, "lower")
		upper := filepath.Join(tmp, "upper")
		work := filepath.Join(tmp, "work")
		merged := filepath.Join(tmp, "merged")
		for _, d := range []string{lower, upper, work, merged} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				return
			}
		}
		if err := os.WriteFile(filepath.Join(lower, "probe.txt"), []byte("probe\n"), 0o644); err != nil {
			return
		}
		cmd := exec.Command(fusePath, "-o", fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", lower, upper, work), merged)
		if err := cmd.Run(); err != nil {
			return
		}
		defer func() {
			_ = exec.Command(fusermountPath, "-u", "-z", merged).Run()
		}()
		if _, err := os.Stat(filepath.Join(merged, "probe.txt")); err != nil {
			return
		}
		fuseResolvedPath = fusePath
		fusermountResolvedPath = fusermountPath
		fuseAvailable = true
	})
	return fuseAvailable
}

// Available reports whether an overlay backend can be used. bwrap is
// preferred when probing succeeds; the pure-Go snapshot backend is
// always available as a fallback.
func Available() bool {
	return true
}

// ValidateRelPath rejects paths that could escape the workspace root or
// reach internal metadata directories. Callers strip any "::decl:..."
// suffix before calling.
func ValidateRelPath(rel string) error {
	if rel == "" {
		return fmt.Errorf("overlay: empty relative path")
	}
	if strings.Contains(rel, "\\") {
		return fmt.Errorf("overlay: relative path %q contains backslash", rel)
	}
	if rel == "." || filepath.IsAbs(rel) || path.IsAbs(rel) {
		return fmt.Errorf("overlay: relative path %q is not a relative file path", rel)
	}
	if path.Clean(rel) != rel {
		return fmt.Errorf("overlay: relative path %q is not clean", rel)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return fmt.Errorf("overlay: relative path %q contains %q segment", rel, "..")
		}
		if seg == ".git" || seg == ".graft" || seg == ".buckley" {
			return fmt.Errorf("overlay: relative path %q contains internal segment %q", rel, seg)
		}
	}
	return nil
}

func stripDeclSuffix(s string) string {
	if i := strings.Index(s, "::decl:"); i >= 0 {
		return s[:i]
	}
	return s
}

func joinRel(root, rel string) string {
	if rel == "." || rel == "" {
		return root
	}
	return filepath.Join(root, filepath.FromSlash(rel))
}

func dirKey(relDir string) string {
	if relDir == "." || relDir == "" {
		return "_root"
	}
	key := strings.ReplaceAll(relDir, "/", "__")
	key = strings.ReplaceAll(key, string(filepath.Separator), "__")
	return key
}

func relPathDepth(rel string) int {
	if rel == "." || rel == "" {
		return 0
	}
	return strings.Count(rel, "/") + 1
}

func shouldIgnoreRel(rel string) bool {
	if rel == "." || rel == "" {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".git" || seg == ".graft" || seg == ".buckley" {
			return true
		}
		if strings.HasPrefix(seg, ".fuse_hidden") {
			return true
		}
	}
	return false
}

type baseFileSnapshot struct {
	exists bool
	data   []byte
	mode   os.FileMode
}

type roBindSpec struct {
	src string
	dst string
	rw  bool
}

type shadowDirSpec struct {
	relDir    string
	hostDir   string
	shadowDir string
	binds     []roBindSpec
}

type Session struct {
	absRoot           string
	scratchDir        string
	backend           BackendKind
	bwrapPath         string
	claimedFiles      []string
	claimedSet        map[string]bool
	baseSnapshots     map[string]baseFileSnapshot
	seedByRel         map[string]FileChange
	seededReadOnlySet map[string]bool
	shadowDirs        []shadowDirSpec
	fuseUpper         string
	fuseWork          string
	fuseMerged        string
	fuseMounted       bool
	cellRT            *cells.Runtime
	cellRelease       func()
	cellInst          *cells.Instance
	snapshotTree      string
	snapshotHashes    map[string][32]byte
	snapshotModes     map[string]os.FileMode
	cachedBwrapPrefix []string
	mu                sync.RWMutex
	closed            bool
}

var errSessionClosed = fmt.Errorf("overlay: session closed")

// PrepareSession creates an isolated copy-on-write session rooted at
// workDir with the given claimed files writable.
func PrepareSession(workDir string, claims []string) (*Session, error) {
	return prepareSession(workDir, claims, effectiveForceBackend())
}

func PrepareSessionWithSeed(workDir string, claims []string, seed []FileChange) (*Session, error) {
	return prepareSessionWithSeed(workDir, claims, seed, effectiveForceBackend())
}

func prepareSession(workDir string, claims []string, force BackendKind) (*Session, error) {
	return prepareSessionWithSeed(workDir, claims, nil, force)
}

func initBaseSession(workDir string, claims []string, seed []FileChange) (*Session, error) {
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return nil, err
	}

	claimedSet := make(map[string]bool)
	var claimedFiles []string
	for _, raw := range claims {
		rel := stripDeclSuffix(raw)
		if err := ValidateRelPath(rel); err != nil {
			return nil, fmt.Errorf("overlay: invalid claimed path %q: %w", raw, err)
		}
		if !claimedSet[rel] {
			claimedSet[rel] = true
			claimedFiles = append(claimedFiles, rel)
		}
	}
	sort.Strings(claimedFiles)

	seedByRel := make(map[string]FileChange, len(seed))
	for _, ch := range seed {
		rel := stripDeclSuffix(ch.RelPath)
		if err := ValidateRelPath(rel); err != nil {
			return nil, fmt.Errorf("overlay: invalid seeded path %q: %w", ch.RelPath, err)
		}
		cp := ch
		cp.RelPath = rel
		cp.Base = slices.Clone(ch.Base)
		cp.After = slices.Clone(ch.After)
		if !ch.Deleted && ch.AfterMode == 0 {
			cp.AfterMode = 0o644
		}
		seedByRel[rel] = cp
	}

	baseSnapshots := make(map[string]baseFileSnapshot, len(claimedFiles))
	for _, rel := range claimedFiles {
		if sc, ok := seedByRel[rel]; ok {
			baseSnapshots[rel] = baseFileSnapshot{exists: !sc.Deleted, data: slices.Clone(sc.After), mode: sc.AfterMode}
		} else {
			baseSnapshots[rel] = captureBase(absRoot, rel)
		}
	}

	scratchDir, err := os.MkdirTemp("", "buckley-overlay-*")
	if err != nil {
		return nil, fmt.Errorf("overlay: create scratch dir: %w", err)
	}

	return &Session{
		absRoot:           absRoot,
		scratchDir:        scratchDir,
		claimedFiles:      claimedFiles,
		claimedSet:        claimedSet,
		baseSnapshots:     baseSnapshots,
		seedByRel:         seedByRel,
		seededReadOnlySet: make(map[string]bool),
	}, nil
}

func prepareSessionWithSeed(workDir string, claims []string, seed []FileChange, force BackendKind) (*Session, error) {
	s, err := initBaseSession(workDir, claims, seed)
	if err != nil {
		return nil, err
	}
	absRoot := s.absRoot
	scratchDir := s.scratchDir
	claimedFiles := s.claimedFiles
	seedByRel := s.seedByRel
	_ = absRoot
	fail := func(err error) (*Session, error) {
		_ = os.RemoveAll(scratchDir)
		return nil, err
	}
	useSnapshot := func() (*Session, error) {
		if err := s.buildSnapshot(); err != nil {
			return fail(err)
		}
		s.backend = BackendSnapshotDir
		return s, nil
	}
	useBwrapDirs := func() (*Session, error) {
		s.bwrapPath = getBwrapPath()
		if err := s.buildBwrapDirs(); err != nil {
			return fail(err)
		}
		s.backend = BackendBwrapDirs
		return s, nil
	}
	useFuse := func() bool {
		s.bwrapPath = getBwrapPath()
		if s.tryFuseMount() {
			s.backend = BackendFuseBwrap
			return true
		}
		return false
	}

	if len(seedByRel) > 0 {
		if force == BackendSnapshotDir || len(claimedFiles) == 0 {
			return useSnapshot()
		}
		if len(claimedFiles) > 0 && DetectBwrap() && (force == "" || force == BackendBwrapDirs) {
			return useBwrapDirs()
		}
	}

	switch force {
	case BackendSnapshotDir:
		return useSnapshot()
	case BackendBwrapDirs:
		if DetectBwrap() {
			return useBwrapDirs()
		}
		return useSnapshot()
	case BackendFuseBwrap:
		if DetectBwrap() && DetectFuseOverlayFS() && useFuse() {
			return s, nil
		}
		return useSnapshot()
	}

	if len(claimedFiles) > 0 && DetectBwrap() {
		return useBwrapDirs()
	}
	if len(claimedFiles) == 0 && DetectBwrap() && DetectFuseOverlayFS() {
		if useFuse() {
			return s, nil
		}
		// Fall through cleanly to the snapshot backend.
	}
	return useSnapshot()
}

func canonicalWorkDir(workDir string) (string, error) {
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return "", fmt.Errorf("overlay: resolve workdir %q: %w", workDir, err)
	}
	eval, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("overlay: resolve workdir %q: %w", workDir, err)
	}
	abs = filepath.Clean(eval)
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("overlay: stat workdir %q: %w", workDir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("overlay: workdir %q is not a directory", workDir)
	}
	return abs, nil
}

func captureBase(absRoot, rel string) baseFileSnapshot {
	p := joinRel(absRoot, rel)
	info, err := os.Lstat(p)
	if err != nil {
		return baseFileSnapshot{}
	}
	if info.IsDir() {
		return baseFileSnapshot{exists: true, mode: info.Mode()}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(p)
		if err != nil {
			return baseFileSnapshot{exists: true, mode: info.Mode()}
		}
		return baseFileSnapshot{exists: true, data: []byte(target), mode: info.Mode()}
	}
	if !info.Mode().IsRegular() {
		return baseFileSnapshot{exists: true, mode: info.Mode()}
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return baseFileSnapshot{exists: true, mode: info.Mode()}
	}
	return baseFileSnapshot{exists: true, data: data, mode: info.Mode()}
}

func (s *Session) buildBwrapDirs() error {
	if s.seededReadOnlySet == nil {
		s.seededReadOnlySet = make(map[string]bool)
	}
	seededRels := make([]string, 0, len(s.seedByRel))
	for rel := range s.seedByRel {
		seededRels = append(seededRels, rel)
	}
	slices.Sort(seededRels)
	shadowSet := make(map[string]bool)
	for _, rel := range append(slices.Clone(s.claimedFiles), seededRels...) {
		dir := path.Dir(rel)
		deepest := dir
		for {
			if info, err := os.Stat(joinRel(s.absRoot, deepest)); err == nil && info.IsDir() {
				break
			}
			if deepest == "." {
				break
			}
			deepest = path.Dir(deepest)
		}
		var chain []string
		for cur := deepest; ; cur = path.Dir(cur) {
			chain = append([]string{cur}, chain...)
			if cur == "." {
				break
			}
		}
		for _, c := range chain {
			shadowSet[c] = true
		}
	}

	dirs := make([]string, 0, len(shadowSet))
	for d := range shadowSet {
		dirs = append(dirs, d)
	}
	sort.Slice(dirs, func(i, j int) bool {
		di, dj := relPathDepth(dirs[i]), relPathDepth(dirs[j])
		if di != dj {
			return di < dj
		}
		return dirs[i] < dirs[j]
	})

	for _, sd := range dirs {
		hostDir := joinRel(s.absRoot, sd)
		shadowDir := filepath.Join(s.scratchDir, "dirs", dirKey(sd))
		if err := os.MkdirAll(shadowDir, 0o755); err != nil {
			return fmt.Errorf("overlay: create shadow dir %q: %w", sd, err)
		}
		spec := shadowDirSpec{relDir: sd, hostDir: hostDir, shadowDir: shadowDir}

		entries, err := os.ReadDir(hostDir)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("overlay: read host dir %q: %w", sd, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			hostChild := filepath.Join(hostDir, name)
			shadowChild := filepath.Join(shadowDir, name)

			if sd == "." && (name == ".git" || name == ".graft" || name == ".buckley") {
				if entry.IsDir() {
					if err := os.MkdirAll(shadowChild, 0o755); err != nil {
						return fmt.Errorf("overlay: create stub dir %q: %w", name, err)
					}
				} else if err := os.WriteFile(shadowChild, nil, 0o644); err != nil {
					return fmt.Errorf("overlay: create stub file %q: %w", name, err)
				}
				spec.binds = append(spec.binds, roBindSpec{src: hostChild, dst: hostChild, rw: false})
				continue
			}

			childRel := path.Join(sd, name)

			if sc, seeded := s.seedByRel[childRel]; seeded {
				if sc.Deleted {
					continue
				}
				mode := sc.AfterMode.Perm()
				if mode == 0 {
					mode = 0o644
				}
				if s.claimedSet[childRel] {
					if err := os.WriteFile(shadowChild, sc.After, mode); err != nil {
						return fmt.Errorf("overlay: write seeded claimed %q: %w", childRel, err)
					}
					if err := os.Chmod(shadowChild, mode); err != nil {
						return fmt.Errorf("overlay: chmod seeded claimed %q: %w", childRel, err)
					}
					continue
				}
				seedDir := filepath.Join(s.scratchDir, "seeds")
				if err := os.MkdirAll(seedDir, 0o755); err != nil {
					return fmt.Errorf("overlay: create seed dir: %w", err)
				}
				seedFile := filepath.Join(seedDir, dirKey(childRel))
				if err := os.WriteFile(seedFile, sc.After, mode); err != nil {
					return fmt.Errorf("overlay: write seed %q: %w", childRel, err)
				}
				if err := os.Chmod(seedFile, mode); err != nil {
					return fmt.Errorf("overlay: chmod seed %q: %w", childRel, err)
				}
				if err := os.WriteFile(shadowChild, nil, 0o644); err != nil {
					return fmt.Errorf("overlay: stub seeded %q: %w", childRel, err)
				}
				spec.binds = append(spec.binds, roBindSpec{src: seedFile, dst: hostChild, rw: false})
				s.seededReadOnlySet[childRel] = true
				continue
			}

			if s.claimedSet[childRel] {
				info, err := os.Lstat(hostChild)
				if err != nil {
					return fmt.Errorf("overlay: stat claimed %q: %w", childRel, err)
				}
				switch {
				case info.Mode().IsRegular():
					data, err := os.ReadFile(hostChild)
					if err != nil {
						return fmt.Errorf("overlay: read claimed %q: %w", childRel, err)
					}
					mode := info.Mode().Perm()
					if mode == 0 {
						mode = 0o644
					}
					if err := os.WriteFile(shadowChild, data, mode); err != nil {
						return fmt.Errorf("overlay: copy claimed %q: %w", childRel, err)
					}
					if err := os.Chmod(shadowChild, mode); err != nil {
						return fmt.Errorf("overlay: chmod claimed copy %q: %w", childRel, err)
					}
				case info.IsDir():
					if err := os.MkdirAll(shadowChild, 0o755); err != nil {
						return fmt.Errorf("overlay: create claimed dir %q: %w", childRel, err)
					}
				case info.Mode()&os.ModeSymlink != 0:
					target, err := os.Readlink(hostChild)
					if err != nil {
						return fmt.Errorf("overlay: readlink claimed %q: %w", childRel, err)
					}
					if err := os.Symlink(target, shadowChild); err != nil {
						return fmt.Errorf("overlay: recreate claimed symlink %q: %w", childRel, err)
					}
				default:
					if err := os.WriteFile(shadowChild, nil, 0o644); err != nil {
						return fmt.Errorf("overlay: stub claimed %q: %w", childRel, err)
					}
				}
				continue
			}

			if shadowSet[childRel] {
				if err := os.MkdirAll(shadowChild, 0o755); err != nil {
					return fmt.Errorf("overlay: create shadow stub %q: %w", childRel, err)
				}
				continue
			}

			typ := entry.Type()
			if typ == fs.ModeIrregular {
				info, err := os.Lstat(hostChild)
				if err != nil {
					return fmt.Errorf("overlay: stat %q: %w", childRel, err)
				}
				typ = info.Mode()
			}
			if typ&os.ModeSymlink != 0 {
				target, err := os.Readlink(hostChild)
				if err != nil {
					return fmt.Errorf("overlay: readlink %q: %w", childRel, err)
				}
				if err := os.Symlink(target, shadowChild); err != nil {
					return fmt.Errorf("overlay: recreate symlink %q: %w", childRel, err)
				}
				continue
			}
			if typ.IsDir() {
				if err := os.MkdirAll(shadowChild, 0o755); err != nil {
					return fmt.Errorf("overlay: create dir stub %q: %w", childRel, err)
				}
				spec.binds = append(spec.binds, roBindSpec{src: hostChild, dst: hostChild, rw: false})
				continue
			}
			// Regular (or other) sibling: 0-byte stub shadowed by a
			// read-only bind so writes fail with EROFS in the sandbox.
			if err := os.WriteFile(shadowChild, nil, 0o644); err != nil {
				return fmt.Errorf("overlay: create stub file %q: %w", childRel, err)
			}
			spec.binds = append(spec.binds, roBindSpec{src: hostChild, dst: hostChild, rw: false})
		}
		s.shadowDirs = append(s.shadowDirs, spec)
	}

	// Ensure parent dirs inside the deepest applicable shadow exist for
	// claimed files whose parent subdirs do not yet exist on the host.
	for _, rel := range s.claimedFiles {
		parent := path.Dir(rel)
		bestIdx := -1
		bestLen := -1
		for i, sd := range s.shadowDirs {
			if sd.relDir == "." || parent == sd.relDir || strings.HasPrefix(parent, sd.relDir+"/") {
				if len(sd.relDir) > bestLen {
					bestLen = len(sd.relDir)
					bestIdx = i
				}
			}
		}
		if bestIdx < 0 {
			continue
		}
		sd := s.shadowDirs[bestIdx]
		var sub string
		switch {
		case sd.relDir == ".":
			sub = parent
		case parent == sd.relDir:
			sub = "."
		default:
			sub = strings.TrimPrefix(parent, sd.relDir+"/")
		}
		if sub == "." || sub == "" {
			continue
		}
		if err := os.MkdirAll(filepath.Join(sd.shadowDir, filepath.FromSlash(sub)), 0o755); err != nil {
			return fmt.Errorf("overlay: create parent dirs for %q: %w", rel, err)
		}
	}

	// Seeded files that do not exist on the host are not handled by the
	// entries loop above; create them in the applicable shadow.
	seededKeys := make([]string, 0, len(s.seedByRel))
	for rel := range s.seedByRel {
		seededKeys = append(seededKeys, rel)
	}
	slices.Sort(seededKeys)
	for _, rel := range seededKeys {
		sc := s.seedByRel[rel]
		if sc.Deleted {
			continue
		}
		if _, lerr := os.Lstat(joinRel(s.absRoot, rel)); !os.IsNotExist(lerr) {
			continue
		}
		parent := path.Dir(rel)
		bestIdx := -1
		bestLen := -1
		for i, sd := range s.shadowDirs {
			if sd.relDir == "." || parent == sd.relDir || strings.HasPrefix(parent, sd.relDir+"/") {
				if len(sd.relDir) > bestLen {
					bestLen = len(sd.relDir)
					bestIdx = i
				}
			}
		}
		if bestIdx < 0 {
			continue
		}
		sd := s.shadowDirs[bestIdx]
		var sub string
		switch {
		case sd.relDir == ".":
			sub = parent
		case parent == sd.relDir:
			sub = "."
		default:
			sub = strings.TrimPrefix(parent, sd.relDir+"/")
		}
		if sub != "." && sub != "" {
			if err := os.MkdirAll(filepath.Join(sd.shadowDir, filepath.FromSlash(sub)), 0o755); err != nil {
				return fmt.Errorf("overlay: create parent dirs for %q: %w", rel, err)
			}
		}
		subFile := rel
		if sd.relDir != "." {
			subFile = strings.TrimPrefix(rel, sd.relDir+"/")
		}
		p := filepath.Join(sd.shadowDir, filepath.FromSlash(subFile))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return fmt.Errorf("overlay: create parent dirs for %q: %w", rel, err)
		}
		mode := sc.AfterMode.Perm()
		if mode == 0 {
			mode = 0o644
		}
		if s.claimedSet[rel] {
			if err := os.WriteFile(p, sc.After, mode); err != nil {
				return fmt.Errorf("overlay: write seeded claimed %q: %w", rel, err)
			}
			if err := os.Chmod(p, mode); err != nil {
				return fmt.Errorf("overlay: chmod seeded claimed %q: %w", rel, err)
			}
			continue
		}
		seedDir := filepath.Join(s.scratchDir, "seeds")
		if err := os.MkdirAll(seedDir, 0o755); err != nil {
			return fmt.Errorf("overlay: create seed dir: %w", err)
		}
		seedFile := filepath.Join(seedDir, dirKey(rel))
		if err := os.WriteFile(seedFile, sc.After, mode); err != nil {
			return fmt.Errorf("overlay: write seed %q: %w", rel, err)
		}
		if err := os.Chmod(seedFile, mode); err != nil {
			return fmt.Errorf("overlay: chmod seed %q: %w", rel, err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			return fmt.Errorf("overlay: stub seeded %q: %w", rel, err)
		}
		s.shadowDirs[bestIdx].binds = append(s.shadowDirs[bestIdx].binds, roBindSpec{src: seedFile, dst: joinRel(s.absRoot, rel), rw: false})
		s.seededReadOnlySet[rel] = true
	}
	return nil
}

func (s *Session) tryFuseMount() bool {
	upper := filepath.Join(s.scratchDir, "upper")
	work := filepath.Join(s.scratchDir, "work")
	merged := filepath.Join(s.scratchDir, "merged")
	for _, d := range []string{upper, work, merged} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return false
		}
	}
	fusePath := fuseResolvedPath
	if fusePath == "" {
		p, err := exec.LookPath("fuse-overlayfs")
		if err != nil {
			_ = os.RemoveAll(upper)
			_ = os.RemoveAll(work)
			_ = os.RemoveAll(merged)
			return false
		}
		fusePath = p
	}
	cmd := exec.Command(fusePath, "-o", fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", s.absRoot, upper, work), merged)
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(upper)
		_ = os.RemoveAll(work)
		_ = os.RemoveAll(merged)
		return false
	}
	s.fuseUpper = upper
	s.fuseWork = work
	s.fuseMerged = merged
	s.fuseMounted = true
	return true
}

// snapshotManifest is a shared, bounded cache of one repo walk:
// the entry list (with per-file SHA-256) needed to materialise a
// snapshot tree, so concurrent workers preparing snapshots of the
// same root do not each repeat a full WalkDir + hash of the repo.
// A manifest is reused only while it is younger than
// snapshotManifestTTL, its git-index/root stamp still matches, and
// every recorded dir/file still stats identically (which also
// catches creations, edits and renames since the walk).
type snapshotEntryKind uint8

const (
	snapshotEntryDir snapshotEntryKind = iota
	snapshotEntryFile
	snapshotEntrySymlink
	// snapshotEntryGitSymlinkDir is a .git/node_modules directory
	// symlinked into the snapshot as a whole instead of copied.
	snapshotEntryGitSymlinkDir
)

type snapshotManifestEntry struct {
	rel             string
	kind            snapshotEntryKind
	mode            os.FileMode
	size            int64
	modTimeUnixNano int64
	hash            [32]byte
	hasHash         bool
	linkTarget      string
}

type snapshotManifest struct {
	root    string
	stamp   string
	builtAt time.Time
	entries []snapshotManifestEntry
}

const (
	maxSnapshotManifestEntries = 16384
	maxSnapshotManifests       = 4
)

// snapshotManifestTTL bounds how long a shared walk may be reused.
// It is a variable (not a constant) so tests can shrink it.
var snapshotManifestTTL = 2 * time.Second

type snapshotManifestCall struct {
	done     chan struct{}
	manifest *snapshotManifest
	err      error
}

var snapshotManifests struct {
	mu       sync.Mutex
	cache    map[string]*snapshotManifest
	inflight map[string]*snapshotManifestCall
}

// snapshotManifestStamp is a cheap change stamp for a repo root: the
// root directory plus the git index/HEAD stats. Per-entry stat
// validation in (*snapshotManifest).validate covers the rest.
func snapshotManifestStamp(absRoot string) string {
	var b strings.Builder
	writeStat := func(p string) {
		if info, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%d:%d;", info.Size(), info.ModTime().UnixNano())
		} else {
			b.WriteString("-;")
		}
	}
	writeStat(absRoot)
	writeStat(filepath.Join(absRoot, ".git", "index"))
	writeStat(filepath.Join(absRoot, ".git", "HEAD"))
	return b.String()
}

func (m *snapshotManifest) validate(absRoot string) bool {
	if m == nil || snapshotManifestStamp(absRoot) != m.stamp {
		return false
	}
	if time.Since(m.builtAt) > snapshotManifestTTL {
		return false
	}
	for _, e := range m.entries {
		info, err := os.Lstat(joinRel(absRoot, e.rel))
		if err != nil {
			return false
		}
		switch e.kind {
		case snapshotEntryDir, snapshotEntryGitSymlinkDir:
			if !info.IsDir() || info.ModTime().UnixNano() != e.modTimeUnixNano {
				return false
			}
		case snapshotEntrySymlink:
			if info.Mode()&os.ModeSymlink == 0 || info.ModTime().UnixNano() != e.modTimeUnixNano {
				return false
			}
		case snapshotEntryFile:
			if !info.Mode().IsRegular() || info.Size() != e.size ||
				info.ModTime().UnixNano() != e.modTimeUnixNano ||
				info.Mode().Perm() != e.mode.Perm() {
				return false
			}
		}
	}
	return true
}

func hashFileSha256(path string) ([32]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return [32]byte{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return [32]byte{}, err
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// buildSnapshotManifest walks absRoot once, recording every entry
// needed to materialise a snapshot tree (mirroring the exclusions
// buildSnapshot has always applied) and hashing regular files.
func buildSnapshotManifest(absRoot string) (*snapshotManifest, error) {
	m := &snapshotManifest{root: absRoot, stamp: snapshotManifestStamp(absRoot)}
	err := filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(absRoot, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		// Symlink .git and node_modules dirs instead of copying them.
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			info, err := os.Lstat(p)
			if err != nil {
				return fmt.Errorf("overlay: snapshot stat %q: %w", relSlash, err)
			}
			m.entries = append(m.entries, snapshotManifestEntry{
				rel: relSlash, kind: snapshotEntryGitSymlinkDir,
				mode: info.Mode(), modTimeUnixNano: info.ModTime().UnixNano(),
			})
			return filepath.SkipDir
		}

		if shouldIgnoreRel(relSlash) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		if d.IsDir() {
			mode := os.FileMode(0o755)
			var modTimeUnixNano int64
			if info, err := d.Info(); err == nil {
				if info.Mode().Perm() != 0 {
					mode = info.Mode().Perm()
				}
				modTimeUnixNano = info.ModTime().UnixNano()
			}
			m.entries = append(m.entries, snapshotManifestEntry{
				rel: relSlash, kind: snapshotEntryDir,
				mode: mode, modTimeUnixNano: modTimeUnixNano,
			})
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return fmt.Errorf("overlay: snapshot stat %q: %w", relSlash, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return fmt.Errorf("overlay: snapshot readlink %q: %w", relSlash, err)
			}
			m.entries = append(m.entries, snapshotManifestEntry{
				rel: relSlash, kind: snapshotEntrySymlink,
				mode: info.Mode(), modTimeUnixNano: info.ModTime().UnixNano(),
				linkTarget: target,
			})
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		hash, err := hashFileSha256(p)
		if err != nil {
			return fmt.Errorf("overlay: snapshot read %q: %w", relSlash, err)
		}
		m.entries = append(m.entries, snapshotManifestEntry{
			rel: relSlash, kind: snapshotEntryFile,
			mode: info.Mode(), size: info.Size(),
			modTimeUnixNano: info.ModTime().UnixNano(),
			hash:            hash, hasHash: true,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.builtAt = time.Now()
	return m, nil
}

// getSnapshotManifest returns a valid shared manifest for absRoot,
// coalescing concurrent builders onto a single walk (singleflight)
// and bounding the cache to maxSnapshotManifests roots (oldest
// evicted first). Manifests over the entry bound are built and
// returned to their caller but not cached.
func getSnapshotManifest(absRoot string) (*snapshotManifest, error) {
	for {
		snapshotManifests.mu.Lock()
		if snapshotManifests.cache == nil {
			snapshotManifests.cache = make(map[string]*snapshotManifest)
		}
		if snapshotManifests.inflight == nil {
			snapshotManifests.inflight = make(map[string]*snapshotManifestCall)
		}
		candidate := snapshotManifests.cache[absRoot]
		if call := snapshotManifests.inflight[absRoot]; call != nil {
			snapshotManifests.mu.Unlock()
			<-call.done
			if call.err != nil {
				return nil, call.err
			}
			if call.manifest != nil {
				return call.manifest, nil
			}
			continue
		}
		snapshotManifests.mu.Unlock()

		if candidate != nil && candidate.validate(absRoot) {
			return candidate, nil
		}

		snapshotManifests.mu.Lock()
		if snapshotManifests.inflight == nil {
			snapshotManifests.inflight = make(map[string]*snapshotManifestCall)
		}
		if call := snapshotManifests.inflight[absRoot]; call != nil {
			snapshotManifests.mu.Unlock()
			<-call.done
			if call.err != nil {
				return nil, call.err
			}
			if call.manifest != nil {
				return call.manifest, nil
			}
			continue
		}
		call := &snapshotManifestCall{done: make(chan struct{})}
		snapshotManifests.inflight[absRoot] = call
		snapshotManifests.mu.Unlock()

		manifest, err := buildSnapshotManifest(absRoot)
		call.manifest = manifest
		call.err = err

		snapshotManifests.mu.Lock()
		delete(snapshotManifests.inflight, absRoot)
		if err == nil && manifest != nil && len(manifest.entries) <= maxSnapshotManifestEntries {
			if snapshotManifests.cache == nil {
				snapshotManifests.cache = make(map[string]*snapshotManifest)
			}
			snapshotManifests.cache[absRoot] = manifest
			for len(snapshotManifests.cache) > maxSnapshotManifests {
				var oldestKey string
				var oldest time.Time
				first := true
				for k, v := range snapshotManifests.cache {
					if first || v.builtAt.Before(oldest) {
						oldestKey, oldest, first = k, v.builtAt, false
					}
				}
				delete(snapshotManifests.cache, oldestKey)
			}
		}
		snapshotManifests.mu.Unlock()
		close(call.done)
		if err != nil {
			return nil, err
		}
		return manifest, nil
	}
}

// materializeSnapshotFile places src's contents at dest in a fresh
// snapshot tree and returns the file's SHA-256.
//
// Hardlinking (os.Link) is used only when it cannot let a snapshot
// edit mutate the live repo file: the path must be unclaimed
// (logically read-only in the snapshot), the source mode must
// already be read-only (a chmod on a hardlink would also chmod the
// live inode, so it is never used to make a link read-only), and
// the process must not be root (root bypasses write permission).
// Claimed/writable paths are always isolated copies. Any link
// failure (EXDEV across devices, unsupported FS, ...) falls back
// cleanly to a streaming copy.
func materializeSnapshotFile(src, dest string, e snapshotManifestEntry, claimed bool) ([32]byte, error) {
	mode := e.mode.Perm()
	if mode == 0 {
		mode = 0o644
	}
	readOnly := e.mode.Perm()&0o222 == 0
	if !claimed && readOnly && os.Geteuid() != 0 {
		if err := os.Link(src, dest); err == nil {
			return e.hash, nil
		}
		// Fall through to the streaming copy below.
	}
	return copySnapshotFile(src, dest, e, mode)
}

// copySnapshotFile streams src to a brand-new dest inode (never a
// hardlink to the live file, so in-place edits in the snapshot can
// never mutate the live repo file), hashing as it goes. When the
// source still stats identically to the manifest entry, the
// manifest hash is reused and only the data copy is streamed.
func copySnapshotFile(src, dest string, e snapshotManifestEntry, mode os.FileMode) ([32]byte, error) {
	srcF, err := os.Open(src)
	if err != nil {
		return [32]byte{}, fmt.Errorf("overlay: snapshot read %q: %w", e.rel, err)
	}
	defer srcF.Close()

	reuseHash := false
	if e.hasHash {
		if info, serr := srcF.Stat(); serr == nil && info.Size() == e.size &&
			info.ModTime().UnixNano() == e.modTimeUnixNano {
			reuseHash = true
		}
	}

	dstF, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return [32]byte{}, fmt.Errorf("overlay: snapshot write %q: %w", e.rel, err)
	}
	var hash [32]byte
	if reuseHash {
		_, err = io.Copy(dstF, srcF)
		hash = e.hash
	} else {
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(dstF, h), srcF)
		copy(hash[:], h.Sum(nil))
	}
	if cerr := dstF.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return [32]byte{}, fmt.Errorf("overlay: snapshot write %q: %w", e.rel, err)
	}
	// dest is a freshly created copy (never a hardlink to the host
	// file), so chmod here cannot affect the host inode.
	if err := os.Chmod(dest, mode); err != nil {
		return [32]byte{}, fmt.Errorf("overlay: snapshot chmod %q: %w", e.rel, err)
	}
	return hash, nil
}

func (s *Session) buildSnapshot() error {
	tree := filepath.Join(s.scratchDir, "tree")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		return fmt.Errorf("overlay: create snapshot tree: %w", err)
	}
	s.snapshotTree = tree
	s.snapshotHashes = make(map[string][32]byte)
	s.snapshotModes = make(map[string]os.FileMode)

	manifest, err := getSnapshotManifest(s.absRoot)
	if err != nil {
		return fmt.Errorf("overlay: build snapshot: %w", err)
	}
	for _, e := range manifest.entries {
		src := joinRel(s.absRoot, e.rel)
		dest := joinRel(tree, e.rel)
		switch e.kind {
		case snapshotEntryGitSymlinkDir:
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return fmt.Errorf("overlay: snapshot parent for %q: %w", e.rel, err)
			}
			if err := os.Symlink(src, dest); err != nil {
				return fmt.Errorf("overlay: symlink snapshot %q: %w", e.rel, err)
			}
		case snapshotEntryDir:
			mode := e.mode.Perm()
			if mode == 0 {
				mode = 0o755
			}
			if err := os.MkdirAll(dest, mode); err != nil {
				return err
			}
		case snapshotEntrySymlink:
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(e.linkTarget, dest); err != nil {
				return fmt.Errorf("overlay: snapshot symlink %q: %w", e.rel, err)
			}
		case snapshotEntryFile:
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			hash, err := materializeSnapshotFile(src, dest, e, s.claimedSet[e.rel])
			if err != nil {
				return err
			}
			s.snapshotHashes[e.rel] = hash
			s.snapshotModes[e.rel] = e.mode
		}
	}

	seededKeys := make([]string, 0, len(s.seedByRel))
	for rel := range s.seedByRel {
		seededKeys = append(seededKeys, rel)
	}
	slices.Sort(seededKeys)
	for _, rel := range seededKeys {
		sc := s.seedByRel[rel]
		dest := joinRel(s.snapshotTree, rel)
		if sc.Deleted {
			_ = os.Remove(dest)
			delete(s.snapshotHashes, rel)
			delete(s.snapshotModes, rel)
			continue
		}
		mode := sc.AfterMode.Perm()
		if mode == 0 {
			mode = 0o644
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return fmt.Errorf("overlay: snapshot write %q: %w", rel, err)
		}
		if err := os.WriteFile(dest, sc.After, mode); err != nil {
			return fmt.Errorf("overlay: snapshot write %q: %w", rel, err)
		}
		if err := os.Chmod(dest, mode); err != nil {
			return fmt.Errorf("overlay: snapshot chmod %q: %w", rel, err)
		}
		s.snapshotHashes[rel] = sha256.Sum256(sc.After)
		s.snapshotModes[rel] = mode
	}
	return nil
}

// PrepareCombinedSession prepares a session claiming every path in
// changes and applies each change to the writable layer.
func PrepareCombinedSession(workDir string, changes []FileChange) (*Session, error) {
	seen := make(map[string]bool)
	var claims []string
	for _, ch := range changes {
		rel := stripDeclSuffix(ch.RelPath)
		if !seen[rel] {
			seen[rel] = true
			claims = append(claims, rel)
		}
	}
	s, err := PrepareSession(workDir, claims)
	if err != nil {
		return nil, err
	}
	for _, ch := range changes {
		rel := stripDeclSuffix(ch.RelPath)
		if err := ValidateRelPath(rel); err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("overlay: invalid combined path %q: %w", ch.RelPath, err)
		}
		p, werr := s.writablePathFor(rel)
		if werr != nil {
			_ = s.Close()
			return nil, fmt.Errorf("overlay: combined writable path %q: %w", rel, werr)
		}
		if err := ensureConfinedHostTarget(s.writableRootForPath(p), p); err != nil {
			_ = s.Close()
			return nil, err
		}
		if ch.Deleted {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				_ = s.Close()
				return nil, fmt.Errorf("overlay: delete combined %q: %w", rel, err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("overlay: combined parent %q: %w", rel, err)
		}
		mode := ch.AfterMode.Perm()
		if mode == 0 {
			mode = 0o644
		}
		if err := os.WriteFile(p, ch.After, mode); err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("overlay: apply combined %q: %w", rel, err)
		}
		if err := os.Chmod(p, mode); err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("overlay: chmod combined %q: %w", rel, err)
		}
	}
	return s, nil
}

func (s *Session) writableRootForPath(p string) string {
	switch s.backend {
	case BackendFuseBwrap:
		return s.fuseMerged
	case BackendBwrapDirs:
		for _, sd := range s.shadowDirs {
			if p == sd.shadowDir || strings.HasPrefix(p, sd.shadowDir+string(filepath.Separator)) {
				return sd.shadowDir
			}
		}
		return s.scratchDir
	case BackendCells:
		if s.cellInst != nil {
			return s.cellInst.UpperDir()
		}
		return ""
	default:
		return s.snapshotTree
	}
}

func (s *Session) writablePathFor(rel string) (string, error) {
	rel = stripDeclSuffix(rel)
	switch s.backend {
	case BackendFuseBwrap:
		if strings.TrimSpace(s.fuseMerged) == "" {
			return "", fmt.Errorf("overlay: empty fuse merged root")
		}
		return joinRel(s.fuseMerged, rel), nil
	case BackendBwrapDirs:
		bestIdx := -1
		bestLen := -1
		for i, sd := range s.shadowDirs {
			if sd.relDir == "." || rel == sd.relDir || strings.HasPrefix(rel, sd.relDir+"/") {
				if len(sd.relDir) > bestLen {
					bestLen = len(sd.relDir)
					bestIdx = i
				}
			}
		}
		if bestIdx < 0 {
			if len(s.shadowDirs) > 0 {
				return filepath.Join(s.shadowDirs[0].shadowDir, filepath.FromSlash(rel)), nil
			}
			if strings.TrimSpace(s.scratchDir) == "" {
				return "", fmt.Errorf("overlay: no writable shadow or scratch directory")
			}
			return joinRel(s.scratchDir, rel), nil
		}
		sd := s.shadowDirs[bestIdx]
		var sub string
		switch {
		case sd.relDir == ".":
			sub = rel
		case rel == sd.relDir:
			sub = "."
		default:
			sub = strings.TrimPrefix(rel, sd.relDir+"/")
		}
		if sub == "." || sub == "" {
			return sd.shadowDir, nil
		}
		return filepath.Join(sd.shadowDir, filepath.FromSlash(sub)), nil
	default:
		if s.snapshotTree != "" {
			return joinRel(s.snapshotTree, rel), nil
		}
		return "", fmt.Errorf("overlay: no writable overlay root for %q", rel)
	}
}

const maxConfinedSymlinkHops = 40

func ensureConfinedHostTarget(rootAbs, target string) error {
	if strings.TrimSpace(rootAbs) == "" {
		return fmt.Errorf("overlay: empty containment root")
	}
	if strings.TrimSpace(target) == "" {
		return fmt.Errorf("overlay: empty target path")
	}
	evalRoot, err := resolveConfinedPathHops(rootAbs, maxConfinedSymlinkHops)
	if err != nil {
		return fmt.Errorf("overlay: resolve containment root %q: %w", rootAbs, err)
	}
	evalTarget, err := resolveConfinedPathHops(target, maxConfinedSymlinkHops)
	if err != nil {
		return fmt.Errorf("overlay: resolve target %q: %w", target, err)
	}
	rel, err := filepath.Rel(evalRoot, evalTarget)
	if err != nil || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("overlay: target %q escapes root %q", target, rootAbs)
	}
	return nil
}

func resolveConfinedPathHops(path string, hops int) (string, error) {
	if hops < 0 {
		return "", fmt.Errorf("too many levels of symbolic links resolving %q", path)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	cleanPath := filepath.Clean(absPath)
	resolved, err := filepath.EvalSymlinks(cleanPath)
	if err == nil {
		return resolved, nil
	}

	var missing []string
	cur := cleanPath
	for {
		if !os.IsNotExist(err) {
			return "", err
		}
		if info, lerr := os.Lstat(cur); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			linkTarget, rerr := os.Readlink(cur)
			if rerr != nil {
				return "", rerr
			}
			if !filepath.IsAbs(linkTarget) {
				linkTarget = filepath.Join(filepath.Dir(cur), linkTarget)
			}
			for i := len(missing) - 1; i >= 0; i-- {
				linkTarget = filepath.Join(linkTarget, missing[i])
			}
			return resolveConfinedPathHops(linkTarget, hops-1)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
		resolved, err = filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
	}
}

// Backend returns the session backend kind.
func (s *Session) Backend() BackendKind {
	if s == nil {
		return ""
	}
	return s.backend
}

// Root returns the effective workspace root for the session: the
// snapshot tree for the snapshot backend, otherwise the canonical
// host workdir (bind-mounted over the writable layer under bwrap).
func (s *Session) Root() string {
	if s == nil {
		return ""
	}
	if s.backend == BackendSnapshotDir && s.snapshotTree != "" {
		return s.snapshotTree
	}
	return s.absRoot
}

// HostPathToLive maps a host path resolved by this session back to its live
// workspace path under s.absRoot so edit guards track workspace-relative claims.
func (s *Session) HostPathToLive(hostPath string) (string, bool) {
	if s == nil {
		return "", false
	}
	clean := filepath.Clean(strings.TrimSpace(hostPath))
	if clean == "" {
		return "", false
	}
	if s.absRoot != "" {
		if rel, err := filepath.Rel(s.absRoot, clean); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return clean, true
		}
	}
	switch s.backend {
	case BackendSnapshotDir:
		if s.snapshotTree != "" {
			if rel, err := filepath.Rel(s.snapshotTree, clean); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return filepath.Join(s.absRoot, rel), true
			}
		}
	case BackendFuseBwrap:
		if s.fuseMerged != "" {
			if rel, err := filepath.Rel(s.fuseMerged, clean); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return filepath.Join(s.absRoot, rel), true
			}
		}
	case BackendBwrapDirs:
		for _, sd := range s.shadowDirs {
			if rel, err := filepath.Rel(sd.shadowDir, clean); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				if sd.relDir == "." {
					return filepath.Join(s.absRoot, rel), true
				}
				return filepath.Join(s.absRoot, filepath.FromSlash(sd.relDir), rel), true
			}
		}
	case BackendCells:
		return s.hostPathToLiveCell(clean)
	}
	return "", false
}

// ResolveHostPath translates a workspace-relative path to the host path
// backing the session view for that file. The writable result reports
// whether writes through that path stay inside the session overlay
// rather than landing on the live workdir.
func (s *Session) ResolveHostPath(rel string) (string, bool, error) {
	if s == nil {
		return "", false, fmt.Errorf("overlay: nil session")
	}
	rel = cleanOverlayRel(stripDeclSuffix(rel))
	if err := ValidateRelPath(rel); err != nil {
		return "", false, fmt.Errorf("overlay: invalid path %q: %w", rel, err)
	}
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return "", false, errSessionClosed
	}
	backend := s.backend
	if backend == BackendCells {
		// resolveCellHostPath acquires s.mu.Lock() itself, so the read
		// lock must be dropped first to avoid self-deadlock. Close
		// takes the write lock, so it cannot interleave with the
		// cell resolution; the re-check below reports a close that
		// landed between the two lock holds.
		s.mu.RUnlock()
		p, writable, err := s.resolveCellHostPath(rel)
		if err != nil {
			return "", false, err
		}
		s.mu.RLock()
		closed := s.closed
		s.mu.RUnlock()
		if closed {
			return "", false, errSessionClosed
		}
		return p, writable, nil
	}
	defer s.mu.RUnlock()
	switch backend {
	case BackendSnapshotDir:
		p := joinRel(s.snapshotTree, rel)
		if err := ensureConfinedHostTarget(s.snapshotTree, p); err != nil {
			return "", false, err
		}
		return p, true, nil
	case BackendFuseBwrap:
		p := joinRel(s.fuseMerged, rel)
		if err := ensureConfinedHostTarget(s.fuseMerged, p); err != nil {
			return "", false, err
		}
		return p, true, nil
	case BackendBwrapDirs:
		if s.seededReadOnlySet[rel] {
			return filepath.Join(s.scratchDir, "seeds", dirKey(rel)), false, nil
		}
		liveHost := joinRel(s.absRoot, rel)
		for _, sd := range s.shadowDirs {
			for _, b := range sd.binds {
				if !b.rw && (liveHost == b.dst || strings.HasPrefix(liveHost, b.dst+string(filepath.Separator))) {
					return liveHost, false, nil
				}
			}
		}
		for _, sd := range s.shadowDirs {
			if sd.relDir == "." {
				if len(s.claimedSet) == 0 || sessionClaimCovers(s.claimedSet, rel) {
					p, err := s.writablePathFor(rel)
					if err != nil {
						return "", false, err
					}
					if cerr := ensureConfinedHostTarget(s.writableRootForPath(p), p); cerr != nil {
						return "", false, cerr
					}
					return p, true, nil
				}
				continue
			}
			if rel == sd.relDir || strings.HasPrefix(rel, sd.relDir+"/") {
				p, err := s.writablePathFor(rel)
				if err != nil {
					return "", false, err
				}
				if cerr := ensureConfinedHostTarget(s.writableRootForPath(p), p); cerr != nil {
					return "", false, cerr
				}
				return p, true, nil
			}
		}
		return liveHost, false, nil
	default:
		return joinRel(s.absRoot, rel), false, nil
	}
}

func sessionClaimCovers(claimed map[string]bool, rel string) bool {
	if claimed[rel] {
		return true
	}
	for cur := path.Dir(rel); cur != "." && cur != "/" && cur != ""; cur = path.Dir(cur) {
		if claimed[cur] {
			return true
		}
	}
	return false
}

// ReadFile reads rel through the session view: claimed files come from
// the writable overlay layer and unclaimed files from the live workdir.
func (s *Session) ReadFile(rel string) ([]byte, error) {
	absPath, _, err := s.ResolveHostPath(rel)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("overlay: read %q: %w", rel, err)
	}
	return data, nil
}

// WriteFile writes data to rel through the session view. It refuses
// paths that resolve outside the claimed, writable layer so unclaimed
// files on the live workdir stay read-only.
func (s *Session) WriteFile(rel string, data []byte, perm os.FileMode) error {
	absPath, writable, err := s.ResolveHostPath(rel)
	if err != nil {
		return err
	}
	if !writable {
		return fmt.Errorf("overlay: refusing write to read-only path %q outside claimed resources", rel)
	}
	mode := perm.Perm()
	if mode == 0 {
		mode = 0o644
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return fmt.Errorf("overlay: create parent dir for %q: %w", rel, err)
	}
	if err := os.WriteFile(absPath, data, mode); err != nil {
		return fmt.Errorf("overlay: write %q: %w", rel, err)
	}
	if err := os.Chmod(absPath, mode); err != nil {
		return fmt.Errorf("overlay: chmod %q: %w", rel, err)
	}
	return nil
}

func isSafeWritableCacheDir(dir string) bool {
	if dir == "" || !filepath.IsAbs(dir) {
		return false
	}
	clean := filepath.Clean(dir)
	switch clean {
	case "/", "/etc", "/usr", "/bin", "/lib", "/lib64", "/sbin", "/var", "/dev", "/proc", "/sys", "/root":
		return false
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cleanHome := filepath.Clean(home)
		if clean == cleanHome {
			return false
		}
		for _, sub := range []string{".ssh", ".aws", ".gnupg"} {
			sens := filepath.Join(cleanHome, sub)
			if clean == sens || strings.HasPrefix(clean, sens+string(filepath.Separator)) {
				return false
			}
		}
	}
	return dirExists(clean)
}

func resolveWritableBuildCacheDirs() (goCache, cargoTarget string) {
	if env := strings.TrimSpace(os.Getenv("GOCACHE")); env != "" && isSafeWritableCacheDir(env) {
		goCache = filepath.Clean(env)
	} else if ucd, err := os.UserCacheDir(); err == nil && ucd != "" {
		cand := filepath.Join(ucd, "go-build")
		if isSafeWritableCacheDir(cand) {
			goCache = filepath.Clean(cand)
		}
	}
	if env := strings.TrimSpace(os.Getenv("CARGO_TARGET_DIR")); env != "" && isSafeWritableCacheDir(env) {
		cargoTarget = filepath.Clean(env)
	}
	return goCache, cargoTarget
}

func (s *Session) bwrapBaseArgs() []string {
	args := []string{
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
		"--setenv", "TMPDIR", "/tmp",
		"--setenv", "GOTMPDIR", "/tmp",
		"--die-with-parent",
	}
	goCache, cargoTarget := resolveWritableBuildCacheDirs()
	if goCache != "" {
		args = append(args, "--bind", goCache, goCache)
	} else {
		args = append(args, "--setenv", "GOCACHE", "/tmp/go-build")
	}
	if cargoTarget != "" {
		args = append(args, "--bind", cargoTarget, cargoTarget)
	}
	return args
}

func (s *Session) credentialMaskArgs() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	var out []string
	for _, sub := range []string{".ssh", ".aws", ".gnupg"} {
		p := filepath.Join(home, sub)
		if s.absRoot == p || strings.HasPrefix(s.absRoot, p+string(filepath.Separator)) {
			continue
		}
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			out = append(out, "--tmpfs", p)
		}
	}
	return out
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// WrapCommand wraps command for execution inside the session overlay.
// It returns the binary to run, its arguments, and the working
// directory to run it in.
func (s *Session) WrapCommand(command string, args []string) (string, []string, string) {
	if s == nil {
		return command, args, ""
	}
	// WrapCommand has no error return, so a closed session yields a
	// command that fails immediately and clearly instead of a bwrap
	// prefix (or snapshot path) pointing at scratch space that
	// Close is concurrently removing. Running the raw command
	// unwrapped in the live repo would silently bypass isolation.
	closedResult := func() (string, []string, string) {
		return "false", []string{"overlay: session closed"}, ""
	}
	bin := s.bwrapPath
	if bin == "" && (s.backend == BackendBwrapDirs || s.backend == BackendFuseBwrap) {
		bin = getBwrapPath()
	}

	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return closedResult()
	}
	switch s.backend {
	case BackendBwrapDirs, BackendFuseBwrap:
		if s.cachedBwrapPrefix != nil {
			prefix := s.cachedBwrapPrefix
			root := s.absRoot
			out := make([]string, 0, len(prefix)+1+len(args))
			out = append(out, prefix...)
			out = append(out, command)
			out = append(out, args...)
			s.mu.RUnlock()
			return bin, out, root
		}
		s.mu.RUnlock()

		// Slow path: populate the cached prefix under the write lock,
		// re-checking closed because Close may have won the race
		// after the read lock was dropped.
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return closedResult()
		}
		if s.cachedBwrapPrefix == nil {
			out := s.bwrapBaseArgs()
			out = append(out, s.credentialMaskArgs()...)
			if s.backend == BackendFuseBwrap {
				out = append(out, "--bind", s.fuseMerged, s.absRoot)
				if p := joinRel(s.absRoot, ".git"); dirExists(p) {
					out = append(out, "--ro-bind", p, p)
				}
			} else {
				out = append(out, "--ro-bind", s.absRoot, s.absRoot)
				for _, sd := range s.shadowDirs {
					out = append(out, "--bind", sd.shadowDir, sd.hostDir)
					for _, b := range sd.binds {
						flag := "--ro-bind"
						if b.rw {
							flag = "--bind"
						}
						out = append(out, flag, b.src, b.dst)
					}
				}
			}
			for _, name := range []string{".graft", ".buckley"} {
				p := joinRel(s.absRoot, name)
				if dirExists(p) {
					out = append(out, "--bind", p, p)
				}
			}
			out = append(out, "--chdir", s.absRoot, "--")
			s.cachedBwrapPrefix = out
		}
		prefix := s.cachedBwrapPrefix
		root := s.absRoot
		out := make([]string, 0, len(prefix)+1+len(args))
		out = append(out, prefix...)
		out = append(out, command)
		out = append(out, args...)
		s.mu.Unlock()
		return bin, out, root
	default:
		cp := append([]string(nil), args...)
		root := s.snapshotTree
		if root == "" {
			root = s.absRoot
		}
		s.mu.RUnlock()
		return command, cp, root
	}
}

func (s *Session) baseFor(rel string) baseFileSnapshot {
	if base, ok := s.baseSnapshots[rel]; ok {
		return base
	}
	return captureBase(s.absRoot, rel)
}

type overlayFileState struct {
	data []byte
	mode os.FileMode
	hash [32]byte
}

func collectTree(root string) (map[string]overlayFileState, error) {
	out := make(map[string]overlayFileState)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if shouldIgnoreRel(relSlash) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[relSlash] = overlayFileState{data: data, mode: info.Mode(), hash: sha256.Sum256(data)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Changes walks the writable layer against the recorded baseline and
// returns the sorted file changes. When files were claimed, any
// modified, created, or deleted unclaimed path fails closed.
func (s *Session) Changes() ([]FileChange, error) {
	if s == nil {
		return nil, fmt.Errorf("overlay: nil session")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, fmt.Errorf("overlay: session closed")
	}
	switch s.backend {
	case BackendBwrapDirs:
		return s.bwrapChanges()
	case BackendFuseBwrap:
		return s.fuseChanges()
	case BackendCells:
		return s.cellChanges()
	default:
		return s.snapshotChanges()
	}
}

func (s *Session) bwrapChanges() ([]FileChange, error) {
	seen := make(map[string]overlayFileState)
	for _, sd := range s.shadowDirs {
		err := filepath.WalkDir(sd.shadowDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p == sd.shadowDir {
				return nil
			}
			relTo, err := filepath.Rel(sd.shadowDir, p)
			if err != nil {
				return err
			}
			rel := path.Join(sd.relDir, filepath.ToSlash(relTo))
			if shouldIgnoreRel(rel) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			info, err := os.Lstat(p)
			if err != nil {
				return err
			}
			if s.claimedSet[rel] {
				if info.Mode()&os.ModeSymlink != 0 {
					target, err := os.Readlink(p)
					if err != nil {
						return err
					}
					seen[rel] = overlayFileState{data: []byte(target), mode: info.Mode(), hash: sha256.Sum256([]byte(target))}
					return nil
				}
				if !info.Mode().IsRegular() {
					return nil
				}
				data, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				seen[rel] = overlayFileState{data: data, mode: info.Mode(), hash: sha256.Sum256(data)}
				return nil
			}
			// Unclaimed entries in a shadow are read-only mount stubs
			// for files that existed on the host at prepare time.
			// A regular file with no host counterpart was newly
			// created inside the writable shadow: fail closed.
			if s.seededReadOnlySet[rel] {
				return nil
			}
			if info.Mode().IsRegular() {
				if _, herr := os.Lstat(joinRel(s.absRoot, rel)); herr != nil {
					return fmt.Errorf("overlay modified unclaimed path %q", rel)
				}
			}
			if info.Mode()&os.ModeSymlink != 0 {
				if _, herr := os.Lstat(joinRel(s.absRoot, rel)); herr != nil {
					return fmt.Errorf("overlay modified unclaimed path %q", rel)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	var changes []FileChange
	for _, rel := range s.claimedFiles {
		base := s.baseSnapshots[rel]
		st, ok := seen[rel]
		if !ok {
			if base.exists && !base.mode.IsDir() {
				changes = append(changes, FileChange{
					RelPath:    rel,
					Base:       base.data,
					BaseExists: true,
					BaseMode:   base.mode,
					Deleted:    true,
				})
			}
			continue
		}
		if !base.exists {
			changes = append(changes, FileChange{
				RelPath:   rel,
				After:     st.data,
				AfterMode: st.mode,
			})
			continue
		}
		if !bytes.Equal(base.data, st.data) || base.mode.Perm() != st.mode.Perm() {
			changes = append(changes, FileChange{
				RelPath:    rel,
				Base:       base.data,
				BaseExists: true,
				BaseMode:   base.mode,
				After:      st.data,
				AfterMode:  st.mode,
			})
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].RelPath < changes[j].RelPath })
	return changes, nil
}

func (s *Session) snapshotChanges() ([]FileChange, error) {
	if s.snapshotTree == "" {
		return nil, fmt.Errorf("overlay: snapshot tree missing")
	}
	seen, err := collectTree(s.snapshotTree)
	if err != nil {
		return nil, fmt.Errorf("overlay: walk snapshot tree: %w", err)
	}
	return s.treeChanges(seen)
}

// treeChanges diffs a collected tree state against the recorded
// baseline hashes (used by the snapshot backend).
func (s *Session) treeChanges(seen map[string]overlayFileState) ([]FileChange, error) {
	failClosed := len(s.claimedSet) > 0

	seenRels := make([]string, 0, len(seen))
	for rel := range seen {
		seenRels = append(seenRels, rel)
	}
	sort.Strings(seenRels)

	if failClosed {
		for _, rel := range seenRels {
			if s.claimedSet[rel] {
				continue
			}
			st := seen[rel]
			origHash, existed := s.snapshotHashes[rel]
			modified := !existed || origHash != st.hash || s.snapshotModes[rel].Perm() != st.mode.Perm()
			if modified {
				return nil, fmt.Errorf("overlay modified unclaimed path %q", rel)
			}
		}
		for rel := range s.snapshotHashes {
			if _, ok := seen[rel]; !ok && !s.claimedSet[rel] {
				return nil, fmt.Errorf("overlay modified unclaimed path %q", rel)
			}
		}
	}

	var changes []FileChange
	for _, rel := range seenRels {
		st := seen[rel]
		origHash, existed := s.snapshotHashes[rel]
		if !existed {
			base := s.baseFor(rel)
			ch := FileChange{
				RelPath:    rel,
				Base:       base.data,
				BaseExists: base.exists,
				BaseMode:   base.mode,
				After:      st.data,
				AfterMode:  st.mode,
			}
			changes = append(changes, ch)
			continue
		}
		if origHash != st.hash || s.snapshotModes[rel].Perm() != st.mode.Perm() {
			base := s.baseFor(rel)
			changes = append(changes, FileChange{
				RelPath:    rel,
				Base:       base.data,
				BaseExists: base.exists,
				BaseMode:   base.mode,
				After:      st.data,
				AfterMode:  st.mode,
			})
		}
	}

	deletedRels := make([]string, 0)
	for rel := range s.snapshotHashes {
		if _, ok := seen[rel]; !ok {
			deletedRels = append(deletedRels, rel)
		}
	}
	sort.Strings(deletedRels)
	for _, rel := range deletedRels {
		base := s.baseFor(rel)
		changes = append(changes, FileChange{
			RelPath:    rel,
			Base:       base.data,
			BaseExists: base.exists,
			BaseMode:   base.mode,
			Deleted:    true,
		})
	}

	sort.Slice(changes, func(i, j int) bool { return changes[i].RelPath < changes[j].RelPath })
	return changes, nil
}

func (s *Session) fuseChanges() ([]FileChange, error) {
	if s.fuseUpper == "" {
		return nil, fmt.Errorf("overlay: fuse upper missing")
	}
	failClosed := len(s.claimedSet) > 0
	seen := make(map[string]overlayFileState)
	deleted := make(map[string]bool)

	err := filepath.WalkDir(s.fuseUpper, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(s.fuseUpper, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if shouldIgnoreRel(relSlash) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".wh.") {
			parent := path.Dir(relSlash)
			name := d.Name()[len(".wh."):]
			delRel := name
			if parent != "." {
				delRel = path.Join(parent, name)
			}
			deleted[delRel] = true
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeDevice != 0 {
			deleted[relSlash] = true
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			seen[relSlash] = overlayFileState{data: []byte(target), mode: info.Mode(), hash: sha256.Sum256([]byte(target))}
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		seen[relSlash] = overlayFileState{data: data, mode: info.Mode(), hash: sha256.Sum256(data)}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("overlay: walk fuse upper: %w", err)
	}

	var changes []FileChange
	seenRels := make([]string, 0, len(seen))
	for rel := range seen {
		seenRels = append(seenRels, rel)
	}
	sort.Strings(seenRels)
	for _, rel := range seenRels {
		st := seen[rel]
		base := s.baseFor(rel)
		changed := !base.exists || !bytes.Equal(base.data, st.data) || base.mode.Perm() != st.mode.Perm()
		if !changed {
			continue
		}
		if failClosed && !s.claimedSet[rel] {
			return nil, fmt.Errorf("overlay modified unclaimed path %q", rel)
		}
		changes = append(changes, FileChange{
			RelPath:    rel,
			Base:       base.data,
			BaseExists: base.exists,
			BaseMode:   base.mode,
			After:      st.data,
			AfterMode:  st.mode,
		})
	}

	deletedRels := make([]string, 0, len(deleted))
	for rel := range deleted {
		if _, ok := seen[rel]; !ok {
			deletedRels = append(deletedRels, rel)
		}
	}
	sort.Strings(deletedRels)
	for _, rel := range deletedRels {
		base := s.baseFor(rel)
		if !base.exists {
			continue
		}
		if failClosed && !s.claimedSet[rel] {
			return nil, fmt.Errorf("overlay modified unclaimed path %q", rel)
		}
		changes = append(changes, FileChange{
			RelPath:    rel,
			Base:       base.data,
			BaseExists: true,
			BaseMode:   base.mode,
			Deleted:    true,
		})
	}

	sort.Slice(changes, func(i, j int) bool { return changes[i].RelPath < changes[j].RelPath })
	return changes, nil
}

// Close unmounts the fuse mount (if any) and removes the scratch dir.
// It is idempotent.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true

	if s.backend == BackendCells {
		return s.cellClose()
	}

	var unmountErr error
	if s.fuseMounted && s.fuseMerged != "" {
		unmountErr = unmountFuse(s.fuseMerged)
		s.fuseMounted = false
	}
	if s.scratchDir != "" {
		if err := os.RemoveAll(s.scratchDir); err != nil && unmountErr == nil {
			return err
		}
	}
	return unmountErr
}
