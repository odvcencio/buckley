package graft

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/odvcencio/graft/pkg/repo"
)

func coordinationRepo(root string, create bool) (*repo.Repo, string, error) {
	start, err := canonicalPath(root)
	if err != nil {
		return nil, "", err
	}
	home := canonicalHome()
	workspaceRoot, native, err := locateWorkspace(start, home)
	if err != nil {
		return nil, "", err
	}
	if native {
		r, err := openExactRepo(workspaceRoot)
		if err != nil {
			return nil, "", err
		}
		return r, workspaceRoot, nil
	}
	target, err := backingPath(workspaceRoot)
	if err != nil {
		return nil, "", err
	}
	if info, statErr := os.Stat(target); statErr == nil {
		if !info.IsDir() {
			return nil, "", fmt.Errorf("graft backing path %q is not a directory", target)
		}
		r, err := openExactRepo(target)
		if err != nil {
			return nil, "", err
		}
		return r, workspaceRoot, nil
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, "", fmt.Errorf("checking graft backing repo %q: %w", target, statErr)
	}
	if !create {
		return nil, workspaceRoot, nil
	}
	return initBackingRepo(target, workspaceRoot)
}

func openExactRepo(path string) (*repo.Repo, error) {
	r, err := repo.Open(path)
	if err != nil {
		return nil, fmt.Errorf("opening graft repo %q: %w", path, err)
	}
	if filepath.Clean(r.RootDir) != filepath.Clean(path) {
		return nil, fmt.Errorf("graft repo root mismatch: got %q, want %q", filepath.Clean(r.RootDir), filepath.Clean(path))
	}
	return r, nil
}

func canonicalPath(root string) (string, error) {
	if root == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("finding current directory: %w", err)
		}
		root = cwd
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolving graft workspace root: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolving graft workspace root %q: %w", abs, err)
	}
	return filepath.Clean(resolved), nil
}

func canonicalHome() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	abs, err := filepath.Abs(home)
	if err != nil {
		return filepath.Clean(home)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func locateWorkspace(start, home string) (string, bool, error) {
	for dir := start; ; {
		graftPath := filepath.Join(dir, ".graft")
		if info, err := os.Lstat(graftPath); err == nil {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return "", false, fmt.Errorf("graft workspace marker %q is not a directory", graftPath)
			}
			return dir, true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", false, fmt.Errorf("checking graft workspace marker %q: %w", graftPath, err)
		}
		gitPath := filepath.Join(dir, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			return dir, false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", false, fmt.Errorf("checking git marker %q: %w", gitPath, err)
		}
		if home != "" && dir == home {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		if home != "" && parent == home && start != home {
			break
		}
		dir = parent
	}
	return start, false, nil
}

func backingPath(workspaceRoot string) (string, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("finding user cache directory: %w", err)
	}
	sum := sha256.Sum256([]byte(workspaceRoot))
	return filepath.Join(cacheDir, "buckley", "coord", hex.EncodeToString(sum[:])), nil
}

func initBackingRepo(target, workspaceRoot string) (*repo.Repo, string, error) {
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, "", fmt.Errorf("creating graft backing parent %q: %w", parent, err)
	}
	tmp, err := os.MkdirTemp(parent, ".tmp-*")
	if err != nil {
		return nil, "", fmt.Errorf("creating temporary graft backing repo: %w", err)
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = os.RemoveAll(tmp)
		}
	}()
	// MkdirTemp creates the directory; repo.Init expects to initialise it.
	if _, err := repo.Init(tmp); err != nil {
		return nil, "", fmt.Errorf("initialising graft backing repo %q: %w", tmp, err)
	}
	if err := os.Rename(tmp, target); err != nil {
		if _, statErr := os.Stat(target); statErr == nil {
			r, openErr := openExactRepo(target)
			if openErr != nil {
				return nil, "", openErr
			}
			return r, workspaceRoot, nil
		}
		return nil, "", fmt.Errorf("installing graft backing repo %q at %q: %w", tmp, target, err)
	}
	renamed = true
	r, err := openExactRepo(target)
	if err != nil {
		return nil, "", err
	}
	return r, workspaceRoot, nil
}
