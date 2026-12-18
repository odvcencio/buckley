package builtin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type beginPatchFile struct {
	kind, name, move string
	lines            []string
}

// BeginPatchPaths uses the execution parser so policy sees every destination,
// including moves, without interpreting content lines as file headers.
func BeginPatchPaths(input string) ([]string, error) {
	_, paths, err := parseBeginPatch(input)
	return paths, err
}

func parseBeginPatch(input string) ([]beginPatchFile, []string, error) {
	if len(input) > maxPatchBytes || strings.Count(input, "\n") > 500000 || strings.ContainsRune(input, '\x00') {
		return nil, nil, fmt.Errorf("Begin Patch input too large or contains NUL")
	}
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(input, "\r\n", "\n"), "\n"), "\n")
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return nil, nil, fmt.Errorf("malformed Begin Patch: expected Begin Patch and End Patch markers")
	}
	var files []beginPatchFile
	var paths []string
	seen := map[string]bool{}
	add := func(name string) error {
		if !safeRelativePatchPath(name) || path.Clean(name) != name || strings.ContainsAny(name, "\r\t") || seen[name] {
			return fmt.Errorf("unsafe or duplicate patch path %q", name)
		}
		if len(paths) >= 256 {
			return fmt.Errorf("too many patch paths")
		}
		seen[name] = true
		paths = append(paths, name)
		return nil
	}
	for i := 1; i < len(lines)-1; {
		kind, name, ok := strings.Cut(lines[i], " File: ")
		if !ok || (kind != "*** Update" && kind != "*** Add" && kind != "*** Delete") {
			return nil, nil, fmt.Errorf("malformed Begin Patch directive at line %d", i+1)
		}
		if err := add(name); err != nil {
			return nil, nil, err
		}
		file := beginPatchFile{kind: strings.TrimPrefix(kind, "*** "), name: name}
		i++
		if target, move := strings.CutPrefix(lines[i], "*** Move to: "); move {
			if file.kind != "Update" {
				return nil, nil, fmt.Errorf("move directive requires Update File")
			}
			if err := add(target); err != nil {
				return nil, nil, err
			}
			file.move = target
			i++
		}
		start := i
		for i < len(lines)-1 && (!strings.HasPrefix(lines[i], "*** ") || lines[i] == "*** End of File") {
			i++
		}
		file.lines = lines[start:i]
		files = append(files, file)
	}
	return files, paths, nil
}

