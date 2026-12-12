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
	base := path.Base(rel)
	if !strings.Contains(base, ".") || strings.HasPrefix(base, ".") {
		return fmt.Errorf("missing file extension")
	}
	return nil
}

func (w *Worker) safePath(rel string) (string, string, error) {
	if w == nil || w.c == nil || w.root == "" {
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
	return full, filepath.ToSlash(r), nil
}

// EntityResources returns the decl: entity keys declared in rel under root.
func EntityResources(root, rel string) ([]string, error) {
	c, absRoot, err := openWorkerCoordinator(root)
	if err != nil {
		return nil, err
	}
	w := &Worker{c: c, root: absRoot}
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
	if _, ok := w.targets[rel]; !ok {
		return "", fmt.Errorf("unclaimed path %s", absPath)
	}
	return rel, nil
}

func (w *Worker) LockEdit(absPath string) (func() error, error) {
	if w == nil || w.c == nil || w.c.Repo == nil {
		return nil, fmt.Errorf("worker not configured")
	}
	rel, err := w.relFor(absPath)
	if err != nil {
		return nil, err
	}
	if _, evalRel, err := w.safePath(rel); err != nil {
		return nil, err
	} else if evalRel != rel {
		return nil, fmt.Errorf("%s resolves to %s", rel, evalRel)
	}
	lock, err := w.c.Repo.AcquireRepositoryLock("buckley edit")
	if err != nil {
		return nil, fmt.Errorf("acquiring edit lock: %w", err)
	}
	if lock == nil {
		return nil, fmt.Errorf("acquiring edit lock: nil lock")
	}
	return lock.Release, nil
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
	claimed := w.targets[rel]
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
