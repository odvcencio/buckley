package builtin

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf16"

	"m31labs.dev/buckley/pkg/language"
)

type sourceLine struct {
	start int
	text  string
}
type sourceIndex []sourceLine

func sourceLines(text string) sourceIndex {
	var lines sourceIndex
	start := 0
	for line := range strings.SplitSeq(text, "\n") {
		lines = append(lines, sourceLine{start, strings.TrimSuffix(line, "\r")})
		start += len(line) + 1
	}
	return lines
}

func (lines sourceIndex) offset(pos language.Position) (int, error) {
	if pos.Line >= 0 && pos.Line < len(lines) {
		line := lines[pos.Line]
		column := 0
		for i, r := range line.text {
			if column == pos.Character {
				return line.start + i, nil
			}
			column += utf16.RuneLen(r)
		}
		if column == pos.Character {
			return line.start + len(line.text), nil
		}
	}
	return 0, fmt.Errorf("invalid UTF-16 position %d:%d", pos.Line+1, pos.Character+1)
}

func applyLanguageEdits(content string, edits []language.TextEdit, limit int64) (string, error) {
	lines := sourceLines(content)
	slices.SortStableFunc(edits, func(a, b language.TextEdit) int {
		if a.Range.Start.Line != b.Range.Start.Line {
			return a.Range.Start.Line - b.Range.Start.Line
		}
		return a.Range.Start.Character - b.Range.Start.Character
	})
	var out strings.Builder
	offset := 0
	for _, e := range edits {
		start, err := lines.offset(e.Range.Start)
		if err != nil {
			return "", err
		}
		end, err := lines.offset(e.Range.End)
		if err != nil {
			return "", err
		}
		if start < offset || end < start {
			return "", fmt.Errorf("overlapping or invalid workspace edit")
		}
		if int64(out.Len()+start-offset+len(e.NewText)) > limit {
			return "", mutationBudgetError(limit)
		}
		out.WriteString(content[offset:start])
		out.WriteString(e.NewText)
		offset = end
	}
	if int64(out.Len()+len(content)-offset) > limit {
		return "", mutationBudgetError(limit)
	}
	out.WriteString(content[offset:])
	return out.String(), nil
}

type languageChange struct {
	path, relative, before, after string
	mode                          os.FileMode
}

