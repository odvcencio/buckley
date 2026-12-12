package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/tool/builtin"
)

const maxPeerPatchBytes = 4 << 20

func preparePeerWrites(ctx context.Context, params map[string]any, head string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validTailnetHead(head) {
		return nil, fmt.Errorf("invalid HEAD for peer writes")
	}
	paths, err := builtin.PeerWritePaths(params)
	if err != nil {
		return nil, err
	}
	status, root, _, err := projectTrustStatusForPath(".")
	if err != nil {
		return nil, err
	}
	if status != projectTrustTrusted {
		return nil, fmt.Errorf("peer writes require trusted project")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, err
	}
	evalCwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil, err
	}
	if evalRoot != evalCwd {
		return nil, fmt.Errorf("peer writes require trusted git repository root as current directory")
	}
	statusOut, err := readGitOutput(root, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(statusOut) != "" {
		return nil, fmt.Errorf("peer writes require clean tracked working tree")
	}
	headOut, err := readGitOutput(root, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(headOut) != head {
		return nil, fmt.Errorf("peer writes require exact HEAD")
	}
	if len(paths) == 0 {
		return nil, nil
	}
	for _, p := range paths {
		evaled, err := filepath.EvalSymlinks(p)
		if err != nil {
			return nil, fmt.Errorf("peer write target %q: %w", p, err)
		}
		if evaled != p {
			return nil, fmt.Errorf("peer write target %q contains symlink", p)
		}
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("peer write target %q: %w", p, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("peer write target %q is not a regular file", p)
		}
	}
	args := append([]string{"--literal-pathspecs", "ls-files", "--error-unmatch", "--"}, paths...)
	if _, err := readGitOutput(root, args...); err != nil {
		return nil, fmt.Errorf("peer write targets must be tracked: %w", err)
	}
	cmd, cleanup, err := peerDiffCommand(ctx, head, paths, true)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("peer writes require clean tracked working tree: %w", err)
	}
	return paths, nil
}

func peerDiffCommand(ctx context.Context, head string, paths []string, quiet bool) (*exec.Cmd, func(), error) {
	// Use a fresh index from HEAD so stale stat cache or assume-unchanged bits in the shared index cannot hide writes.
	tempDir, err := os.MkdirTemp("", "buckley-peer-patch-*")
	if err != nil {
		return nil, nil, fmt.Errorf("peer patch: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tempDir) }
	env := append(os.Environ(), "GIT_INDEX_FILE="+filepath.Join(tempDir, "index"))
	readTree := exec.CommandContext(ctx, "git", "read-tree", head)
	readTree.Env = env
	if err := readTree.Run(); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("peer patch: %w", err)
	}
	diffFlag := "--binary"
	if quiet {
		diffFlag = "--quiet"
	}
	args := append([]string{"--literal-pathspecs", "diff", diffFlag, "--no-ext-diff", "--no-textconv", head, "--"}, paths...)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = env
	return cmd, cleanup, nil
}

func attachPeerPatch(result *builtin.Result, head string, paths []string) {
	if result == nil || len(paths) == 0 {
		return
	}
	fail := func(msg string) {
		result.Success = false
		result.Error = strings.TrimSpace(result.Error + " " + msg + ". Recover changes on the peer.")
	}
	if !validTailnetHead(head) {
		fail("invalid HEAD for peer patch")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd, cleanup, err := peerDiffCommand(ctx, head, paths, false)
	if err != nil {
		fail(err.Error())
		return
	}
	defer cleanup()

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fail(fmt.Sprintf("peer patch: %v", err))
		return
	}
	if err := cmd.Start(); err != nil {
		fail(fmt.Sprintf("peer patch: %v", err))
		return
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, maxPeerPatchBytes+1))
	if len(data) > maxPeerPatchBytes {
		_ = stdout.Close()
		_ = cmd.Wait()
		fail(fmt.Sprintf("peer patch exceeds %d bytes", maxPeerPatchBytes))
		return
	}
	if err := cmd.Wait(); err != nil {
		fail(fmt.Sprintf("peer patch: %v", err))
		return
	}
	if readErr != nil {
		fail(fmt.Sprintf("peer patch: %v", readErr))
		return
	}
	if !utf8.Valid(data) {
		fail("peer patch is not valid UTF-8")
		return
	}
	if result.Data == nil {
		result.Data = map[string]any{}
	}
	result.Data["patch"] = string(data)
}
