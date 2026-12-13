package overlay

import (
	"context"
	"fmt"
	"os"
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

type declTargetInfo struct {
	rel     string
	absRoot string
	sym     model.Symbol
	lines   []string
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

func findDeclSymbol(absRoot, rel, name string) (model.Symbol, error) {
	builder := sharedIndexBuilder()
	if builder == nil {
		return model.Symbol{}, fmt.Errorf("overlay: declaration index unavailable for %s", rel)
	}
	idx, err := builder.BuildPaths(context.Background(), absRoot, []string{rel})
	if err != nil {
		return model.Symbol{}, fmt.Errorf("overlay: index %s: %w", rel, err)
	}
	if idx == nil {
		return model.Symbol{}, fmt.Errorf("overlay: declaration index unavailable for %s", rel)
	}
	var matches []model.Symbol
	for _, f := range idx.Files {
		if cleanOverlayRel(f.Path) != rel {
			continue
		}
		for _, sym := range f.Symbols {
			if declSymbolMatches(sym, name) {
				matches = append(matches, sym)
			}
		}
	}
	if len(matches) == 0 {
		return model.Symbol{}, fmt.Errorf("overlay: symbol %q not found in %s", name, rel)
	}
	if len(matches) > 1 {
		return model.Symbol{}, fmt.Errorf("overlay: symbol %q matches %d declarations in %s", name, len(matches), rel)
	}
	return matches[0], nil
}

func resolveDecl(workDir, relPath, symbol string) (declTargetInfo, error) {
	rel, name, err := parseDeclTarget(relPath, symbol)
	if err != nil {
		return declTargetInfo{}, err
	}
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return declTargetInfo{}, err
	}
	sym, err := findDeclSymbol(absRoot, rel, name)
	if err != nil {
		return declTargetInfo{}, err
	}
	content, err := os.ReadFile(joinRel(absRoot, rel))
	if err != nil {
		return declTargetInfo{}, fmt.Errorf("overlay: read %s: %w", rel, err)
	}
	text := strings.ReplaceAll(string(content), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if sym.StartLine < 1 || sym.EndLine < sym.StartLine || sym.EndLine > len(lines) {
		return declTargetInfo{}, fmt.Errorf("overlay: symbol %q in %s has invalid span [%d-%d]", name, rel, sym.StartLine, sym.EndLine)
	}
	return declTargetInfo{rel: rel, absRoot: absRoot, sym: sym, lines: lines}, nil
}

// ReadDecl returns the exact 1-based inclusive span and verbatim text of a
// declaration. Symbol may be a bare name ("Foo"), a qualified name
// ("Type.Method"), or a "path::decl:Name" target (passed as symbol or relPath).
func ReadDecl(workDir, relPath, symbol string) (DeclSpan, error) {
	info, err := resolveDecl(workDir, relPath, symbol)
	if err != nil {
		return DeclSpan{}, err
	}
	text := strings.Join(info.lines[info.sym.StartLine-1:info.sym.EndLine], "\n")
	return DeclSpan{
		RelPath:   info.rel,
		Symbol:    hydrateDisplayName(info.sym),
		Kind:      info.sym.Kind,
		StartLine: info.sym.StartLine,
		EndLine:   info.sym.EndLine,
		Text:      text,
	}, nil
}

// EditDecl replaces the single declaration matching symbol, preserving
// surrounding lines and file permissions. It returns syntax diagnostics for
// the updated content (empty when valid); diagnostics do not prevent the edit.
func EditDecl(workDir, relPath, symbol, replacement string) (DeclEditResult, error) {
	if strings.TrimSpace(replacement) == "" {
		return DeclEditResult{}, fmt.Errorf("overlay: empty replacement for declaration in %s", relPath)
	}
	info, err := resolveDecl(workDir, relPath, symbol)
	if err != nil {
		return DeclEditResult{}, err
	}
	repl := strings.TrimLeft(strings.ReplaceAll(replacement, "\r\n", "\n"), "\n")
	repl = strings.TrimRight(repl, "\n")
	replLines := strings.Split(repl, "\n")
	for i := range replLines {
		replLines[i] = strings.TrimSuffix(replLines[i], "\r")
	}

	fullPath := joinRel(info.absRoot, info.rel)
	fileInfo, err := os.Stat(fullPath)
	if err != nil {
		return DeclEditResult{}, fmt.Errorf("overlay: stat %s: %w", info.rel, err)
	}
	newLines := make([]string, 0, len(info.lines)-(info.sym.EndLine-info.sym.StartLine)+len(replLines))
	newLines = append(newLines, info.lines[:info.sym.StartLine-1]...)
	newLines = append(newLines, replLines...)
	newLines = append(newLines, info.lines[info.sym.EndLine:]...)
	updated := strings.Join(newLines, "\n")
	if err := os.WriteFile(fullPath, []byte(updated), fileInfo.Mode().Perm()); err != nil {
		return DeclEditResult{}, fmt.Errorf("overlay: write %s: %w", info.rel, err)
	}
	return DeclEditResult{
		RelPath:      info.rel,
		Symbol:       hydrateDisplayName(info.sym),
		OldStartLine: info.sym.StartLine,
		OldEndLine:   info.sym.EndLine,
		NewEndLine:   info.sym.StartLine + len(replLines) - 1,
		Diagnostics:  SyntaxDiagnostics(info.rel, []byte(updated)),
	}, nil
}

// DeleteDecl removes the single declaration matching symbol, collapsing a
// redundant blank line at the cut boundary while preserving permissions.
func DeleteDecl(workDir, relPath, symbol string) (DeclEditResult, error) {
	info, err := resolveDecl(workDir, relPath, symbol)
	if err != nil {
		return DeclEditResult{}, err
	}
	fullPath := joinRel(info.absRoot, info.rel)
	fileInfo, err := os.Stat(fullPath)
	if err != nil {
		return DeclEditResult{}, fmt.Errorf("overlay: stat %s: %w", info.rel, err)
	}
	cutIdx := info.sym.StartLine - 1
	newLines := make([]string, 0, len(info.lines)-(info.sym.EndLine-info.sym.StartLine+1))
	newLines = append(newLines, info.lines[:cutIdx]...)
	newLines = append(newLines, info.lines[info.sym.EndLine:]...)
	if cutIdx > 0 && cutIdx < len(newLines) &&
		strings.TrimSpace(newLines[cutIdx-1]) == "" &&
		strings.TrimSpace(newLines[cutIdx]) == "" {
		newLines = append(newLines[:cutIdx], newLines[cutIdx+1:]...)
	}
	updated := strings.Join(newLines, "\n")
	if err := os.WriteFile(fullPath, []byte(updated), fileInfo.Mode().Perm()); err != nil {
		return DeclEditResult{}, fmt.Errorf("overlay: write %s: %w", info.rel, err)
	}
	newEnd := info.sym.StartLine - 1
	if newEnd < 0 {
		newEnd = 0
	}
	return DeclEditResult{
		RelPath:      info.rel,
		Symbol:       hydrateDisplayName(info.sym),
		OldStartLine: info.sym.StartLine,
		OldEndLine:   info.sym.EndLine,
		NewEndLine:   newEnd,
		Deleted:      true,
		Diagnostics:  SyntaxDiagnostics(info.rel, []byte(updated)),
	}, nil
}

// BatchEditDecls applies a sequence of declaration replacements/deletions
// atomically: either all edits succeed or every modified file is restored to its
// original content and permissions.
func BatchEditDecls(workDir string, edits []DeclBatchEdit) ([]DeclEditResult, error) {
	if len(edits) == 0 {
		return nil, fmt.Errorf("overlay: empty declaration edit batch")
	}
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return nil, err
	}

	type fileSnapshot struct {
		path string
		data []byte
		perm os.FileMode
	}
	backups := map[string]fileSnapshot{}
	for i, edit := range edits {
		if !edit.Delete && strings.TrimSpace(edit.Replacement) == "" {
			return nil, fmt.Errorf("overlay: batch edit[%d]: empty replacement for declaration in %s", i, edit.RelPath)
		}
		rel, _, err := parseDeclTarget(edit.RelPath, edit.Symbol)
		if err != nil {
			return nil, fmt.Errorf("overlay: batch edit[%d]: %w", i, err)
		}
		if _, seen := backups[rel]; !seen {
			fullPath := joinRel(absRoot, rel)
			st, err := os.Stat(fullPath)
			if err != nil {
				return nil, fmt.Errorf("overlay: batch edit[%d]: stat %s: %w", i, rel, err)
			}
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				return nil, fmt.Errorf("overlay: batch edit[%d]: read %s: %w", i, rel, err)
			}
			backups[rel] = fileSnapshot{path: fullPath, data: raw, perm: st.Mode().Perm()}
		}
	}

	restoreAll := func() {
		for _, snap := range backups {
			_ = os.WriteFile(snap.path, snap.data, snap.perm)
		}
	}

	results := make([]DeclEditResult, 0, len(edits))
	for i, edit := range edits {
		var res DeclEditResult
		var applyErr error
		if edit.Delete {
			res, applyErr = DeleteDecl(absRoot, edit.RelPath, edit.Symbol)
		} else {
			res, applyErr = EditDecl(absRoot, edit.RelPath, edit.Symbol, edit.Replacement)
		}
		if applyErr != nil {
			restoreAll()
			return nil, fmt.Errorf("overlay: batch edit[%d]: %w", i, applyErr)
		}
		results = append(results, res)
	}
	return results, nil
}

// ListFileDecls returns all declarations in relPath sorted by 1-based start line.
func ListFileDecls(workDir, relPath string) ([]DeclSpan, error) {
	rel := cleanOverlayRel(stripDeclSuffix(relPath))
	if err := ValidateRelPath(rel); err != nil {
		return nil, err
	}
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return nil, err
	}
	builder := sharedIndexBuilder()
	if builder == nil {
		return nil, fmt.Errorf("overlay: declaration index unavailable for %s", rel)
	}
	idx, err := builder.BuildPaths(context.Background(), absRoot, []string{rel})
	if err != nil {
		return nil, fmt.Errorf("overlay: index %s: %w", rel, err)
	}
	if idx == nil {
		return nil, fmt.Errorf("overlay: declaration index unavailable for %s", rel)
	}
	content, err := os.ReadFile(joinRel(absRoot, rel))
	if err != nil {
		return nil, fmt.Errorf("overlay: read %s: %w", rel, err)
	}
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")

	var syms []model.Symbol
	for _, f := range idx.Files {
		if cleanOverlayRel(f.Path) == rel {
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
