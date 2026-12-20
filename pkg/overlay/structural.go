package overlay

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	"m31labs.dev/canopy/pkg/impact"
	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/structdiff"
	"m31labs.dev/canopy/pkg/testmap"
)

var sharedIndexBuilder = sync.OnceValue(index.NewBuilder)

// SyntaxDiagnostics parses content with the tree-sitter grammar detected
// from relPath and reports up to eight syntax errors. It returns an empty
// string for unknown languages, empty content, parse failures, and
// syntactically valid content.
func SyntaxDiagnostics(relPath string, content []byte) string {
	entry := grammars.DetectLanguage(relPath)
	if entry == nil || len(content) == 0 {
		return ""
	}

	var tree *gotreesitter.Tree
	var parseErr error
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				tree = nil
				parseErr = fmt.Errorf("parse panic: %v", recovered)
			}
		}()
		tree, parseErr = entry.Parse(content)
	}()
	if parseErr != nil || tree == nil {
		return ""
	}
	defer tree.Release()

	root := tree.RootNode()
	if root == nil || !root.HasErrorOrMissing() {
		return ""
	}

	var lang *gotreesitter.Language
	if entry.Language != nil {
		lang = entry.Language()
	}

	var errs []string
	gotreesitter.Walk(root, func(n *gotreesitter.Node, _ int) gotreesitter.WalkAction {
		if len(errs) >= 8 {
			return gotreesitter.WalkStop
		}
		if n == nil {
			return gotreesitter.WalkContinue
		}
		if n.IsError() {
			pt := n.StartPoint()
			snippet := n.Text(content)
			if len(snippet) > 48 {
				snippet = snippet[:48]
			}
			snippet = strings.Join(strings.Fields(snippet), " ")
			errs = append(errs, fmt.Sprintf("%s:%d:%d: syntax error near %q", relPath, pt.Row+1, pt.Column+1, snippet))
			return gotreesitter.WalkSkipChildren
		}
		if n.IsMissing() {
			pt := n.StartPoint()
			errs = append(errs, fmt.Sprintf("%s:%d:%d: missing %s", relPath, pt.Row+1, pt.Column+1, n.Type(lang)))
			return gotreesitter.WalkSkipChildren
		}
		return gotreesitter.WalkContinue
	})
	return strings.Join(errs, "\n")
}

func cleanOverlayRel(p string) string {
	return path.Clean(filepath.ToSlash(p))
}

// OverlayIndex returns a copy of base with changes applied in memory.
// Deleted files are removed, unsupported files are ignored, and parse
// failures are recorded in the returned index's Errors.
func OverlayIndex(base *model.Index, changes []FileChange) (*model.Index, error) {
	next := &model.Index{}
	filesByPath := map[string]model.FileSummary{}
	errorsByPath := map[string]model.ParseError{}

	if base != nil {
		next.Version = base.Version
		next.Root = base.Root
		if base.ConfigHashes != nil {
			next.ConfigHashes = make(map[string]string, len(base.ConfigHashes))
			for k, v := range base.ConfigHashes {
				next.ConfigHashes[k] = v
			}
		}
		for _, f := range base.Files {
			rel := cleanOverlayRel(f.Path)
			if rel == "." || rel == "" {
				continue
			}
			cloned := f
			cloned.Path = rel
			filesByPath[rel] = cloned
		}
		for _, e := range base.Errors {
			rel := cleanOverlayRel(e.Path)
			if rel == "." || rel == "" {
				continue
			}
			cloned := e
			cloned.Path = rel
			errorsByPath[rel] = cloned
		}
	}

	builder := sharedIndexBuilder()
	for _, ch := range changes {
		rel := cleanOverlayRel(stripDeclSuffix(ch.RelPath))
		if rel == "." || rel == "" {
			continue
		}
		if ch.Deleted {
			delete(filesByPath, rel)
			delete(errorsByPath, rel)
			continue
		}
		if builder == nil {
			continue
		}
		p, ok := builder.ParserForPath(rel)
		if !ok || p == nil {
			continue
		}
		summary, err := p.Parse(rel, ch.After)
		if err != nil {
			delete(filesByPath, rel)
			errorsByPath[rel] = model.ParseError{Path: rel, Error: err.Error()}
			continue
		}
		summary.Path = rel
		summary.SizeBytes = int64(len(ch.After))
		filesByPath[rel] = summary
		delete(errorsByPath, rel)
	}

	if len(filesByPath) > 0 {
		next.Files = make([]model.FileSummary, 0, len(filesByPath))
		for _, f := range filesByPath {
			next.Files = append(next.Files, f)
		}
		slices.SortFunc(next.Files, func(a, b model.FileSummary) int {
			return strings.Compare(a.Path, b.Path)
		})
	}
	if len(errorsByPath) > 0 {
		next.Errors = make([]model.ParseError, 0, len(errorsByPath))
		for _, e := range errorsByPath {
			next.Errors = append(next.Errors, e)
		}
		slices.SortFunc(next.Errors, func(a, b model.ParseError) int {
			return strings.Compare(a.Path, b.Path)
		})
	}
	return next, nil
}

