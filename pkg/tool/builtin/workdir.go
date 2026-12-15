package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/overlay"
)

type workDirAware struct {
	editGuard        EditGuard
	previewMutation  bool
	workDir          string
	readRoots        []string
	deniedReadPaths  []string
	env              map[string]string
	maxFileSizeBytes int64
	maxOutputBytes   int
	maxExecTime      time.Duration
	overlaySession   *overlay.Session
}

func (w *workDirAware) SetEditGuard(g EditGuard) {
	if w == nil {
		return
	}
	w.editGuard = g
}

func (w *workDirAware) SetWorkDir(dir string) {
	if w == nil {
		return
	}
	w.workDir = strings.TrimSpace(dir)
}

// SetOverlaySession routes read/write path resolution through the overlay
// session when one is configured; a nil session restores live-disk behavior.
func (w *workDirAware) SetOverlaySession(s *overlay.Session) {
	if w == nil {
		return
	}
	w.overlaySession = s
}

// resolveOverlayWritePath resolves raw for a write: through the overlay
// session's host path when a session is configured (refusing read-only
// paths outside claimed resources), otherwise the live workspace path.
func (w *workDirAware) resolveOverlayWritePath(raw string) (string, error) {
	if w == nil || w.overlaySession == nil {
		workDir := ""
		if w != nil {
			workDir = w.workDir
		}
		return resolvePath(workDir, raw)
	}
	_, rel, err := resolveRelPath(w.workDir, raw)
	if err != nil {
		return "", err
	}
	hostPath, writable, err := w.overlaySession.ResolveHostPath(rel)
	if err != nil {
		return "", err
	}
	if !writable {
		return "", fmt.Errorf("overlay: refusing write to read-only path %q outside claimed resources", rel)
	}
	return hostPath, nil
}

func (w *workDirAware) SetEnv(env map[string]string) {
	if w == nil {
		return
	}
	w.env = sanitizeEnvMap(env)
}

func (w *workDirAware) SetMaxFileSizeBytes(max int64) {
	if w == nil {
		return
	}
	if max <= 0 {
		w.maxFileSizeBytes = 0
		return
	}
	w.maxFileSizeBytes = max
}

func (w *workDirAware) SetMaxExecTimeSeconds(seconds int32) {
	if w == nil {
		return
	}
	if seconds <= 0 {
		w.maxExecTime = 0
		return
	}
	w.maxExecTime = time.Duration(seconds) * time.Second
}

func (w *workDirAware) SetMaxOutputBytes(max int) {
	if w == nil {
		return
	}
	if max <= 0 {
		w.maxOutputBytes = 0
		return
	}
	w.maxOutputBytes = max
}

func (w *workDirAware) execContext() (context.Context, context.CancelFunc) {
	return w.execContextWithParent(context.Background())
}

func (w *workDirAware) execContextWithParent(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if w == nil || w.maxExecTime <= 0 {
		return parent, func() {}
	}
	return context.WithTimeout(parent, w.maxExecTime)
}

// FileMutationLimit reports the effective whole-file mutation budget.
func (w *workDirAware) FileMutationLimit() int64 {
	return w.mutationFileLimit()
}

// ResolvePath applies the same workspace fence used during execution.
func (w *workDirAware) ResolvePath(raw string) (string, error) {
	return resolvePath(w.workDir, raw)
}

func resolvePath(workDir, raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("path cannot be empty")
	}

	// An empty workDir fences relative resolution to the current working
	// directory instead of letting "../" escape it. Explicit absolute paths
	// outside that directory keep the legacy local (non-hosted) behavior
	// existing callers rely on (e.g. absolute temp files with no workDir
	// configured); absolute paths inside the cwd are still symlink-checked
	// below because they fall through the ordinary containment path.
	emptyWorkDir := strings.TrimSpace(workDir) == ""
	if emptyWorkDir {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("invalid workdir: %w", err)
		}
		workDir = cwd
	}

	base, err := filepath.Abs(workDir)
	if err != nil {
		return "", fmt.Errorf("invalid workdir: %w", err)
	}
	base = filepath.Clean(base)

	var candidate string
	if filepath.IsAbs(raw) {
		candidate = filepath.Clean(raw)
	} else {
		candidate = filepath.Clean(filepath.Join(base, raw))
	}

	if emptyWorkDir && filepath.IsAbs(raw) && !isWithinDir(base, candidate) {
		return candidate, nil
	}
	if !isWithinDir(base, candidate) {
		return "", fmt.Errorf("path %q escapes workdir", raw)
	}

	// Harden against symlink escapes.
	resolvedBase := evalSymlinksFallback(base)
	resolvedCandidate := evalSymlinksFallbackForTarget(candidate)
	if !isWithinDir(resolvedBase, resolvedCandidate) {
		return "", fmt.Errorf("path %q escapes workdir via symlink", raw)
	}

	return candidate, nil
}

func resolveRelPath(workDir, raw string) (string, string, error) {
	abs, err := resolvePath(workDir, raw)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(workDir) == "" {
		return abs, abs, nil
	}
	base, err := filepath.Abs(workDir)
	if err != nil {
		return abs, abs, nil
	}
	rel, err := filepath.Rel(filepath.Clean(base), abs)
	if err != nil {
		return abs, abs, nil
	}
	return abs, rel, nil
}

func isWithinDir(base, target string) bool {
	if base == "" || target == "" {
		return false
	}
	base = filepath.Clean(base)
	target = filepath.Clean(target)
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	rel = filepath.Clean(rel)
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func evalSymlinksFallback(path string) string {
	if path == "" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

func evalSymlinksFallbackForTarget(path string) string {
	if path == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}

	return resolveMissingTarget(path)
}

// Keep new-file resolution stable even when parent directories do not exist.
// filepath.EvalSymlinks alone cannot resolve such a target.
func resolveMissingTarget(path string) string {
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(resolved, filepath.Base(path))
	}
	return filepath.Join(resolveMissingTarget(parent), filepath.Base(path))
}
