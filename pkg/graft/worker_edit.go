package graft

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/odvcencio/graft/pkg/coord"
	"github.com/odvcencio/graft/pkg/entity"
)

const maxTargetBytes = 4 << 20

func parseTargets(resources []string) (map[string]map[string]bool, error) {
	targets := make(map[string]map[string]bool)
	for _, r := range resources {
		idx := strings.Index(r, "::decl:")
		if idx < 0 {
			if err := validateRel(r); err != nil {
				return nil, fmt.Errorf("invalid target %q: %w", r, err)
			}
			if existing, ok := targets[r]; ok {
				if len(existing) == 0 {
					return nil, fmt.Errorf("duplicate target %q", r)
				}
				return nil, fmt.Errorf("mixed scopes for %s", r)
			}
			targets[r] = make(map[string]bool)
			continue
		}
		if idx <= 0 {
			return nil, fmt.Errorf("invalid target %q", r)
		}
		rel, rest := r[:idx], r[idx+2:]
		if err := validateRel(rel); err != nil {
			return nil, fmt.Errorf("invalid target %q: %w", r, err)
		}
		if !strings.HasPrefix(rest, "decl:") || len(rest) == len("decl:") {
			return nil, fmt.Errorf("invalid target %q", r)
		}
		if existing, ok := targets[rel]; ok && len(existing) == 0 {
			return nil, fmt.Errorf("mixed scopes for %s", rel)
		}
		if targets[rel] == nil {
			targets[rel] = make(map[string]bool)
		}
		if targets[rel][rest] {
			return nil, fmt.Errorf("duplicate target %q", r)
		}
		targets[rel][rest] = true
	}
	return targets, nil
}

func validateRel(rel string) error {
	if rel == "" || strings.Contains(rel, "\\") || path.IsAbs(rel) {
		return fmt.Errorf("not a canonical relative path")
	}
	if path.Clean(rel) != rel || rel == "." {
		return fmt.Errorf("not a canonical relative path")
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || seg == ".graft" || seg == ".git" {
			return fmt.Errorf("forbidden path segment %q", seg)
		}
	}
	return nil
}

func (w *Worker) safePath(rel string) (string, string, error) {
	if w == nil || w.root == "" {
		return "", "", fmt.Errorf("worker not configured")
	}
	if err := validateRel(rel); err != nil {
		return "", "", err
	}
	rootAbs, err := filepath.Abs(w.root)
	if err != nil {
		return "", "", err
	}
	rootEval, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", "", fmt.Errorf("evaluating root: %w", err)
	}
	full := filepath.Join(rootAbs, filepath.FromSlash(rel))
	cur := rootAbs
	for _, seg := range strings.Split(filepath.FromSlash(rel), string(filepath.Separator)) {
		cur = filepath.Join(cur, seg)
		component, err := os.Lstat(cur)
		if err != nil {
			return "", "", err
		}
		if component.Mode()&os.ModeSymlink != 0 {
			return "", "", fmt.Errorf("%s contains symlink %s", rel, seg)
		}
	}
	fi, err := os.Lstat(full)
	if err != nil {
		return "", "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s is not a regular file", rel)
	}
	eval, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", "", err
	}
	r, err := filepath.Rel(rootEval, eval)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("%s escapes workspace root", rel)
	}
	if filepath.ToSlash(r) != filepath.ToSlash(rel) {
		return "", "", fmt.Errorf("%s resolves to %s", rel, filepath.ToSlash(r))
	}
	return full, filepath.ToSlash(r), nil
}

// EntityResources returns the decl: entity keys declared in rel under root.
func EntityResources(root, rel string) ([]string, error) {
	_, absRoot, err := coordinationRepo(root, false)
	if err != nil {
		return nil, err
	}
	w := &Worker{root: absRoot}
	keys, err := w.entityResources(rel)
	if err != nil {
		return nil, err
	}
	for i := range keys {
		keys[i] = rel + "::" + keys[i]
	}
	return keys, nil
}

