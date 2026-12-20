package overlay

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"m31labs.dev/canopy/pkg/model"
)

// DeclSpan is the exact 1-based inclusive line span of a single declaration.
type DeclSpan struct {
	RelPath   string
	Symbol    string
	Kind      string
	StartLine int
	EndLine   int
	Text      string
}

// DeclEditResult reports the line movement caused by an EditDecl or DeleteDecl operation.
type DeclEditResult struct {
	RelPath      string
	Symbol       string
	OldStartLine int
	OldEndLine   int
	NewEndLine   int
	Deleted      bool
	Diagnostics  string
}

// DeclBatchEdit describes one declaration replacement or deletion inside BatchEditDecls.
type DeclBatchEdit struct {
	RelPath     string `json:"path"`
	Symbol      string `json:"symbol"`
	Replacement string `json:"replacement"`
	Delete      bool   `json:"delete,omitempty"`
}

func parseDeclTarget(relPath, symbol string) (string, string, error) {
	rel := strings.TrimSpace(relPath)
	sym := strings.TrimSpace(symbol)
	if idx := strings.Index(rel, "::decl:"); idx >= 0 {
		if sym == "" {
			sym = rel[idx+len("::decl:"):]
		}
		rel = rel[:idx]
	}
	if idx := strings.Index(sym, "::decl:"); idx >= 0 {
		if rel == "" {
			rel = sym[:idx]
		}
		sym = sym[idx+len("::decl:"):]
	}
	sym = declSymbolName(sym)
	rel = cleanOverlayRel(rel)
	if err := ValidateRelPath(rel); err != nil {
		return "", "", err
	}
	if sym == "" {
		return "", "", fmt.Errorf("overlay: empty declaration symbol for %s", rel)
	}
	return rel, sym, nil
}

func declSymbolMatches(sym model.Symbol, name string) bool {
	if sym.Name == name || hydrateSymbolMatches(sym, name) {
		return true
	}
	if sym.Receiver == "" {
		return false
	}
	trimmedName := strings.TrimPrefix(name, "*")
	if strings.TrimPrefix(hydrateDisplayName(sym), "*") == trimmedName {
		return true
	}
	fields := strings.Fields(sym.Receiver)
	if len(fields) == 0 {
		return false
	}
	last := strings.TrimPrefix(fields[len(fields)-1], "*")
	return last+"."+sym.Name == name || "*"+last+"."+sym.Name == name || last+"."+sym.Name == trimmedName
}

// Resolve against the current bytes so each operation observes earlier edits.
func resolveDeclContent(rel, name string, content []byte) (model.Symbol, []string, error) {
	parser, ok := sharedIndexBuilder().ParserForPath(rel)
	if !ok || parser == nil {
		return model.Symbol{}, nil, fmt.Errorf("overlay: declaration index unavailable for %s", rel)
	}
	file, err := parser.Parse(rel, content)
	if err != nil {
		return model.Symbol{}, nil, fmt.Errorf("overlay: index %s: %w", rel, err)
	}
	var sym model.Symbol
	count := 0
	for _, candidate := range file.Symbols {
		if declSymbolMatches(candidate, name) {
			sym = candidate
			count++
		}
	}
	if count == 0 {
		return model.Symbol{}, nil, fmt.Errorf("overlay: symbol %q not found in %s", name, rel)
	}
	if count > 1 {
		return model.Symbol{}, nil, fmt.Errorf("overlay: symbol %q matches %d declarations in %s", name, count, rel)
	}
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	if sym.StartLine < 1 || sym.EndLine < sym.StartLine || sym.EndLine > len(lines) {
		return model.Symbol{}, nil, fmt.Errorf("overlay: symbol %q in %s has invalid span [%d-%d]", name, rel, sym.StartLine, sym.EndLine)
	}
	return sym, lines, nil
}

// ReadDecl returns the exact 1-based inclusive span and verbatim text of a
// declaration. Symbol may be a bare name ("Foo"), a qualified name
// ("Type.Method"), or a "path::decl:Name" target (passed as symbol or relPath).
func ReadDecl(workDir, relPath, symbol string) (DeclSpan, error) {
	return readDecl(workDir, nil, relPath, symbol)
}

// ReadDeclInSession returns the declaration span read through the session
// view: claimed files come from the writable shadow layer and unclaimed
// files from the live workdir. A nil session delegates to ReadDecl with
// an empty workDir.
func ReadDeclInSession(sess *Session, relPath, symbol string) (DeclSpan, error) {
	if sess == nil {
		return ReadDecl("", relPath, symbol)
	}
	return readDecl(sess.Root(), sess, relPath, symbol)
}

