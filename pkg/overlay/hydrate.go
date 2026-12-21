package overlay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"m31labs.dev/canopy/pkg/impact"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/testmap"
)

type HydrateOptions struct {
	MaxBytes           int    // default 12288
	MaxDeclLines       int    // default 60
	MaxOutlineSymbols  int    // default 40
	MaxSiblingSymbols  int    // default 30
	IncludeImports     *bool  // default true
	IncludeCallers     *bool  // default true
	MaxImportedSymbols int    // default 30
	MaxImportedBodyLines int   // default 24
	MaxCallerEntries   int    // default 15
	TaskHint           string // optional task description used to prioritize referenced symbols
	OutlineOnly        bool   // when true, emit only target file outlines/declarations and skip sibling/import/caller scans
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
	if opts.MaxImportedSymbols <= 0 {
		opts.MaxImportedSymbols = 30
	}
	if opts.MaxImportedBodyLines <= 0 {
		opts.MaxImportedBodyLines = 24
	}
	if opts.MaxCallerEntries <= 0 {
		opts.MaxCallerEntries = 15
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
			if !entry.Type().IsRegular() {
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
		if err := ensureConfinedHostTarget(absRoot, joinRel(absRoot, rel)); err != nil {
			continue
		}
		if info, err := os.Stat(joinRel(absRoot, rel)); err == nil && info.Mode().IsRegular() {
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

	taskTokens := extractTaskSymbolTokens(opts.TaskHint)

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
			hostTarget := joinRel(absRoot, rel)
			if err := ensureConfinedHostTarget(absRoot, hostTarget); err == nil {
				data, err := os.ReadFile(hostTarget)
				if err == nil && len(data) <= 1<<20 && bytes.IndexByte(data, 0) < 0 {
					exists = true
					content = data
				}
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
			ordered := prioritizeSymbolsByTask(summary.Symbols, taskTokens)
			shown := len(ordered)
			if shown > opts.MaxOutlineSymbols {
				shown = opts.MaxOutlineSymbols
			}
			for i := 0; i < shown; i++ {
				sym := ordered[i]
				fmt.Fprintf(&b, "  * %s %s [L%d-L%d] %s\n", sym.Kind, hydrateDisplayName(sym), sym.StartLine, sym.EndLine, sym.Signature)
			}
			if len(ordered) > opts.MaxOutlineSymbols {
				fmt.Fprintf(&b, "  ... [outline truncated: showing %d of %d symbols]\n", shown, len(ordered))
			}
		}
	}

	if !opts.OutlineOnly {
		// Same-package sibling symbols.
		refSet := map[string]bool{}
		importedRefSet := map[string]bool{}
		for _, rel := range targetFiles {
			if sum, ok := summaryByPath[rel]; ok {
				for _, ref := range sum.References {
					if ref.Name != "" {
						refSet[ref.Name] = true
						importedRefSet[ref.Name] = true
						if dot := strings.LastIndexByte(ref.Name, '.'); dot >= 0 && dot+1 < len(ref.Name) {
							importedRefSet[ref.Name[dot+1:]] = true
						}
					}
				}
			}
			// Canopy References omits some qualified Go type references (params, var decls);
			// scan identifier tokens from the target file so referenced imported types hydrate.
			var targetSrc []byte
			if sc, ok := seedByRel[rel]; ok && !sc.Deleted {
				targetSrc = sc.After
			} else if targetHost := joinRel(absRoot, rel); ensureConfinedHostTarget(absRoot, targetHost) == nil {
				if info, serr := os.Stat(targetHost); serr == nil && info.Mode().IsRegular() && info.Size() <= 1<<20 {
					targetSrc, _ = os.ReadFile(targetHost)
				}
			}
			for i := 0; i < len(targetSrc); {
				c := targetSrc[i]
				if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' {
					j := i + 1
					for j < len(targetSrc) && ((targetSrc[j] >= 'A' && targetSrc[j] <= 'Z') || (targetSrc[j] >= 'a' && targetSrc[j] <= 'z') || (targetSrc[j] >= '0' && targetSrc[j] <= '9') || targetSrc[j] == '_') {
						j++
					}
					if j-i >= 2 {
						importedRefSet[string(targetSrc[i:j])] = true
					}
					i = j
					continue
				}
				i++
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

		seenSibling := make(map[string]bool)
		writeSiblings := func(match func(string, model.Symbol) bool) {
			for _, file := range siblingFiles {
				sum := summaryByPath[file]
				for _, sym := range sum.Symbols {
					if !match(sum.Language, sym) {
						continue
					}
					name := hydrateDisplayName(sym)
					key := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d", file, sym.Kind, name, sym.StartLine, sym.EndLine)
					if seenSibling[key] {
						continue
					}
					if len(seenSibling) == 0 {
						b.WriteString("\nSame-package sibling symbols:\n")
					}
					seenSibling[key] = true
					fmt.Fprintf(&b, "  * %s: %s %s [L%d-L%d] %s\n", file, sym.Kind, name, sym.StartLine, sym.EndLine, sym.Signature)
					if len(seenSibling) == opts.MaxSiblingSymbols {
						return
					}
				}
			}
		}
		if len(taskTokens) != 0 {
			writeSiblings(func(_ string, sym model.Symbol) bool { return symbolMatchesTaskTokens(sym, taskTokens) })
		}
		if len(refSet) != 0 && len(seenSibling) < opts.MaxSiblingSymbols {
			writeSiblings(func(_ string, sym model.Symbol) bool { return refSet[sym.Name] })
		}
		if len(seenSibling) < opts.MaxSiblingSymbols {
			writeSiblings(func(language string, sym model.Symbol) bool { return isExportedOrTopLevel(language, sym.Name) })
		}

		// Cross-package local Go imports.
		includeImports := opts.IncludeImports == nil || *opts.IncludeImports
		if includeImports && builder != nil {
			if modRoot, modulePath := modulePathForDir(absRoot); modulePath != "" {
				importDirSet := map[string]bool{}
				for _, rel := range targetFiles {
					sum, ok := summaryByPath[rel]
					if !ok {
						continue
					}
					for _, imp := range sum.Imports {
						pkgRel, ok := resolveLocalGoImportDir(absRoot, modRoot, modulePath, imp)
						if !ok || targetParentDirs[pkgRel] {
							continue
						}
						importDirSet[pkgRel] = true
					}
				}
				if len(importDirSet) > 0 {
					importDirs := structuralSortedKeys(importDirSet)
					importFileSet := map[string]bool{}
					for _, pkgRel := range importDirs {
						dirPath := joinRel(absRoot, pkgRel)
						if pkgRel == "." {
							dirPath = absRoot
						}
						entries, rerr := os.ReadDir(dirPath)
						if rerr != nil {
							continue
						}
						added := 0
						for _, entry := range entries {
							if added >= 30 {
								break
							}
							if !entry.Type().IsRegular() {
								continue
							}
							name := entry.Name()
							if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
								continue
							}
							rel := cleanOverlayRel(path.Join(pkgRel, name))
							if rel == "" || rel == "." || shouldIgnoreRel(rel) {
								continue
							}
							if p, ok := builder.ParserForPath(rel); !ok || p == nil {
								continue
							}
							importFileSet[rel] = true
							added++
						}
					}
					for seedRel := range seedByRel {
						seedDir := path.Dir(seedRel)
						if importDirSet[seedDir] && strings.HasSuffix(seedRel, ".go") && !strings.HasSuffix(seedRel, "_test.go") {
							importFileSet[seedRel] = true
						}
					}
					importFiles := structuralSortedKeys(importFileSet)
					if len(importFiles) > 0 {
						impDiskIdx, _ := cachedBuildPaths(context.Background(), builder, absRoot, importFiles)
						if impDiskIdx == nil {
							impDiskIdx = &model.Index{Root: absRoot}
						}
						impIdx, oerr := OverlayIndex(impDiskIdx, seedChanges)
						if oerr != nil || impIdx == nil {
							impIdx = impDiskIdx
						}
						impSumByPath := map[string]model.FileSummary{}
						for _, f := range impIdx.Files {
							r := cleanOverlayRel(f.Path)
							if importFileSet[r] {
								impSumByPath[r] = f
							}
						}
						type impSym struct {
							pkgDir string
							file   string
							sym    model.Symbol
						}
						var impOrdered []impSym
						seenImp := map[string]bool{}
						addImp := func(file string, sym model.Symbol) {
							if !isExportedOrTopLevel("go", sym.Name) {
								return
							}
							key := fmt.Sprintf("%s\x00%s\x00%s\x00%d", file, sym.Kind, hydrateDisplayName(sym), sym.StartLine)
							if seenImp[key] {
								return
							}
							seenImp[key] = true
							impOrdered = append(impOrdered, impSym{pkgDir: path.Dir(file), file: file, sym: sym})
						}
						for _, f := range importFiles {
							sum := impSumByPath[f]
							for _, sym := range sum.Symbols {
								if refSet[sym.Name] {
									addImp(f, sym)
								}
							}
						}
						for _, f := range importFiles {
							sum := impSumByPath[f]
							for _, sym := range sum.Symbols {
								addImp(f, sym)
							}
						}
						if len(impOrdered) > 0 {
							b.WriteString("\nImported local signatures:\n")
							shown := len(impOrdered)
							if shown > opts.MaxImportedSymbols {
								shown = opts.MaxImportedSymbols
							}
							bodyLinesEmitted := 0
							for i := 0; i < shown; i++ {
								e := impOrdered[i]
								fmt.Fprintf(&b, "  * %s (%s): %s %s [L%d-L%d] %s\n", e.pkgDir, e.file, e.sym.Kind, hydrateDisplayName(e.sym), e.sym.StartLine, e.sym.EndLine, e.sym.Signature)
								kind := strings.ToLower(e.sym.Kind)
								if !importedRefSet[e.sym.Name] || (kind != "struct" && kind != "interface" && kind != "type" && kind != "type_definition") || e.sym.StartLine <= 0 || e.sym.EndLine < e.sym.StartLine || bodyLinesEmitted >= 120 {
									continue
								}
								hostTarget := joinRel(absRoot, e.file)
								if err := ensureConfinedHostTarget(absRoot, hostTarget); err != nil {
									continue
								}
								info, err := os.Stat(hostTarget)
								if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
									continue
								}
								data, err := os.ReadFile(hostTarget)
								if err != nil || len(data) > 1<<20 || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
									continue
								}
								lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
								start := e.sym.StartLine - 1
								end := e.sym.EndLine
								if start >= len(lines) {
									continue
								}
								if end > len(lines) {
								end = len(lines)
								}
								body := lines[start:end]
								limit := opts.MaxImportedBodyLines
								if remaining := 120 - bodyLinesEmitted; limit > remaining {
									limit = remaining
								}
								shownBody := len(body)
								if shownBody > limit {
									shownBody = limit
								}
								for _, line := range body[:shownBody] {
									b.WriteString("    " + line + "\n")
								}
								bodyLinesEmitted += shownBody
								if len(body) > opts.MaxImportedBodyLines && bodyLinesEmitted < 120 {
									b.WriteString("    // ...\n")
									bodyLinesEmitted++
								}
							}
						}
					}
				}
			}
		}

		// Callers / impacted files for explicit declaration keys.
		includeCallers := opts.IncludeCallers == nil || *opts.IncludeCallers
		if includeCallers && len(declKeysByFile) > 0 && builder != nil {
			declNameSet := map[string]bool{}
			for _, keys := range declKeysByFile {
				for _, dk := range keys {
					if name := declSymbolName(dk); name != "" {
						declNameSet[name] = true
					}
				}
			}
			declNames := structuralSortedKeys(declNameSet)
			if len(declNames) > 0 {
				wideSet := map[string]bool{}
				for _, wf := range structuralCollectWideFiles(absRoot) {
					wideSet[wf] = true
				}
				for _, rel := range seedFiles {
					wideSet[rel] = true
				}
				wideFiles := structuralSortedKeys(wideSet)
				wideDiskIdx, _ := cachedBuildPaths(context.Background(), builder, absRoot, wideFiles)
				if wideDiskIdx == nil {
					wideDiskIdx = &model.Index{Root: absRoot}
				}
				wideAfter, oerr := OverlayIndex(wideDiskIdx, seedChanges)
				if oerr != nil || wideAfter == nil {
					wideAfter = wideDiskIdx
				}
				if res, ierr := impact.Analyze(wideAfter, impact.Options{Changed: declNames, MaxDepth: 2}); ierr == nil && res != nil && len(res.Affected) > 0 {
					var callers []impact.AffectedSymbol
					seenCallers := map[string]bool{}
					for _, a := range res.Affected {
						rel := cleanOverlayRel(a.File)
						if rel == "" || rel == "." {
							continue
						}
						if targetSet[rel] && declNameSet[a.Name] {
							continue
						}
						key := fmt.Sprintf("%s\x00%s\x00%d", rel, a.Name, a.StartLine)
						if seenCallers[key] {
							continue
						}
						seenCallers[key] = true
						a.File = rel
						callers = append(callers, a)
					}
					slices.SortFunc(callers, func(x, y impact.AffectedSymbol) int {
						if c := strings.Compare(x.File, y.File); c != 0 {
							return c
						}
						return x.StartLine - y.StartLine
					})
					if len(callers) > 0 {
						b.WriteString("\nCallers / impacted files:\n")
						shown := len(callers)
						if shown > opts.MaxCallerEntries {
							shown = opts.MaxCallerEntries
						}
						for i := 0; i < shown; i++ {
							c := callers[i]
							fmt.Fprintf(&b, "  * %s: %s %s [L%d-L%d]\n", c.File, c.Kind, c.Name, c.StartLine, c.EndLine)
						}
					}
				}
			}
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

func addClaimedSymbolVariants(dst map[string]bool, sym string) {
	if dst == nil || sym == "" {
		return
	}
	dst[sym] = true
	if dot := strings.LastIndex(sym, "."); dot >= 0 && dot < len(sym)-1 {
		dst[sym[dot+1:]] = true
		recv := strings.TrimSpace(sym[:dot])
		if sp := strings.LastIndex(recv, " "); sp >= 0 {
			recv = strings.TrimSpace(recv[sp+1:])
		}
		recv = strings.Trim(recv, "()* ")
		if recv != "" {
			dst[recv+"."+sym[dot+1:]] = true
		}
	}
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

// SuggestVerificationCommand derives a bounded Go verification command for
// the given workspace-relative resources and optional staged changes using
// Canopy's testmap when specific tests can be mapped.
func SuggestVerificationCommand(workDir string, resources []string, seedChanges []FileChange) string {
	if strings.TrimSpace(workDir) == "" {
		return ""
	}
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return ""
	}
	goFileSet := map[string]bool{}
	rsFileSet := map[string]bool{}
	pyFileSet := map[string]bool{}
	tsFileSet := map[string]bool{}
	claimedSymbolsByFile := map[string]map[string]bool{}
	collect := func(raw string) {
		rel := cleanOverlayRel(stripDeclSuffix(raw))
		if idx := strings.Index(raw, "::decl:"); idx >= 0 {
			if sym := declSymbolName(raw[idx+2:]); sym != "" && ValidateRelPath(rel) == nil {
				if claimedSymbolsByFile[rel] == nil {
					claimedSymbolsByFile[rel] = map[string]bool{}
				}
				addClaimedSymbolVariants(claimedSymbolsByFile[rel], sym)
			}
		}
		if rel == "" || rel == "." || ValidateRelPath(rel) != nil {
			return
		}
		switch path.Ext(rel) {
		case ".go":
			goFileSet[rel] = true
		case ".rs":
			rsFileSet[rel] = true
		case ".py":
			pyFileSet[rel] = true
		case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
			tsFileSet[rel] = true
		}
	}
	for _, r := range resources {
		collect(r)
	}
	for _, ch := range seedChanges {
		collect(ch.RelPath)
	}
	combineCommands := func(goCommand string) string {
		commands := []string{goCommand}
		if len(rsFileSet) > 0 {
			commands = append(commands, suggestRustVerificationCommand(absRoot, structuralSortedKeys(rsFileSet), claimedSymbolsByFile))
		}
		if len(pyFileSet) > 0 {
			commands = append(commands, suggestPythonVerificationCommand(absRoot, structuralSortedKeys(pyFileSet), seedChanges, claimedSymbolsByFile))
		}
		if len(tsFileSet) > 0 {
			commands = append(commands, suggestNodeVerificationCommand(absRoot, structuralSortedKeys(tsFileSet), seedChanges))
		}
		nonEmpty := commands[:0]
		for _, command := range commands {
			if command != "" {
				nonEmpty = append(nonEmpty, command)
			}
		}
		return strings.Join(nonEmpty, " && ")
	}
	if len(goFileSet) == 0 {
		return combineCommands("")
	}

	goFiles := structuralSortedKeys(goFileSet)
	modRoot, _ := modulePathForDir(absRoot)
	pkgBase := modRoot
	if pkgBase == "" {
		pkgBase = absRoot
	}

	pkgSet := map[string]bool{}
	parentDirs := map[string]bool{}
	for _, rel := range goFiles {
		dirRel := path.Dir(rel)
		parentDirs[dirRel] = true
		absFile := joinRel(absRoot, rel)
		relToMod, rerr := filepath.Rel(pkgBase, filepath.Dir(absFile))
		if rerr != nil {
			continue
		}
		relToMod = filepath.ToSlash(relToMod)
		if relToMod == ".." || strings.HasPrefix(relToMod, "../") {
			continue
		}
		if relToMod == "." || relToMod == "" {
			pkgSet["."] = true
		} else {
			pkgSet["./"+relToMod] = true
		}
	}
	pkgs := structuralSortedKeys(pkgSet)
	if len(pkgs) == 0 {
		return combineCommands("")
	}

	builder := sharedIndexBuilder()
	if builder != nil {
		seedSet := map[string]bool{}
		for _, r := range goFiles {
			seedSet[r] = true
		}
		for dirRel := range parentDirs {
			dirPath := joinRel(absRoot, dirRel)
			if dirRel == "." {
				dirPath = absRoot
			}
			entries, rerr := os.ReadDir(dirPath)
			if rerr != nil {
				continue
			}
			for _, entry := range entries {
				if !entry.Type().IsRegular() {
					continue
				}
				name := entry.Name()
				if !strings.HasSuffix(name, ".go") {
					continue
				}
				rel := cleanOverlayRel(path.Join(dirRel, name))
				if rel != "" && rel != "." && !shouldIgnoreRel(rel) {
					seedSet[rel] = true
				}
			}
		}
		seedFiles := structuralSortedKeys(seedSet)
		if diskIdx, berr := cachedBuildPaths(context.Background(), builder, absRoot, seedFiles); berr == nil && diskIdx != nil {
			afterIdx, oerr := OverlayIndex(diskIdx, seedChanges)
			if oerr != nil || afterIdx == nil {
				afterIdx = diskIdx
			}
			if report, merr := testmap.Map(afterIdx, testmap.Options{MaxDepth: 3}); merr == nil && report != nil {
				testSet := map[string]bool{}
				if len(claimedSymbolsByFile) > 0 {
					for _, m := range report.Mappings {
						mFile := cleanOverlayRel(m.File)
						claimed := claimedSymbolsByFile[mFile]
						if !goFileSet[mFile] || len(claimed) == 0 || !claimed[m.Symbol] {
							continue
						}
						for _, tref := range m.Tests {
							if strings.HasPrefix(tref.Name, "Test") {
								testSet[tref.Name] = true
							}
						}
					}
					for _, f := range afterIdx.Files {
						rel := cleanOverlayRel(f.Path)
						claimed := claimedSymbolsByFile[rel]
						if len(claimed) == 0 || !strings.HasSuffix(rel, "_test.go") {
							continue
						}
						for _, sym := range f.Symbols {
							if strings.HasPrefix(sym.Name, "Test") && claimed[sym.Name] {
								testSet[sym.Name] = true
							}
						}
					}
				}
				if len(testSet) == 0 {
					for _, m := range report.Mappings {
						mFile := cleanOverlayRel(m.File)
						if !goFileSet[mFile] {
							continue
						}
						for _, tref := range m.Tests {
							if strings.HasPrefix(tref.Name, "Test") {
								testSet[tref.Name] = true
							}
						}
					}
					for _, f := range afterIdx.Files {
						rel := cleanOverlayRel(f.Path)
						if !goFileSet[rel] || !strings.HasSuffix(rel, "_test.go") {
							continue
						}
						for _, sym := range f.Symbols {
							if strings.HasPrefix(sym.Name, "Test") {
								testSet[sym.Name] = true
							}
						}
					}
				}
				tests := structuralSortedKeys(testSet)
				if len(tests) > 0 && len(tests) <= 24 {
					escaped := make([]string, len(tests))
					for i, name := range tests {
						escaped[i] = regexp.QuoteMeta(name)
					}
					return combineCommands("go test " + strings.Join(pkgs, " ") + " -run '^(" + strings.Join(escaped, "|") + ")$'")
				}
			}
		}
	}
	return combineCommands("go test " + strings.Join(pkgs, " "))
}

func findNearestManifestUpToRoot(absRoot, startDir, filename string) string {
	rootClean := filepath.Clean(absRoot)
	dir := filepath.Clean(startDir)
	for {
		candidate := filepath.Join(dir, filename)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return dir
		}
		if dir == rootClean {
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir || (parent != rootClean && !strings.HasPrefix(parent, rootClean+string(filepath.Separator))) {
			return ""
		}
		dir = parent
	}
}

func parseCargoPackageName(cargoToml []byte) string {
	inPkg := false
	for _, rawLine := range strings.Split(string(cargoToml), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inPkg = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "["), "]")) == "package"
			continue
		}
		if !inPkg {
			continue
		}
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		if strings.TrimSpace(line[:eq]) != "name" {
			continue
		}
		val := strings.TrimSpace(line[eq+1:])
		val = strings.Trim(val, `"'`)
		if val != "" {
			return val
		}
	}
	return ""
}

func isSafeVerifyToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isValid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == ':'
		if !isValid {
			return false
		}
	}
	return true
}

func suggestRustVerificationCommand(absRoot string, rsFiles []string, claimedSymbolsByFile map[string]map[string]bool) string {
	crateDirs := map[string]bool{}
	crateNames := map[string]bool{}
	integrationTests := map[string]bool{}
	allIntegrationTests := len(rsFiles) > 0

	for _, rel := range rsFiles {
		crateDir := findNearestManifestUpToRoot(absRoot, filepath.Dir(joinRel(absRoot, rel)), "Cargo.toml")
		if crateDir == "" {
			allIntegrationTests = false
			continue
		}
		crateDirs[crateDir] = true
		if data, err := os.ReadFile(filepath.Join(crateDir, "Cargo.toml")); err == nil {
			if name := parseCargoPackageName(data); name != "" && isSafeVerifyToken(name) {
				crateNames[name] = true
			}
		}
		if strings.HasPrefix(rel, "tests/") || strings.Contains(rel, "/tests/") {
			stem := strings.TrimSuffix(path.Base(rel), ".rs")
			if isSafeVerifyToken(stem) {
				integrationTests[stem] = true
				continue
			}
		}
		allIntegrationTests = false
	}
	if len(crateDirs) == 0 {
		return ""
	}

	parts := []string{"cargo", "test"}
	for _, name := range structuralSortedKeys(crateNames) {
		parts = append(parts, "-p", name)
	}
	if len(crateDirs) == 1 {
		if allIntegrationTests && len(integrationTests) > 0 && len(integrationTests) <= 4 {
			for _, stem := range structuralSortedKeys(integrationTests) {
				parts = append(parts, "--test", stem)
			}
		} else {
			testSyms := map[string]bool{}
			for _, rel := range rsFiles {
				for sym := range claimedSymbolsByFile[rel] {
					if idx := strings.LastIndex(sym, "::"); idx >= 0 {
						sym = sym[idx+2:]
					}
					if strings.HasPrefix(sym, "test_") && isSafeVerifyToken(sym) {
						testSyms[sym] = true
					}
				}
			}
			syms := structuralSortedKeys(testSyms)
			if len(syms) == 1 {
				parts = append(parts, syms[0])
			}
		}
	}
	return strings.Join(parts, " ")
}