func (w *Worker) entityResources(rel string) ([]string, error) {
	if err := validateRel(rel); err != nil {
		return nil, err
	}
	full, evalRel, err := w.safePath(rel)
	if err != nil {
		return nil, err
	}
	if evalRel != rel {
		return nil, fmt.Errorf("%s resolves to %s", rel, evalRel)
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxTargetBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", rel, maxTargetBytes)
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTargetBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxTargetBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", rel, maxTargetBytes)
	}
	list, err := entity.Extract(rel, data)
	if err != nil {
		return nil, fmt.Errorf("extracting %s: %w", rel, err)
	}
	if list == nil || list.HasSyntaxErrors {
		return nil, fmt.Errorf("%s has syntax errors", rel)
	}
	out := make([]string, 0, len(list.Entities))
	for _, e := range list.Entities {
		k := e.IdentityKey()
		if strings.HasPrefix(k, "decl:") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (w *Worker) checkTargets() error {
	for _, rel := range slices.Sorted(maps.Keys(w.targets)) {
		if len(w.targets[rel]) == 0 {
			continue
		}
		available, err := w.entityResources(rel)
		if err != nil {
			return err
		}
		for _, k := range slices.Sorted(maps.Keys(w.targets[rel])) {
			if !slices.Contains(available, k) {
				return fmt.Errorf("%s missing entity %s", rel, k)
			}
		}
	}
	return nil
}

func (w *Worker) relFor(absPath string) (string, error) {
	if w == nil || w.root == "" {
		return "", fmt.Errorf("worker not configured")
	}
	abs, err := filepath.Abs(absPath)
	if err != nil {
		return "", err
	}
	root, err := filepath.Abs(w.root)
	if err != nil {
		return "", err
	}
	relOS, err := filepath.Rel(root, abs)
	if err != nil {
		return "", err
	}
	rel := filepath.ToSlash(relOS)
	if len(w.targets) > 0 {
		if _, ok := w.targets[rel]; !ok {
			return "", fmt.Errorf("%s is not a claimed target", rel)
		}
	}
	if err := validateRel(rel); err != nil {
		return "", err
	}
	rootEval, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("evaluating root: %w", err)
	}
	parts := strings.Split(rel, "/")
	cur := root
	for i, seg := range parts {
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				break
			}
			return "", err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%s contains symlink %s", rel, seg)
		}
		if i == len(parts)-1 {
			if !fi.Mode().IsRegular() {
				return "", fmt.Errorf("%s is not a regular file", rel)
			}
		} else if !fi.IsDir() {
			return "", fmt.Errorf("%s is not a directory", seg)
		}
		eval, err := filepath.EvalSymlinks(cur)
		if err != nil {
			return "", err
		}
		r, err := filepath.Rel(rootEval, eval)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("%s escapes workspace root", rel)
		}
		if filepath.ToSlash(r) != path.Join(parts[:i+1]...) {
			return "", fmt.Errorf("%s contains symlink %s", rel, seg)
		}
	}
	return rel, nil
}

func (w *Worker) LockEdit(absPath string) (func() error, error) {
	if w == nil || w.c == nil || w.c.Repo == nil {
		return nil, fmt.Errorf("worker not configured")
	}
	_, err := w.relFor(absPath)
	if err != nil {
		return nil, err
	}
	release, err := acquireRepoLock(w.c, w.root, "buckley edit")
	if err != nil {
		return nil, fmt.Errorf("acquiring edit lock: %w", err)
	}
	return release, nil
}

func gaps(text string, spans [][2]int) ([]string, error) {
	out := make([]string, 0, len(spans)+1)
	prev := 0
	for _, s := range spans {
		if s[0] < prev || s[1] < s[0] || s[1] > len(text) {
			return nil, fmt.Errorf("invalid entity span")
		}
		out = append(out, text[prev:s[0]])
		prev = s[1]
	}
	return append(out, text[prev:]), nil
}

func (w *Worker) ValidateEdit(absPath, before, after string) error {
	if w == nil || w.c == nil {
		return fmt.Errorf("worker not configured")
	}
	rel, err := w.relFor(absPath)
	if err != nil {
		return err
	}
	claimed, explicit := w.targets[rel]
	if !explicit {
		return w.claimLocked(rel, changedDeclarations(rel, before, after))
	}
	if len(claimed) == 0 {
		return w.claimLocked(rel, nil)
	}
	keys := make([]string, 0, len(claimed))
	for k := range claimed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		info, err := w.c.LoadClaim(k)
		if err != nil {
			return fmt.Errorf("loading claim %s: %w", k, err)
		}
		if info == nil || info.Agent != w.c.AgentID || info.File != rel || info.Mode != coord.ClaimEditing {
			return fmt.Errorf("claim %s not held for editing %s", k, rel)
		}
	}
	bl, err := entity.Extract(rel, []byte(before))
	if err != nil {
		return fmt.Errorf("extracting before: %w", err)
	}
	al, err := entity.Extract(rel, []byte(after))
	if err != nil {
		return fmt.Errorf("extracting after: %w", err)
	}
	if bl == nil || al == nil || bl.HasSyntaxErrors || al.HasSyntaxErrors {
		return fmt.Errorf("syntax errors in edit")
	}
	if len(bl.Entities) != len(al.Entities) {
		return fmt.Errorf("declaration count changed")
	}
	var bSpans, aSpans [][2]int
	var bKeys []string
	for i := range bl.Entities {
		bk, ak := bl.Entities[i].IdentityKey(), al.Entities[i].IdentityKey()
		if bk != ak {
			return fmt.Errorf("declaration sequence changed at %d: %s != %s", i, bk, ak)
		}
		if claimed[bk] {
			bKeys = append(bKeys, bk)
			bSpans = append(bSpans, [2]int{int(bl.Entities[i].StartByte), int(bl.Entities[i].EndByte)})
			aSpans = append(aSpans, [2]int{int(al.Entities[i].StartByte), int(al.Entities[i].EndByte)})
		}
	}
	if len(bKeys) != len(keys) {
		return fmt.Errorf("claimed entities missing or changed")
	}
	bg, err := gaps(before, bSpans)
	if err != nil {
		return err
	}
	ag, err := gaps(after, aSpans)
	if err != nil {
		return err
	}
	for i := range bg {
		if bg[i] != ag[i] {
			return fmt.Errorf("bytes outside claimed spans changed at gap %d", i)
		}
	}
	return nil
}