// AnalyzeChanges computes the structural delta between the base and after
// contents of changes, seeded from the files currently on disk in the
// changed files' parent directories.
func AnalyzeChanges(workDir string, changes []FileChange) (StructuralDelta, error) {
	if len(changes) == 0 {
		return StructuralDelta{}, nil
	}
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return StructuralDelta{}, err
	}

	changedSet := map[string]bool{}
	changesByRel := map[string]FileChange{}
	parentDirs := map[string]bool{}
	for _, ch := range changes {
		rel := cleanOverlayRel(stripDeclSuffix(ch.RelPath))
		if rel == "." || rel == "" {
			continue
		}
		changedSet[rel] = true
		changesByRel[rel] = ch
		parentDirs[filepath.Dir(joinRel(absRoot, rel))] = true
	}
	if len(changedSet) == 0 {
		return StructuralDelta{}, nil
	}

	delta := StructuralDelta{ChangedFiles: structuralSortedKeys(changedSet)}
	builder := sharedIndexBuilder()

	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		resolvedRoot = absRoot
	}
	seedSet := map[string]bool{}
	for dir := range parentDirs {
		resolvedDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		relToRoot, err := filepath.Rel(resolvedRoot, resolvedDir)
		if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) || filepath.IsAbs(relToRoot) {
			continue
		}
		entries, err := os.ReadDir(resolvedDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.Type()&fs.ModeSymlink != 0 || !entry.Type().IsRegular() {
				continue
			}
			relOS, err := filepath.Rel(resolvedRoot, filepath.Join(resolvedDir, entry.Name()))
			if err != nil {
				continue
			}
			rel := cleanOverlayRel(relOS)
			if rel == "." || rel == "" || shouldIgnoreRel(rel) {
				continue
			}
			if builder != nil {
				if p, ok := builder.ParserForPath(rel); !ok || p == nil {
					continue
				}
			}
			seedSet[rel] = true
		}
	}
	seedFiles := structuralSortedKeys(seedSet)

	var diskIdx *model.Index
	if builder != nil {
		diskIdx, _ = cachedBuildPaths(context.Background(), builder, absRoot, seedFiles)
	}
	if diskIdx == nil {
		diskIdx = &model.Index{Root: absRoot}
	}

	baseOverrides := make([]FileChange, 0, len(changes))
	for _, ch := range changes {
		rel := cleanOverlayRel(stripDeclSuffix(ch.RelPath))
		if rel == "." || rel == "" {
			continue
		}
		override := FileChange{RelPath: rel}
		if !ch.BaseExists {
			override.Deleted = true
		} else {
			override.BaseExists = true
			override.Base = ch.Base
			override.After = ch.Base
		}
		baseOverrides = append(baseOverrides, override)
	}

	baseIdx, err := OverlayIndex(diskIdx, baseOverrides)
	if err != nil {
		return StructuralDelta{}, err
	}
	afterIdx, err := OverlayIndex(baseIdx, changes)
	if err != nil {
		return StructuralDelta{}, err
	}

	diff := structdiff.Compare(baseIdx, afterIdx)

	sigSet := map[string]bool{}
	modSet := map[string]bool{}
	signatureChanged := len(diff.AddedSymbols) > 0 || len(diff.RemovedSymbols) > 0 || len(diff.ImportChanges) > 0
	for _, s := range diff.AddedSymbols {
		sigSet[s.Name] = true
		modSet[s.Name] = true
	}
	for _, s := range diff.RemovedSymbols {
		sigSet[s.Name] = true
		modSet[s.Name] = true
	}
	for _, m := range diff.ModifiedSymbols {
		modSet[m.After.Name] = true
		if slices.Contains(m.Fields, "signature") {
			signatureChanged = true
			sigSet[m.After.Name] = true
		}
	}

	baseFilesByPath := map[string]model.FileSummary{}
	for _, f := range baseIdx.Files {
		baseFilesByPath[cleanOverlayRel(f.Path)] = f
	}
	afterFilesByPath := map[string]model.FileSummary{}
	for _, f := range afterIdx.Files {
		afterFilesByPath[cleanOverlayRel(f.Path)] = f
	}
	for _, rel := range delta.ChangedFiles {
		ch := changesByRel[rel]
		var beforeLines, afterLines []string
		baseFile, ok := baseFilesByPath[rel]
		if !ok {
			continue
		}
		afterFile, ok := afterFilesByPath[rel]
		if !ok {
			continue
		}
		beforeByKey := map[string]model.Symbol{}
		for _, sym := range baseFile.Symbols {
			beforeByKey[structuralSymbolKey(sym)] = sym
		}
		for _, afterSym := range afterFile.Symbols {
			beforeSym, ok := beforeByKey[structuralSymbolKey(afterSym)]
			if !ok {
				continue
			}
			if beforeLines == nil {
				beforeLines = strings.Split(string(ch.Base), "\n")
				afterLines = strings.Split(string(ch.After), "\n")
			}
			beforeText := structuralLineRange(beforeLines, beforeSym.StartLine, beforeSym.EndLine)
			afterText := structuralLineRange(afterLines, afterSym.StartLine, afterSym.EndLine)
			if !slices.Equal(beforeText, afterText) {
				modSet[afterSym.Name] = true
			}
		}
	}

	delta.SignatureChanged = signatureChanged
	delta.ChangedSignatures = structuralSortedKeys(sigSet)
	delta.ModifiedSymbols = structuralSortedKeys(modSet)

	impactedSet := map[string]bool{}
	var wideAfterIdx *model.Index
	if delta.SignatureChanged && len(delta.ChangedSignatures) > 0 {
		wideFiles := structuralCollectWideFiles(absRoot)
		var wideDiskIdx *model.Index
		if builder != nil {
			wideDiskIdx, _ = cachedBuildPaths(context.Background(), builder, absRoot, wideFiles)
		}
		if wideDiskIdx == nil {
			wideDiskIdx = &model.Index{Root: absRoot}
		}
		wideAfter, err := OverlayIndex(wideDiskIdx, changes)
		if err == nil && wideAfter != nil {
			wideAfterIdx = wideAfter
			if result, err := impact.Analyze(wideAfter, impact.Options{Changed: delta.ChangedSignatures, MaxDepth: 3}); err == nil && result != nil {
				for _, f := range result.AffectedFiles {
					rel := cleanOverlayRel(f)
					if rel == "." || rel == "" {
						continue
					}
					impactedSet[rel] = true
				}
				delta.ImpactedFiles = structuralSortedKeys(impactedSet)
			}
		}
	}

	analysisIdx := afterIdx
	if wideAfterIdx != nil {
		analysisIdx = wideAfterIdx
	}
	if analysisIdx != nil {
		if report, err := testmap.Map(analysisIdx, testmap.Options{MaxDepth: 3}); err == nil && report != nil {
			suggested := map[string]bool{}
			for _, m := range report.Mappings {
				if !modSet[m.Symbol] {
					continue
				}
				mFile := cleanOverlayRel(m.File)
				if !changedSet[mFile] && !impactedSet[mFile] {
					continue
				}
				for _, tref := range m.Tests {
					if tref.Name != "" {
						suggested[tref.Name] = true
					}
				}
			}
			if len(suggested) == 0 {
				for _, m := range report.Mappings {
					mFile := cleanOverlayRel(m.File)
					if !changedSet[mFile] {
						continue
					}
					for _, tref := range m.Tests {
						if tref.Name != "" {
							suggested[tref.Name] = true
						}
					}
				}
			}
			if len(suggested) > 0 {
				delta.SuggestedTests = structuralSortedKeys(suggested)
				escaped := make([]string, 0, len(delta.SuggestedTests))
				for _, name := range delta.SuggestedTests {
					escaped = append(escaped, regexp.QuoteMeta(name))
				}
				delta.SuggestedRunRegex = "^(" + strings.Join(escaped, "|") + ")$"
			}
		}
	}

	return delta, nil
}