// Match whole lines exactly and advance through the original source. Edits
// inserted by an earlier hunk must never become context for a later one.
func (f beginPatchFile) render(before string) (string, error) {
	switch f.kind {
	case "Delete":
		if len(f.lines) != 0 {
			return "", fmt.Errorf("Delete File expects only a path")
		}
		return "", nil
	case "Add":
		var b strings.Builder
		for _, line := range f.lines {
			if !strings.HasPrefix(line, "+") {
				return "", fmt.Errorf("Add File expects + lines")
			}
			b.WriteString(line[1:])
			b.WriteByte('\n')
		}
		return b.String(), nil
	}
	if len(f.lines) == 0 && f.move != "" {
		return before, nil
	}
	crlf := strings.Contains(before, "\r\n")
	source := strings.ReplaceAll(before, "\r\n", "\n")
	finalNewline := strings.HasSuffix(source, "\n")
	if source != "" && !finalNewline {
		source += "\n"
	}
	var out strings.Builder
	cursor := 0
	hunks := 0
	for i := 0; i < len(f.lines); {
		hunks++
		if hunks > 512 {
			return "", fmt.Errorf("too many patch hunks")
		}
		if f.lines[i] == "@@" || strings.HasPrefix(f.lines[i], "@@ ") {
			anchor := strings.TrimPrefix(f.lines[i], "@@")
			if anchor != "" {
				anchor = anchor[1:] + "\n"
				p := findPatchLine(source, cursor, anchor)
				if p < 0 {
					return "", fmt.Errorf("hunk anchor not found")
				}
				out.WriteString(source[cursor : p+len(anchor)])
				cursor = p + len(anchor)
			}
			i++
		}
		var old, next strings.Builder
		eof := false
		for i < len(f.lines) && !strings.HasPrefix(f.lines[i], "@@") {
			line := f.lines[i]
			i++
			if line == "*** End of File" {
				if i != len(f.lines) {
					return "", fmt.Errorf("End of File must end the update")
				}
				eof = true
				break
			}
			if line == "" || !strings.ContainsRune(" +-", rune(line[0])) {
				return "", fmt.Errorf("invalid update line")
			}
			if line[0] != '+' {
				old.WriteString(line[1:])
				old.WriteByte('\n')
			}
			if line[0] != '-' {
				next.WriteString(line[1:])
				next.WriteByte('\n')
			}
		}
		if old.Len() == 0 && (next.Len() == 0 || (!eof && cursor < len(source))) {
			return "", fmt.Errorf("update hunk requires context or removed lines")
		}
		p := len(source) - old.Len()
		if eof {
			if p < cursor || (p > 0 && source[p-1] != '\n') || !strings.HasSuffix(source, old.String()) {
				return "", fmt.Errorf("end of file context not found")
			}
		} else if old.Len() > 0 {
			p = findPatchLine(source, cursor, old.String())
			if p < 0 {
				return "", fmt.Errorf("patch context not found")
			}
			if findPatchLine(source, p+1, old.String()) >= 0 {
				return "", fmt.Errorf("ambiguous patch context")
			}
		}
		out.WriteString(source[cursor:p])
		out.WriteString(next.String())
		cursor = p + old.Len()
	}
	out.WriteString(source[cursor:])
	result := out.String()
	if !finalNewline && before != "" {
		result = strings.TrimSuffix(result, "\n")
	}
	if crlf {
		result = strings.ReplaceAll(result, "\n", "\r\n")
	}
	if before == result && f.move == "" {
		return "", fmt.Errorf("update makes no changes")
	}
	return result, nil
}

func findPatchLine(source string, start int, needle string) int {
	if start == 0 && strings.HasPrefix(source, needle) {
		return 0
	}
	if start > 0 {
		start--
	}
	idx := strings.Index(source[start:], "\n"+needle)
	if idx < 0 {
		return -1
	}
	return start + idx + 1
}

type beginPatchChange struct {
	name, abs, before, after string
	mode                     os.FileMode
	add, remove              bool
}

// PreviewBeginPatch validates the complete change set without writing and
// captures snapshots to recheck after mission approval.
func (t *PatchFileTool) PreviewBeginPatch(ctx context.Context, params map[string]any) (*Result, error) {
	if input, _ := params["patch"].(string); !strings.HasPrefix(input, "*** Begin Patch") {
		return &Result{Error: "expected Begin Patch document"}, nil
	}
	preview := *t
	preview.previewMutation = true
	return preview.ExecuteWithContext(ctx, params)
}