func (t *LanguageServerTool) rename(ctx context.Context, root, source, original string, edit language.WorkspaceEdit, params map[string]any, preview bool) (*Result, error) {
	byURI := edit.Changes
	if byURI == nil {
		byURI = make(map[string][]language.TextEdit)
	}
	for _, doc := range edit.DocumentChanges {
		key := doc.TextDocument.URI
		if _, exists := byURI[key]; exists || key == "" {
			return nil, fmt.Errorf("unsupported or duplicate workspace target")
		}
		byURI[key] = doc.Edits
	}
	if len(byURI) == 0 || len(byURI) > 100 {
		return nil, fmt.Errorf("rename requires 1-100 target files")
	}
	changes := make([]languageChange, 0, len(byURI))
	remaining := int64(16 << 20)
	for raw, edits := range byURI {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "file" || u.Host != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("invalid rename URI")
		}
		path := filepath.FromSlash(u.Path)
		if runtime.GOOS == "windows" {
			path = strings.TrimPrefix(path, "\\")
		}
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("rename target must be absolute")
		}
		abs, err := t.goFile(root, path)
		if err != nil {
			return nil, err
		}
		if evalSymlinksFallback(abs) != abs {
			return nil, fmt.Errorf("rename target must not use symlinks: %s", abs)
		}
		info, err := os.Lstat(abs)
		if err != nil {
			return nil, err
		}
		before, err := t.readMutationFile(abs)
		if err != nil {
			return nil, err
		}
		if abs == source && before != original {
			return nil, fmt.Errorf("source changed during rename")
		}
		after, err := applyLanguageEdits(before, edits, t.mutationFileLimit())
		if err != nil {
			return nil, err
		}
		remaining -= int64(len(before) + len(after))
		if remaining < 0 {
			return nil, fmt.Errorf("rename exceeds workspace edit budget")
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			return nil, err
		}
		changes = append(changes, languageChange{abs, filepath.ToSlash(rel), before, after, info.Mode().Perm()})
	}
	slices.SortFunc(changes, func(a, b languageChange) int { return strings.Compare(a.path, b.path) })
	hash := sha256.New()
	var diff strings.Builder
	var files []string
	limit := t.currentMaxOutputBytes()
	if limit <= 0 {
		limit = 64 << 10
	}
	for i, c := range changes {
		if i > 0 && c.path == changes[i-1].path {
			return nil, fmt.Errorf("duplicate rename path")
		}
		files = append(files, c.relative)
		fmt.Fprintf(hash, "%q:%x:%x\n", c.path, sha256.Sum256([]byte(c.before)), sha256.Sum256([]byte(c.after)))
		diff.WriteString(generateDiff(c.relative, c.before, c.after).UnifiedDiff)
		if diff.Len() > limit {
			return nil, fmt.Errorf("rename preview exceeds %d bytes", limit)
		}
	}
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	apply, _ := params["apply"].(bool)
	if apply {
		var targets []string
		switch raw := params["files"].(type) {
		case []string:
			targets = raw
		case []any:
			for _, f := range raw {
				path, _ := f.(string)
				targets = append(targets, path)
			}
		}
		if params["digest"] != digest || !slices.Equal(files, targets) {
			return nil, fmt.Errorf("stale or incomplete rename preview: repeat preview and pass digest and files")
		}
	}
	if apply && !preview {
		if err := t.commitLanguageChanges(ctx, changes); err != nil {
			return nil, err
		}
	}
	data := map[string]any{"files": files, "digest": digest, "diff": diff.String(), "applied": apply && !preview}
	res := &Result{Success: true, Data: data}
	if preview {
		res.DiffPreview = &DiffInfo{FilePath: source, UnifiedDiff: diff.String()}
		res.ValidateApproval = func() error {
			for _, c := range changes {
				if err := t.checkLanguageChange(c); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return res, nil
}

func (t *LanguageServerTool) checkLanguageChange(c languageChange) error {
	if evalSymlinksFallback(c.path) != c.path {
		return fmt.Errorf("target changed: %s", c.relative)
	}
	current, err := t.readMutationFile(c.path)
	if err != nil {
		return err
	}
	if current != c.before {
		return fmt.Errorf("stale rename: %s", c.relative)
	}
	return nil
}

func (t *LanguageServerTool) commitLanguageChanges(ctx context.Context, changes []languageChange) error {
	if guard := t.editGuard; guard != nil {
		// Some guards acquire a workspace-wide lock even for a single path.
		var unlock func() error
		var err error
		if len(changes) == 1 {
			unlock, err = guard.LockEdit(changes[0].path)
		} else if locker, ok := guard.(interface {
			LockFiles([]string) (func() error, error)
		}); ok {
			paths := make([]string, len(changes))
			for i, c := range changes {
				paths[i] = c.path
			}
			unlock, err = locker.LockFiles(paths)
		} else {
			return errors.New("edit guard does not support locking multiple files")
		}
		if err != nil {
			return err
		}
		defer func() { _ = unlock() }()
		for _, c := range changes {
			if err := t.checkLanguageChange(c); err != nil {
				return err
			}
			if err := guard.ValidateEdit(c.path, c.before, c.after); err != nil {
				return err
			}
		}
	}
	for i, c := range changes {
		err := ctx.Err()
		if err == nil {
			err = t.checkLanguageChange(c)
		}
		if err == nil {
			err = writeMutationFile(c.path, c.after, c.mode)
		}
		if err != nil {
			for _, old := range changes[:i] {
				inverse := old
				inverse.before = old.after
				if changed := t.checkLanguageChange(inverse); changed != nil {
					err = errors.Join(err, changed)
					continue
				}
				err = errors.Join(err, writeMutationFile(old.path, old.before, old.mode))
			}
			return err
		}
	}
	return nil
}