func readDecl(workDir string, sess *Session, relPath, symbol string) (DeclSpan, error) {
	rel, name, err := parseDeclTarget(relPath, symbol)
	if err != nil {
		return DeclSpan{}, err
	}
	var path string
	if sess != nil {
		path, _, err = sess.ResolveHostPath(rel)
	} else {
		path, err = confineWorkspacePath(workDir, rel)
	}
	if err != nil {
		return DeclSpan{}, err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return DeclSpan{}, fmt.Errorf("overlay: read %s: %w", rel, err)
	}
	sym, lines, err := resolveDeclContent(rel, name, content)
	if err != nil {
		return DeclSpan{}, err
	}
	return DeclSpan{RelPath: rel, Symbol: hydrateDisplayName(sym), Kind: sym.Kind, StartLine: sym.StartLine, EndLine: sym.EndLine, Text: strings.Join(lines[sym.StartLine-1:sym.EndLine], "\n")}, nil
}

// EditDecl replaces the single declaration matching symbol, preserving
// surrounding lines and file permissions. It returns syntax diagnostics for
// the updated content (empty when valid); diagnostics do not prevent the edit.
func EditDecl(workDir, relPath, symbol, replacement string) (DeclEditResult, error) {
	return editOneDecl(workDir, nil, DeclBatchEdit{RelPath: relPath, Symbol: symbol, Replacement: replacement})
}

// EditDeclInSession replaces the declaration read through the session
// view, writing only to the session's writable layer. Writes to
// unclaimed paths are rejected. A nil session delegates to EditDecl
// with an empty workDir.
func EditDeclInSession(sess *Session, relPath, symbol, replacement string) (DeclEditResult, error) {
	if sess == nil {
		return EditDecl("", relPath, symbol, replacement)
	}
	return editOneDecl(sess.Root(), sess, DeclBatchEdit{RelPath: relPath, Symbol: symbol, Replacement: replacement})
}

func editOneDecl(workDir string, sess *Session, edit DeclBatchEdit) (DeclEditResult, error) {
	results, err := batchEditDecls(workDir, sess, []DeclBatchEdit{edit})
	if err != nil {
		return DeclEditResult{}, err
	}
	return results[0], nil
}

// DeleteDecl removes the single declaration matching symbol, collapsing a
// redundant blank line at the cut boundary while preserving permissions.
func DeleteDecl(workDir, relPath, symbol string) (DeclEditResult, error) {
	return editOneDecl(workDir, nil, DeclBatchEdit{RelPath: relPath, Symbol: symbol, Delete: true})
}

// DeleteDeclInSession removes the declaration read through the session
// view, writing only to the session's writable layer. Writes to
// unclaimed paths are rejected. A nil session delegates to DeleteDecl
// with an empty workDir.
func DeleteDeclInSession(sess *Session, relPath, symbol string) (DeclEditResult, error) {
	if sess == nil {
		return DeleteDecl("", relPath, symbol)
	}
	return editOneDecl(sess.Root(), sess, DeclBatchEdit{RelPath: relPath, Symbol: symbol, Delete: true})
}

// BatchEditDecls applies a sequence of declaration replacements/deletions
// atomically: either all edits succeed or every modified file is restored to its
// original content and permissions.
func BatchEditDecls(workDir string, edits []DeclBatchEdit) ([]DeclEditResult, error) {
	return batchEditDecls(workDir, nil, edits)
}

// BatchEditDeclsInSession applies declaration replacements/deletions
// through the session view atomically: snapshots are taken from and
// restored to each target's host path (the shadow layer for claimed
// files) on failure. Writes to unclaimed paths are rejected before any
// edit is applied. A nil session delegates to BatchEditDecls with an
// empty workDir.
func BatchEditDeclsInSession(sess *Session, edits []DeclBatchEdit) ([]DeclEditResult, error) {
	if sess == nil {
		return BatchEditDecls("", edits)
	}
	return batchEditDecls(sess.Root(), sess, edits)
}

