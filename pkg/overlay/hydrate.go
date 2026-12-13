package overlay

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"m31labs.dev/canopy/pkg/model"
)

type HydrateOptions struct {
	MaxBytes          int // default 12288
	MaxDeclLines      int // default 60
	MaxOutlineSymbols int // default 40
	MaxSiblingSymbols int // default 30
}

func HydrateContext(workDir string, resources []string, seedChanges []FileChange, opts HydrateOptions) (string, error) {
	if len(resources) == 0 || strings.TrimSpace(workDir) == "" {
		return "", nil
	}
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return "", err
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = 12288
	}
	if opts.MaxDeclLines <= 0 {
		opts.MaxDeclLines = 60
	}
	if opts.MaxOutlineSymbols <= 0 {
		opts.MaxOutlineSymbols = 40
	}
	if opts.MaxSiblingSymbols <= 0 {
		opts.MaxSiblingSymbols = 30
	}

	targetSet := map[string]bool{}
	declSetByFile := map[string]map[string]bool{}
	declKeysByFile := map[string][]string{}
	for _, r := range resources {
		var rel, declKey string
		if idx := strings.Index(r, "::decl:"); idx >= 0 {
			rel = cleanOverlayRel(r[:idx])
			declKey = r[idx+2:]
		} else {
			rel = cleanOverlayRel(r)
		}
		if ValidateRelPath(rel) != nil {
			continue
		}
		targetSet[rel] = true
		if declKey != "" {
			if declSetByFile[rel] == nil {
				declSetByFile[rel] = map[string]bool{}
			}
			if !declSetByFile[rel][declKey] {
				declSetByFile[rel][declKey] = true
				declKeysByFile[rel] = append(declKeysByFile[rel], declKey)
			}
		}
	}
	targetFiles := structuralSortedKeys(targetSet)
	if len(targetFiles) == 0 {
		return "", nil
	}
	for rel := range declKeysByFile {
		slices.Sort(declKeysByFile[rel])
	}

	seedByRel := map[string]FileChange{}
	for _, ch := range seedChanges {
		rel := cleanOverlayRel(stripDeclSuffix(ch.RelPath))
		if rel == "" || rel == "." {
			continue
		}
		seedByRel[rel] = ch
	}

	parentDirSet := map[string]bool{}
	for _, rel := range targetFiles {
		parentDirSet[path.Dir(rel)] = true
	}
	for rel := range seedByRel {
		parentDirSet[path.Dir(rel)] = true
	}
	parentDirs := structuralSortedKeys(parentDirSet)

	builder := sharedIndexBuilder()
	seedSet := map[string]bool{}
	for _, dir := range parentDirs {
		dirPath := joinRel(absRoot, dir)
		if dir == "." {
			dirPath = absRoot
		}
		entries, err := os.ReadDir(dirPath)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			rel := cleanOverlayRel(path.Join(dir, entry.Name()))
			if rel == "" || rel == "." || shouldIgnoreRel(rel) {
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
	ensureRels := make([]string, 0, len(targetFiles)+len(seedByRel))
	ensureRels = append(ensureRels, targetFiles...)
	for rel := range seedByRel {
		ensureRels = append(ensureRels, rel)
	}
	for _, rel := range ensureRels {
		if builder != nil {
			if p, ok := builder.ParserForPath(rel); !ok || p == nil {
				continue
			}
		}
		if info, err := os.Stat(joinRel(absRoot, rel)); err == nil && info.Mode().IsRegular() {
			seedSet[rel] = true
		}
	}
	seedFiles := structuralSortedKeys(seedSet)

	var diskIdx *model.Index
	if builder != nil {
		diskIdx, _ = builder.BuildPaths(context.Background(), absRoot, seedFiles)
	}
	if diskIdx == nil {
		diskIdx = &model.Index{Root: absRoot}
	}
	afterIdx, err := OverlayIndex(diskIdx, seedChanges)
	if err != nil || afterIdx == nil {
		afterIdx = diskIdx
	}
	summaryByPath := map[string]model.FileSummary{}
	if afterIdx != nil {
		for _, f := range afterIdx.Files {
			rel := cleanOverlayRel(f.Path)
			if rel == "" || rel == "." {
				continue
			}
			summaryByPath[rel] = f
		}
	}

	var b strings.Builder
	b.WriteString("[Canopy pre-hydrated context for declared resources — use these exact paths, line ranges, and signatures before calling read_file]\n")
	b.WriteString("\nTarget files & declarations:\n")
	for _, rel := range targetFiles {
		var content []byte
		exists := false
		if sc, ok := seedByRel[rel]; ok {
			exists = !sc.Deleted
			content = sc.After
		} else {
			data, err := os.ReadFile(joinRel(absRoot, rel))
			if err == nil && len(data) <= 1<<20 && bytes.IndexByte(data, 0) < 0 {
				exists = true
				content = data
			}
		}
		if !exists {
			fmt.Fprintf(&b, "- %s (new file — does not exist yet)\n", rel)
			continue
		}
		var lines []string
		if len(content) > 0 {
			lines = strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
		}
		summary := summaryByPath[rel]
		lang := summary.Language
		if lang == "" {
			lang = "text"
		}
		fmt.Fprintf(&b, "- %s (%s, %d lines)\n", rel, lang, len(lines))
		declKeys := declKeysByFile[rel]
		if len(declKeys) > 0 && len(summary.Symbols) > 0 {
			for _, dk := range declKeys {
				name := declSymbolName(dk)
				if name == "" {
					continue
				}
				for _, sym := range summary.Symbols {
					if !hydrateSymbolMatches(sym, name) {
						continue
					}
					fmt.Fprintf(&b, "  * %s %s [L%d-L%d] %s\n", sym.Kind, hydrateDisplayName(sym), sym.StartLine, sym.EndLine, sym.Signature)
					start := sym.StartLine - 1
					if start < 0 {
						start = 0
					}
					if start > len(lines) {
						start = len(lines)
					}
					end := sym.EndLine
					if end < start {
						end = start
					}
					if end > len(lines) {
						end = len(lines)
					}
					show := end - start
					truncated := false
					if show > opts.MaxDeclLines {
						show = opts.MaxDeclLines
						truncated = true
					}
					for i := 0; i < show; i++ {
						fmt.Fprintf(&b, "    L%d: %s\n", start+i+1, lines[start+i])
					}
					if truncated {
						b.WriteString("    ... [truncated declaration lines]\n")
					}
				}
			}
		} else if len(summary.Symbols) > 0 {
			shown := len(summary.Symbols)
			if shown > opts.MaxOutlineSymbols {
				shown = opts.MaxOutlineSymbols
			}
			for i := 0; i < shown; i++ {
				sym := summary.Symbols[i]
				fmt.Fprintf(&b, "  * %s %s [L%d-L%d] %s\n", sym.Kind, hydrateDisplayName(sym), sym.StartLine, sym.EndLine, sym.Signature)
			}
			if len(summary.Symbols) > opts.MaxOutlineSymbols {
				fmt.Fprintf(&b, "  ... [outline truncated: showing %d of %d symbols]\n", shown, len(summary.Symbols))
			}
		}
	}

	// Same-package sibling symbols.
	refSet := map[string]bool{}
	for _, rel := range targetFiles {
		if sum, ok := summaryByPath[rel]; ok {
			for _, ref := range sum.References {
				if ref.Name != "" {
					refSet[ref.Name] = true
				}
			}
		}
	}
	targetParentDirs := map[string]bool{}
	dirHasTestTarget := map[string]bool{}
	for _, rel := range targetFiles {
		dir := path.Dir(rel)
		targetParentDirs[dir] = true
		if strings.HasSuffix(rel, "_test.go") {
			dirHasTestTarget[dir] = true
		}
	}
	siblingFiles := make([]string, 0)
	for p := range summaryByPath {
		dir := path.Dir(p)
		if !targetParentDirs[dir] {
			continue
		}
		if targetSet[p] {
			continue
		}
		if strings.HasSuffix(p, "_test.go") && !dirHasTestTarget[dir] {
			continue
		}
		siblingFiles = append(siblingFiles, p)
	}
	slices.Sort(siblingFiles)

	type siblingSym struct {
		file string
		sym  model.Symbol
	}
	var siblingOrdered []siblingSym
	seenSibling := map[string]bool{}
	addSibling := func(file string, sym model.Symbol) {
		key := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d", file, sym.Kind, hydrateDisplayName(sym), sym.StartLine, sym.EndLine)
		if seenSibling[key] {
			return
		}
		seenSibling[key] = true
		siblingOrdered = append(siblingOrdered, siblingSym{file: file, sym: sym})
	}
	for _, sib := range siblingFiles {
		sum := summaryByPath[sib]
		for _, sym := range sum.Symbols {
			if refSet[sym.Name] {
				addSibling(sib, sym)
			}
		}
	}
	for _, sib := range siblingFiles {
		sum := summaryByPath[sib]
		for _, sym := range sum.Symbols {
			if isExportedOrTopLevel(sum.Language, sym.Name) {
				addSibling(sib, sym)
			}
		}
	}
	if len(siblingOrdered) > 0 {
		b.WriteString("\nSame-package sibling symbols:\n")
		shown := len(siblingOrdered)
		if shown > opts.MaxSiblingSymbols {
			shown = opts.MaxSiblingSymbols
		}
		for i := 0; i < shown; i++ {
			e := siblingOrdered[i]
			fmt.Fprintf(&b, "  * %s: %s %s [L%d-L%d] %s\n", e.file, e.sym.Kind, hydrateDisplayName(e.sym), e.sym.StartLine, e.sym.EndLine, e.sym.Signature)
		}
	}

	// Upstream staged changes.
	if len(seedChanges) > 0 && len(seedByRel) > 0 {
		b.WriteString("\nUpstream staged changes visible in overlay:\n")
		seedRels := make([]string, 0, len(seedByRel))
		for rel := range seedByRel {
			seedRels = append(seedRels, rel)
		}
		slices.Sort(seedRels)
		for _, rel := range seedRels {
			sc := seedByRel[rel]
			status := "modified"
			if sc.Deleted {
				status = "deleted"
			} else if !sc.BaseExists {
				status = "created"
			}
			fmt.Fprintf(&b, "- %s (%s)\n", rel, status)
			if sum, ok := summaryByPath[rel]; ok {
				shown := len(sum.Symbols)
				if shown > 15 {
					shown = 15
				}
				for i := 0; i < shown; i++ {
					sym := sum.Symbols[i]
					fmt.Fprintf(&b, "  * %s %s [L%d-L%d] %s\n", sym.Kind, hydrateDisplayName(sym), sym.StartLine, sym.EndLine, sym.Signature)
				}
			}
		}
	}

	out := b.String()
	if len(out) > opts.MaxBytes {
		limit := opts.MaxBytes - 36
		if limit < 0 {
			limit = 0
		}
		if limit > len(out) {
			limit = len(out)
		}
		cut := out[:limit]
		windowStart := len(cut) - 256
		if windowStart < 0 {
			windowStart = 0
		}
		if idx := strings.LastIndex(cut[windowStart:], "\n"); idx >= 0 {
			cut = cut[:windowStart+idx]
		}
		out = cut + "\n... [hydrated context truncated]"
	}
	return out, nil
}

func declSymbolName(declKey string) string {
	s := strings.TrimSpace(declKey)
	s = strings.TrimPrefix(s, "decl:")
	if idx := strings.Index(s, "::"); idx >= 0 {
		s = s[idx+2:]
	}
	if idx := strings.LastIndex(s, ":"); idx >= 0 && idx < len(s)-1 {
		suffix := s[idx+1:]
		allDigits := true
		for _, r := range suffix {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if allDigits && suffix != "" {
			s = s[:idx]
		}
	}
	return s
}

func hydrateDisplayName(sym model.Symbol) string {
	if sym.Receiver != "" {
		return strings.TrimPrefix(sym.Receiver, "*") + "." + sym.Name
	}
	return sym.Name
}

func isExportedOrTopLevel(language, name string) bool {
	if name == "" {
		return false
	}
	if strings.EqualFold(language, "go") {
		r, _ := utf8.DecodeRuneInString(name)
		return unicode.IsUpper(r)
	}
	return true
}

func hydrateSymbolMatches(sym model.Symbol, name string) bool {
	if sym.Name == name {
		return true
	}
	if sym.Receiver != "" {
		if sym.Receiver+"."+sym.Name == name {
			return true
		}
		if strings.TrimPrefix(sym.Receiver, "*")+"."+sym.Name == name {
			return true
		}
	}
	return false
}