func (t *PatchFileTool) applyBeginPatch(ctx context.Context, input string) (*Result, error) {
	files, names, err := parseBeginPatch(input)
	fail := func(err error) (*Result, error) { return &Result{Error: err.Error()}, nil }
	if err != nil {
		return fail(err)
	}
	paths := map[string]string{}
	var locks []string
	for _, name := range names {
		abs, err := t.resolveOverlayWritePath(name)
		if err != nil {
			return fail(err)
		}
		paths[name] = abs
		locks = append(locks, abs)
	}
	if guard := t.editGuard; guard != nil {
		var unlock func() error
		if len(locks) == 1 {
			unlock, err = guard.LockEdit(locks[0])
		} else if locker, ok := guard.(interface {
			LockFiles([]string) (func() error, error)
		}); ok {
			unlock, err = locker.LockFiles(locks)
		} else {
			return fail(fmt.Errorf("edit guard does not support locking multiple files"))
		}
		if err != nil {
			return fail(err)
		}
		defer func() { _ = unlock() }()
	}
	var changes []beginPatchChange
	total := 0
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		change := beginPatchChange{name: file.name, abs: paths[file.name], mode: 0644, add: file.kind == "Add", remove: file.kind == "Delete" || file.move != ""}
		if !change.add {
			info, err := os.Lstat(change.abs)
			if err != nil {
				return fail(err)
			}
			if !info.Mode().IsRegular() {
				return fail(fmt.Errorf("expected regular file: %s", file.name))
			}
			change.mode = info.Mode().Perm()
			change.before, err = t.readMutationFile(change.abs)
			if err != nil {
				return fail(err)
			}
		}
		after, err := file.render(change.before)
		if err != nil {
			return fail(fmt.Errorf("%s: %w", file.name, err))
		}
		if int64(len(after)) > t.mutationFileLimit() {
			return fail(mutationBudgetError(t.mutationFileLimit()))
		}
		total += len(change.before) + len(after)
		if total > 64<<20 {
			return fail(fmt.Errorf("combined patch snapshots exceed 64 MiB"))
		}
		if file.move != "" {
			changes = append(changes, beginPatchChange{name: file.move, abs: paths[file.move], after: after, add: true, mode: change.mode})
		} else {
			change.after = after
		}
		changes = append(changes, change)
	}
	for _, change := range changes {
		if change.add {
			if _, err := os.Lstat(change.abs); !os.IsNotExist(err) {
				return fail(fmt.Errorf("cannot add %s: path exists or is inaccessible", change.name))
			}
		}
		if t.editGuard != nil {
			if err := t.editGuard.ValidateEdit(change.abs, change.before, change.after); err != nil {
				return fail(err)
			}
		}
	}
	if t.previewMutation {
		var diff strings.Builder
		checks := make([]func() error, 0, len(changes))
		for _, change := range changes {
			result, err := t.mutationPreview(change.abs, change.before, change.after, !change.add)
			if err != nil || !result.Success {
				return result, err
			}
			checks = append(checks, result.ValidateApproval)
			if change.add {
				fmt.Fprintf(&diff, "*** Add File: %s\n", change.name)
			}
			if change.remove {
				fmt.Fprintf(&diff, "*** Delete File: %s\n", change.name)
			}
			diff.WriteString(result.DiffPreview.UnifiedDiff)
		}
		return &Result{
			Success: true, NeedsApproval: true,
			DiffPreview: &DiffInfo{FilePath: names[0], UnifiedDiff: diff.String()},
			ValidateApproval: func() error {
				for _, check := range checks {
					if err := check(); err != nil {
						return err
					}
				}
				return nil
			},
		}, nil
	}
	for i, change := range changes {
		err := ctx.Err()
		if err == nil {
			err = t.writeBeginPatchChange(change)
		}
		if err != nil {
			for j := i - 1; j >= 0; j-- {
				reverse := changes[j]
				reverse.before, reverse.after = reverse.after, reverse.before
				reverse.add, reverse.remove = reverse.remove, reverse.add
				if undo := t.writeBeginPatchChange(reverse); undo != nil {
					err = errors.Join(err, fmt.Errorf("rollback %s: %w", reverse.name, undo))
				}
			}
			return fail(err)
		}
	}
	return &Result{Success: true, Data: map[string]any{"files": names, "output": fmt.Sprintf("Applied patch to %d paths", len(names))}}, nil
}

func (t *PatchFileTool) writeBeginPatchChange(change beginPatchChange) error {
	abs, err := t.resolveOverlayWritePath(change.name)
	if err != nil {
		return err
	}
	if abs != change.abs {
		return fmt.Errorf("target changed: %s", change.name)
	}
	if change.add {
		if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
			return err
		}
		file, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, change.mode)
		if err != nil {
			return err
		}
		_, err = file.WriteString(change.after)
		err = errors.Join(err, file.Close())
		if err != nil {
			return errors.Join(err, os.Remove(abs))
		}
		return nil
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("expected regular file: %s", change.name)
	}
	current, err := t.readMutationFile(abs)
	if err != nil {
		return err
	}
	if current != change.before {
		return fmt.Errorf("stale patch target: %s", change.name)
	}
	if change.remove {
		return os.Remove(abs)
	}
	return writeMutationFile(abs, change.after, change.mode)
}
