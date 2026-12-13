package builtin

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"m31labs.dev/buckley/pkg/overlay"
)

var (
	swarmGitCommitMu sync.Mutex
	swarmCommitExec  = defaultSwarmCommitExec
)

func defaultSwarmCommitExec(ctx context.Context, buckleyBin, workDir string, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, buckleyBin, args...)
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func resolveCommitBackendForModel(modelID string) string {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	switch {
	case strings.HasPrefix(lower, "agy/"), strings.HasPrefix(lower, "antigravity/"):
		return "agy"
	case strings.HasPrefix(lower, "codex/"):
		return "codex"
	case strings.HasPrefix(lower, "claude/"):
		return "claude"
	default:
		return "api"
	}
}

func validCommitEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low", "medium", "high", "xhigh", "max":
		return strings.ToLower(strings.TrimSpace(effort))
	default:
		return ""
	}
}

func buildWorkerCommitArgs(workDir, modelID, effort string, paths []string, push bool) []string {
	backend := resolveCommitBackendForModel(modelID)
	pushFlag := "--push=false"
	if push {
		pushFlag = "--push=true"
	}
	args := []string{
		"commit",
		"--yes",
		pushFlag,
		"--minimal-output",
		"--backend", backend,
	}
	if strings.TrimSpace(modelID) != "" {
		args = append(args, "--model", strings.TrimSpace(modelID))
	}
	if e := validCommitEffort(effort); e != "" {
		args = append(args, "--effort", e)
	}
	if strings.TrimSpace(workDir) != "" {
		args = append(args, "-C", workDir)
	}
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		args = append(args, "--paths", p)
	}
	return args
}

func normalizeDeclaredCommitPaths(resources []string) []string {
	seen := make(map[string]bool, len(resources))
	var out []string
	for _, raw := range resources {
		rel := strings.TrimSpace(raw)
		if idx := strings.Index(rel, "::decl:"); idx >= 0 {
			rel = rel[:idx]
		}
		rel = strings.ReplaceAll(rel, "\\", "/")
		if rel == "" || overlay.ValidateRelPath(rel) != nil || seen[rel] {
			continue
		}
		seen[rel] = true
		out = append(out, rel)
	}
	slices.Sort(out)
	return out
}

func changedWorkerGitPaths(ctx context.Context, workDir string, declaredResources []string) []string {
	candidates := normalizeDeclaredCommitPaths(declaredResources)
	if len(candidates) == 0 || strings.TrimSpace(workDir) == "" {
		return nil
	}
	checkCmd := exec.CommandContext(ctx, "git", "-C", workDir, "rev-parse", "--git-dir")
	if err := checkCmd.Run(); err != nil {
		return nil
	}
	args := []string{"-C", workDir, "status", "--porcelain", "-z", "--"}
	for _, rel := range candidates {
		args = append(args, filepath.FromSlash(rel))
	}
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil || len(out) == 0 {
		return nil
	}
	entries := bytes.Split(out, []byte{0})
	seen := make(map[string]bool, len(candidates))
	var changed []string
	for i := 0; i < len(entries); i++ {
		rec := entries[i]
		if len(rec) < 4 {
			continue
		}
		statusCode := rec[:2]
		pathPart := string(rec[3:])
		// In `-z` porcelain mode, renames (`R`) or copies (`C`) are followed by an extra NUL-separated path entry.
		if (statusCode[0] == 'R' || statusCode[0] == 'C') && i+1 < len(entries) {
			i++
		}
		rel := filepath.ToSlash(strings.TrimSpace(pathPart))
		if rel == "" || seen[rel] {
			continue
		}
		seen[rel] = true
		changed = append(changed, rel)
	}
	slices.Sort(changed)
	return changed
}

func resolveBuckleyExecutable(configured string) string {
	cmd := strings.TrimSpace(configured)
	if cmd != "" {
		return cmd
	}
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		base := strings.ToLower(filepath.Base(exe))
		if strings.HasPrefix(base, "buckley") {
			if info, serr := os.Stat(exe); serr == nil && !info.IsDir() {
				return exe
			}
		}
	}
	if lookedUp, err := exec.LookPath("buckley"); err == nil && lookedUp != "" {
		return lookedUp
	}
	return "buckley"
}

func runSwarmWorkerCommit(ctx context.Context, buckleyBin, workDir, modelID, effort string, paths []string, push bool) (string, string, error) {
	if len(paths) == 0 {
		return "", "", nil
	}
	bin := resolveBuckleyExecutable(buckleyBin)
	if strings.TrimSpace(bin) == "" {
		return "", "", fmt.Errorf("buckley executable not found for worker commit")
	}
	args := buildWorkerCommitArgs(workDir, modelID, effort, paths, push)

	swarmGitCommitMu.Lock()
	defer swarmGitCommitMu.Unlock()

	output, err := swarmCommitExec(ctx, bin, workDir, args)
	if err != nil {
		if output != "" {
			return "", output, fmt.Errorf("buckley commit failed: %w: %s", err, output)
		}
		return "", output, fmt.Errorf("buckley commit failed: %w", err)
	}
	revOut, revErr := exec.CommandContext(ctx, "git", "-C", workDir, "rev-parse", "HEAD").Output()
	sha := ""
	if revErr == nil {
		sha = strings.TrimSpace(string(revOut))
	}
	return sha, output, nil
}