func isPythonTestRel(rel string) bool {
	base := path.Base(rel)
	return (strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py")) ||
		strings.HasSuffix(base, "_test.py")
}

func suggestPythonVerificationCommand(absRoot string, pyFiles []string, seedChanges []FileChange, claimedSymbolsByFile map[string]map[string]bool) string {
	projRoot := ""
	hasMarker := false
	for _, rel := range pyFiles {
		startDir := filepath.Dir(joinRel(absRoot, rel))
		for _, name := range []string{"uv.lock", "pyproject.toml", "pytest.ini", "setup.cfg", "setup.py"} {
			if d := findNearestManifestUpToRoot(absRoot, startDir, name); d != "" {
				hasMarker = true
				if projRoot == "" || len(d) > len(projRoot) {
					projRoot = d
				}
			}
		}
	}
	if projRoot == "" {
		projRoot = absRoot
	}
	hasTestsDir := false
	if info, err := os.Stat(filepath.Join(absRoot, "tests")); err == nil && info.IsDir() {
		hasTestsDir = true
	}
	anyDirectTest := false
	for _, rel := range pyFiles {
		if isPythonTestRel(rel) {
			anyDirectTest = true
			break
		}
	}
	if !hasMarker && !hasTestsDir && !anyDirectTest {
		return ""
	}

	runner := "pytest"
	useUV := false
	for _, dir := range []string{projRoot, absRoot} {
		if info, err := os.Stat(filepath.Join(dir, "uv.lock")); err == nil && !info.IsDir() {
			useUV = true
			break
		}
		if data, err := os.ReadFile(filepath.Join(dir, "pyproject.toml")); err == nil && strings.Contains(string(data), "[tool.uv]") {
			useUV = true
			break
		}
	}
	if useUV {
		runner = "uv run pytest"
	} else {
		for _, dir := range []string{projRoot, absRoot} {
			venvPytest := filepath.Join(dir, ".venv", "bin", "pytest")
			if info, err := os.Stat(venvPytest); err == nil && !info.IsDir() {
				if relVenv, err := filepath.Rel(absRoot, venvPytest); err == nil {
					runner = filepath.ToSlash(relVenv)
					break
				}
			}
		}
	}

	seedPyTests := map[string]bool{}
	for _, ch := range seedChanges {
		cRel := cleanOverlayRel(stripDeclSuffix(ch.RelPath))
		if isPythonTestRel(cRel) {
			seedPyTests[cRel] = true
		}
	}

	testFileSet := map[string]bool{}
	for _, rel := range pyFiles {
		if isPythonTestRel(rel) {
			testFileSet[rel] = true
			continue
		}
		stem := strings.TrimSuffix(path.Base(rel), ".py")
		dirRel := path.Dir(rel)
		candidates := []string{
			cleanOverlayRel(path.Join(dirRel, "test_"+stem+".py")),
			cleanOverlayRel(path.Join(dirRel, stem+"_test.py")),
			cleanOverlayRel(path.Join("tests", "test_"+stem+".py")),
			cleanOverlayRel(path.Join("tests", dirRel, "test_"+stem+".py")),
		}
		for _, cand := range candidates {
			if seedPyTests[cand] {
				testFileSet[cand] = true
				continue
			}
			if info, err := os.Stat(joinRel(absRoot, cand)); err == nil && !info.IsDir() {
				testFileSet[cand] = true
			}
		}
	}

	testFiles := structuralSortedKeys(testFileSet)
	if len(testFiles) == 1 {
		target := testFiles[0]
		symSet := map[string]bool{}
		for _, rel := range pyFiles {
			for sym := range claimedSymbolsByFile[rel] {
				if strings.HasPrefix(sym, "test_") && isSafeVerifyToken(sym) {
					symSet[sym] = true
				}
			}
		}
		if syms := structuralSortedKeys(symSet); len(syms) > 0 && len(syms) <= 8 {
			return fmt.Sprintf("%s %s -k '%s'", runner, target, strings.Join(syms, " or "))
		}
		return runner + " " + target
	}
	if len(testFiles) > 1 && len(testFiles) <= 12 {
		return runner + " " + strings.Join(testFiles, " ")
	}
	return runner
}

func isJSTestRel(rel string) bool {
	lower := strings.ToLower(rel)
	for _, marker := range []string{".test.", ".spec."} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func nodePackageRunnerForDir(dir string) (pm, execPrefix string) {
	hasFile := func(name string) bool {
		info, err := os.Stat(filepath.Join(dir, name))
		return err == nil && !info.IsDir()
	}
	switch {
	case hasFile("bun.lock") || hasFile("bun.lockb"):
		return "bun", "bunx"
	case hasFile("pnpm-lock.yaml"):
		return "pnpm", "pnpm exec"
	case hasFile("yarn.lock"):
		return "yarn", "yarn"
	default:
		return "npm", "npx"
	}
}

func suggestNodeVerificationCommand(absRoot string, tsFiles []string, seedChanges []FileChange) string {
	pkgDir := ""
	tsconfigDir := ""
	for _, rel := range tsFiles {
		startDir := filepath.Dir(joinRel(absRoot, rel))
		if d := findNearestManifestUpToRoot(absRoot, startDir, "package.json"); d != "" && (pkgDir == "" || len(d) > len(pkgDir)) {
			pkgDir = d
		}
		if d := findNearestManifestUpToRoot(absRoot, startDir, "tsconfig.json"); d != "" && (tsconfigDir == "" || len(d) > len(tsconfigDir)) {
			tsconfigDir = d
		}
	}
	if pkgDir == "" && tsconfigDir == "" {
		return ""
	}

	var parsedPkg struct {
		Scripts         map[string]string `json:"scripts"`
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if pkgDir != "" {
		if data, err := os.ReadFile(filepath.Join(pkgDir, "package.json")); err == nil {
			_ = json.Unmarshal(data, &parsedPkg)
		}
	}
	runnerDir := pkgDir
	if runnerDir == "" {
		runnerDir = tsconfigDir
	}
	pm, execPrefix := nodePackageRunnerForDir(runnerDir)
	hasDep := func(name string) bool {
		return parsedPkg.Dependencies[name] != "" || parsedPkg.DevDependencies[name] != ""
	}
	testScript := strings.TrimSpace(parsedPkg.Scripts["test"])

	seedTests := map[string]bool{}
	for _, ch := range seedChanges {
		cRel := cleanOverlayRel(stripDeclSuffix(ch.RelPath))
		if isJSTestRel(cRel) {
			seedTests[cRel] = true
		}
	}

	testFileSet := map[string]bool{}
	testExts := []string{".ts", ".tsx", ".js", ".jsx", ".mts", ".mjs"}
	for _, rel := range tsFiles {
		if isJSTestRel(rel) {
			testFileSet[rel] = true
			continue
		}
		ext := path.Ext(rel)
		stem := strings.TrimSuffix(path.Base(rel), ext)
		dirRel := path.Dir(rel)
		for _, te := range testExts {
			candidates := []string{
				cleanOverlayRel(path.Join(dirRel, stem+".test"+te)),
				cleanOverlayRel(path.Join(dirRel, stem+".spec"+te)),
				cleanOverlayRel(path.Join(dirRel, "__tests__", stem+".test"+te)),
				cleanOverlayRel(path.Join(dirRel, "__tests__", stem+".spec"+te)),
			}
			for _, cand := range candidates {
				if seedTests[cand] {
					testFileSet[cand] = true
					continue
				}
				if info, err := os.Stat(joinRel(absRoot, cand)); err == nil && !info.IsDir() {
					testFileSet[cand] = true
				}
			}
		}
	}
	testFiles := structuralSortedKeys(testFileSet)

	switch {
	case hasDep("vitest") || strings.Contains(testScript, "vitest"):
		if len(testFiles) > 0 && len(testFiles) <= 12 {
			return execPrefix + " vitest run " + strings.Join(testFiles, " ")
		}
		if testScript != "" {
			return pm + " test"
		}
		return execPrefix + " vitest run"
	case hasDep("jest") || strings.Contains(testScript, "jest"):
		if len(testFiles) > 0 && len(testFiles) <= 12 {
			return execPrefix + " jest " + strings.Join(testFiles, " ")
		}
		if testScript != "" {
			return pm + " test"
		}
		return execPrefix + " jest"
	case pm == "bun" && (strings.Contains(testScript, "bun test") || len(testFiles) > 0):
		if len(testFiles) > 0 && len(testFiles) <= 12 {
			return "bun test " + strings.Join(testFiles, " ")
		}
		return "bun test"
	case strings.Contains(testScript, "node --test"):
		if len(testFiles) > 0 && len(testFiles) <= 12 {
			return "node --test " + strings.Join(testFiles, " ")
		}
		return "node --test"
	case testScript != "" && !strings.Contains(strings.ToLower(testScript), "no test specified"):
		return pm + " test"
	case tsconfigDir != "" && (hasDep("typescript") || pkgDir == ""):
		return execPrefix + " tsc --noEmit"
	default:
		if tsconfigDir != "" {
			return execPrefix + " tsc --noEmit"
		}
		return ""
	}
}

func modulePathForDir(absRoot string) (modRoot string, modulePath string) {
	dir := filepath.Clean(absRoot)
	for {
		goModPath := filepath.Join(dir, "go.mod")
		data, err := os.ReadFile(goModPath)
		if err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				line = strings.TrimSpace(line)
				if !strings.HasPrefix(line, "module") {
					continue
				}
				rest := strings.TrimSpace(strings.TrimPrefix(line, "module"))
				if rest == "" {
					continue
				}
				if idx := strings.Index(rest, "//"); idx >= 0 {
					rest = strings.TrimSpace(rest[:idx])
				}
				fields := strings.Fields(rest)
				if len(fields) > 0 {
					modName := strings.Trim(fields[0], "\"`")
					if modName != "" {
						return dir, modName
					}
				}
			}
			return dir, ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ""
		}
		dir = parent
	}
}

func resolveLocalGoImportDir(absRoot, modRoot, modulePath, rawImport string) (string, bool) {
	imp := strings.Trim(strings.TrimSpace(rawImport), "\"`'")
	if imp == "" || modulePath == "" || modRoot == "" {
		return "", false
	}
	var sub string
	if imp == modulePath {
		sub = ""
	} else if strings.HasPrefix(imp, modulePath+"/") {
		sub = strings.TrimPrefix(imp, modulePath+"/")
	} else {
		return "", false
	}
	importDirAbs := modRoot
	if sub != "" {
		importDirAbs = filepath.Join(modRoot, filepath.FromSlash(sub))
	}
	relToRoot, err := filepath.Rel(absRoot, importDirAbs)
	if err != nil {
		return "", false
	}
	relToRoot = cleanOverlayRel(relToRoot)
	if relToRoot == ".." || strings.HasPrefix(relToRoot, "../") {
		return "", false
	}
	return relToRoot, true
}

var taskTokenStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true, "into": true,
	"this": true, "that": true, "when": true, "where": true, "only": true, "before": true,
	"after": true, "file": true, "files": true, "line": true, "lines": true, "func": true,
	"type": true, "var": true, "const": true, "return": true, "err": true, "nil": true,
	"true": true, "false": true, "test": true, "update": true, "edit": true, "add": true,
	"fix": true, "make": true, "check": true, "run": true, "string": true, "bool": true,
}