func batchEditDecls(workDir string, sess *Session, edits []DeclBatchEdit) ([]DeclEditResult, error) {
	if len(edits) == 0 {
		return nil, fmt.Errorf("overlay: empty declaration edit batch")
	}
	var absRoot string
	if sess == nil {
		var err error
		absRoot, err = canonicalWorkDir(workDir)
		if err != nil {
			return nil, err
		}
	} else {
		absRoot = sess.Root()
	}

	type fileSnapshot struct {
		path          string
		data, current []byte
		perm          os.FileMode
	}
	backups := map[string]*fileSnapshot{}
	var order []string
	results := make([]DeclEditResult, len(edits))
	for i, edit := range edits {
		if !edit.Delete && strings.TrimSpace(edit.Replacement) == "" {
			return nil, fmt.Errorf("overlay: batch edit[%d]: empty replacement for declaration in %s", i, edit.RelPath)
		}
		rel, name, err := parseDeclTarget(edit.RelPath, edit.Symbol)
		if err != nil {
			return nil, fmt.Errorf("overlay: batch edit[%d]: %w", i, err)
		}
		fullPath := joinRel(absRoot, rel)
		if sess == nil {
			fullPath, err = confineWorkspacePath(workDir, rel)
			if err != nil {
				return nil, fmt.Errorf("overlay: batch edit[%d]: %w", i, err)
			}
		}
		if sess != nil {
			hostPath, writable, err := sess.ResolveHostPath(rel)
			if err != nil {
				return nil, fmt.Errorf("overlay: batch edit[%d]: %w", i, err)
			}
			if !writable {
				return nil, fmt.Errorf("overlay: batch edit[%d]: refusing write to read-only path %q outside claimed resources", i, rel)
			}
			fullPath = hostPath
		}
		if _, seen := backups[rel]; !seen {
			st, err := os.Stat(fullPath)
			if err != nil {
				return nil, fmt.Errorf("overlay: batch edit[%d]: stat %s: %w", i, rel, err)
			}
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				return nil, fmt.Errorf("overlay: batch edit[%d]: read %s: %w", i, rel, err)
			}
			backups[rel] = &fileSnapshot{path: fullPath, data: raw, current: raw, perm: st.Mode().Perm()}
			order = append(order, rel)
		}
		file := backups[rel]
		sym, lines, err := resolveDeclContent(rel, name, file.current)
		if err != nil {
			return nil, fmt.Errorf("overlay: batch edit[%d]: %w", i, err)
		}
		var replacement []string
		if !edit.Delete {
			repl := strings.Trim(strings.ReplaceAll(edit.Replacement, "\r\n", "\n"), "\n")
			replacement = strings.Split(repl, "\n")
			for j := range replacement {
				replacement[j] = strings.TrimSuffix(replacement[j], "\r")
			}
		}
		start, end := sym.StartLine-1, sym.EndLine
		if edit.Delete && start > 0 && end < len(lines) && strings.TrimSpace(lines[start-1]) == "" && strings.TrimSpace(lines[end]) == "" {
			end++
		}
		lines = slices.Replace(lines, start, end, replacement...)
		file.current = []byte(strings.Join(lines, "\n"))
		results[i] = DeclEditResult{RelPath: rel, Symbol: hydrateDisplayName(sym), OldStartLine: sym.StartLine, OldEndLine: sym.EndLine, NewEndLine: start + len(replacement), Deleted: edit.Delete, Diagnostics: SyntaxDiagnostics(rel, file.current)}
	}
	for i, rel := range order {
		file := backups[rel]
		if bytes.Equal(file.data, file.current) {
			continue
		}
		if err := os.WriteFile(file.path, file.current, file.perm); err != nil {
			// Include the failing write, which may already have truncated its file.
			for _, prev := range order[:i+1] {
				snap := backups[prev]
				if !bytes.Equal(snap.data, snap.current) {
					_ = os.WriteFile(snap.path, snap.data, snap.perm)
				}
			}
			return nil, fmt.Errorf("overlay: write %s: %w", rel, err)
		}
	}
	return results, nil
}

func confineWorkspacePath(workDir, rel string) (string, error) {
	root, err := canonicalWorkDir(workDir)
	if err != nil {
		return "", err
	}
	if err := ValidateRelPath(rel); err != nil {
		return "", err
	}
	target := joinRel(root, rel)
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("overlay: refusing symlink leaf %q", rel)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("overlay: inspect %s: %w", rel, err)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil {
		return "", fmt.Errorf("overlay: resolve parent for %s: %w", rel, err)
	}
	resolved := filepath.Join(parent, filepath.Base(target))
	inside, err := filepath.Rel(root, resolved)
	if err != nil || inside == "." || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) || filepath.IsAbs(inside) {
		return "", fmt.Errorf("overlay: path %q escapes workspace", rel)
	}
	return resolved, nil
}

// ListFileDecls returns all declarations in relPath sorted by 1-based start line.
func ListFileDecls(workDir, relPath string) ([]DeclSpan, error) {
	return listFileDecls(workDir, nil, relPath)
}