func structuralSortedKeys(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func structuralSymbolKey(sym model.Symbol) string {
	return sym.Kind + "|" + sym.Receiver + "|" + sym.Name
}

func structuralLineRange(lines []string, start, end int) []string {
	start = max(start, 1)
	end = min(end, len(lines))
	// Both missing ranges and a single empty line previously joined to "".
	if start > end || (start == end && lines[start-1] == "") {
		return nil
	}
	return lines[start-1 : end]
}

func structuralShouldSkipWide(rel string) bool {
	if shouldIgnoreRel(rel) {
		return true
	}
	for _, seg := range strings.Split(rel, "/") {
		switch seg {
		case ".git", ".graft", ".buckley", "node_modules", "vendor":
			return true
		}
	}
	return false
}

func structuralCollectWideFiles(absRoot string) []string {
	var files []string
	seen := map[string]bool{}
	builder := sharedIndexBuilder()
	_ = filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relOS, err := filepath.Rel(absRoot, p)
		if err != nil {
			return nil
		}
		rel := filepath.ToSlash(relOS)
		if d.IsDir() {
			if rel != "." && structuralShouldSkipWide(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if len(files) >= 512 {
			return filepath.SkipAll
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if structuralShouldSkipWide(rel) {
			return nil
		}
		if builder != nil {
			if p, ok := builder.ParserForPath(rel); !ok || p == nil {
				return nil
			}
		}
		rel = path.Clean(rel)
		if rel == "." || rel == "" || seen[rel] {
			return nil
		}
		seen[rel] = true
		files = append(files, rel)
		if len(files) >= 512 {
			return filepath.SkipAll
		}
		return nil
	})
	slices.Sort(files)
	return files
}