func extractTaskSymbolTokens(task string) map[string]bool {
	if strings.TrimSpace(task) == "" {
		return nil
	}
	tokens := make(map[string]bool)
	var cur strings.Builder
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		tok := cur.String()
		cur.Reset()
		if len(tok) < 3 {
			return
		}
		lower := strings.ToLower(tok)
		if taskTokenStopWords[lower] {
			return
		}
		tokens[tok] = true
		tokens[lower] = true
	}
	for i := 0; i < len(task); i++ {
		c := task[i]
		isIdent := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
		if isIdent && (cur.Len() > 0 || c < '0' || c > '9') {
			cur.WriteByte(c)
		} else {
			flush()
		}
	}
	flush()
	if len(tokens) == 0 {
		return nil
	}
	return tokens
}

func symbolMatchesTaskTokens(sym model.Symbol, tokens map[string]bool) bool {
	if len(tokens) == 0 {
		return false
	}
	if tokens[sym.Name] || tokens[strings.ToLower(sym.Name)] {
		return true
	}
	if sym.Receiver != "" {
		recvType := strings.TrimPrefix(sym.Receiver, "*")
		if idx := strings.LastIndex(recvType, " "); idx >= 0 {
			recvType = recvType[idx+1:]
		}
		recvType = strings.TrimPrefix(recvType, "*")
		if tokens[recvType] || tokens[strings.ToLower(recvType)] {
			return true
		}
		qualified := recvType + "." + sym.Name
		if tokens[qualified] || tokens[strings.ToLower(qualified)] {
			return true
		}
	}
	return false
}

func prioritizeSymbolsByTask(symbols []model.Symbol, tokens map[string]bool) []model.Symbol {
	if len(tokens) == 0 || len(symbols) <= 1 {
		return symbols
	}
	matched := make([]model.Symbol, 0, len(symbols))
	rest := make([]model.Symbol, 0, len(symbols))
	for _, sym := range symbols {
		if symbolMatchesTaskTokens(sym, tokens) {
			matched = append(matched, sym)
		} else {
			rest = append(rest, sym)
		}
	}
	if len(matched) == 0 || len(rest) == 0 {
		return symbols
	}
	return append(matched, rest...)
}