// ListFileDeclsInSession returns all declarations in relPath read through the
// session view, sorted by 1-based start line. A nil session delegates to
// ListFileDecls with an empty workDir.
func ListFileDeclsInSession(sess *Session, relPath string) ([]DeclSpan, error) {
	if sess == nil {
		return ListFileDecls("", relPath)
	}
	return listFileDecls(sess.Root(), sess, relPath)
}

func listFileDecls(workDir string, sess *Session, relPath string) ([]DeclSpan, error) {
	rel := cleanOverlayRel(stripDeclSuffix(relPath))
	if err := ValidateRelPath(rel); err != nil {
		return nil, err
	}
	var (
		hostDir  string
		hostFile string
		fullPath string
	)
	if sess != nil {
		resolved, _, err := sess.ResolveHostPath(rel)
		if err != nil {
			return nil, err
		}
		fullPath = resolved
		hostDir = filepath.Dir(resolved)
		hostFile = filepath.Base(resolved)
	} else {
		absRoot, err := canonicalWorkDir(workDir)
		if err != nil {
			return nil, err
		}
		hostDir = absRoot
		hostFile = rel
		fullPath = joinRel(absRoot, rel)
	}
	builder := sharedIndexBuilder()
	if builder == nil {
		return nil, fmt.Errorf("overlay: declaration index unavailable for %s", rel)
	}
	idx, err := builder.BuildPaths(context.Background(), hostDir, []string{hostFile})
	if err != nil {
		return nil, fmt.Errorf("overlay: index %s: %w", rel, err)
	}
	if idx == nil {
		return nil, fmt.Errorf("overlay: declaration index unavailable for %s", rel)
	}
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, fmt.Errorf("overlay: read %s: %w", rel, err)
	}
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")

	wantPath := cleanOverlayRel(hostFile)
	var syms []model.Symbol
	for _, f := range idx.Files {
		if cleanOverlayRel(f.Path) == wantPath {
			syms = append(syms, f.Symbols...)
		}
	}
	slices.SortFunc(syms, func(a, b model.Symbol) int {
		if a.StartLine != b.StartLine {
			return a.StartLine - b.StartLine
		}
		return a.EndLine - b.EndLine
	})
	spans := make([]DeclSpan, 0, len(syms))
	for _, sym := range syms {
		if sym.StartLine < 1 || sym.EndLine < sym.StartLine || sym.EndLine > len(lines) {
			continue
		}
		spans = append(spans, DeclSpan{
			RelPath:   rel,
			Symbol:    hydrateDisplayName(sym),
			Kind:      sym.Kind,
			StartLine: sym.StartLine,
			EndLine:   sym.EndLine,
			Text:      strings.Join(lines[sym.StartLine-1:sym.EndLine], "\n"),
		})
	}
	return spans, nil
}

func truncateToBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := s[:maxBytes]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	if idx := strings.LastIndex(cut, "\n"); idx > 0 {
		cut = cut[:idx]
	}
	return cut
}

// PackAutoContext combines verbatim ReadDecl blocks for any "::decl:"
// resources with HydrateContext output, bounded to maxBytes (default 24 KiB).
func PackAutoContext(workDir string, resources []string, seedChanges []FileChange, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		maxBytes = 24 * 1024
	}
	var declBuilder strings.Builder
	seen := map[string]bool{}
	for _, r := range resources {
		if !strings.Contains(r, "::decl:") {
			continue
		}
		rel, name, err := parseDeclTarget(r, "")
		if err != nil {
			continue
		}
		key := rel + "\x00" + name
		if seen[key] {
			continue
		}
		seen[key] = true
		span, err := ReadDecl(workDir, rel, name)
		if err != nil {
			continue
		}
		fmt.Fprintf(&declBuilder, "[decl:%s::decl:%s]\n%s\n", span.RelPath, span.Symbol, span.Text)
	}

	include := true
	hydrated, err := HydrateContext(workDir, resources, seedChanges, HydrateOptions{
		IncludeImports: &include,
		IncludeCallers: &include,
		MaxBytes:       maxBytes,
	})
	if err != nil && declBuilder.Len() == 0 {
		return "", err
	}
	var b strings.Builder
	if declBuilder.Len() > 0 {
		b.WriteString(declBuilder.String())
	}
	if hydrated != "" {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteString("\n")
		}
		b.WriteString(hydrated)
	}
	return truncateToBytes(b.String(), maxBytes), nil
}

// UnifiedDiffForChanges returns a unified diff for changes, or "" when empty.
func UnifiedDiffForChanges(changes []FileChange) string {
	if len(changes) == 0 {
		return ""
	}
	return buildPatch(changes)
}
