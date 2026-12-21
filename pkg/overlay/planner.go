package overlay

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"m31labs.dev/canopy/pkg/model"
)

type CalibrationHint struct {
	RecommendedMaxLOC       int     `json:"recommended_max_loc,omitempty"`
	RecommendedMaxToolCalls int     `json:"recommended_max_tool_calls,omitempty"`
	PassRate                float64 `json:"pass_rate,omitempty"`
	SampleCount             int     `json:"sample_count,omitempty"`
	RecommendTournament     bool    `json:"recommend_tournament,omitempty"`
	FallbackModel           string  `json:"fallback_model,omitempty"`
}

type PlanOptions struct {
	Model                  string
	Effort                 string
	Profile                string
	Isolation              string
	MaxConcurrency         int
	MaxFilesPerWorker      int
	MaxEntitiesPerWorker   int
	AutoVerify             bool
	Calibration            *CalibrationHint
	PromoteIncremental     bool
	VerifyTimeoutSeconds   float64
}

type planCompUnit struct {
	dirs  []string
	files []string
}

type planTopology struct {
	absRoot   string
	opts      PlanOptions
	sumByPath map[string]model.FileSummary
	units     []planCompUnit
	compDeps  []map[int]bool
	unitWaves [][]int
}

type PlannedWorker struct {
	ID                  string   `json:"id"`
	DependsOn           []string `json:"depends_on,omitempty"`
	Resources           []string `json:"resources"`
	InitialTask         string   `json:"initial_task"`
	VerificationCommand string   `json:"verification_command,omitempty"`
	Hydrate             bool     `json:"hydrate"`
	MaxToolCalls        int      `json:"max_tool_calls,omitempty"`
	Strategy            string   `json:"strategy,omitempty"`
	TournamentN         int      `json:"tournament_n,omitempty"`
}

type SwarmPlan struct {
	Action               string          `json:"action"`
	Model                string          `json:"model,omitempty"`
	Effort               string          `json:"effort,omitempty"`
	Profile              string          `json:"profile,omitempty"`
	Isolation            string          `json:"isolation,omitempty"`
	ExecutionMode        string          `json:"execution_mode,omitempty"`
	VerifyMode           string          `json:"verify_mode,omitempty"`
	MaxConcurrency       int             `json:"max_concurrency,omitempty"`
	MinConcurrency       int             `json:"min_concurrency,omitempty"`
	MaxVerifyConcurrency int             `json:"max_verify_concurrency,omitempty"`
	Elastic              bool            `json:"elastic,omitempty"`
	MinFreeMemMB         int             `json:"min_free_mem_mb,omitempty"`
	PromoteIncremental   bool            `json:"promote_incremental,omitempty"`
	VerifyTimeoutSeconds float64         `json:"verify_timeout_seconds,omitempty"`
	Overlay              bool            `json:"overlay"`
	Hydrate              bool            `json:"hydrate"`
	Workers              []PlannedWorker `json:"workers"`
	Waves                [][]string      `json:"waves"`
}

// PlanSwarmDAG analyzes target files/directories with Canopy and produces a
// topological multi-wave swarm DAG grouped by local import dependencies.
func PlanSwarmDAG(workDir, goal string, targets []string, opts PlanOptions) (SwarmPlan, error) {
	topo, err := buildPlanTopology(workDir, targets, opts)
	if err != nil {
		return SwarmPlan{}, err
	}
	return buildSwarmPlanFromSlices(topo, goal, func(unit planCompUnit) []string {
		return unit.files
	}, topo.opts.MaxFilesPerWorker), nil
}

func buildPlanTopology(workDir string, targets []string, opts PlanOptions) (planTopology, error) {
	if strings.TrimSpace(workDir) == "" {
		return planTopology{}, fmt.Errorf("plan swarm: workDir is required")
	}
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return planTopology{}, err
	}
	if len(targets) == 0 {
		return planTopology{}, fmt.Errorf("plan swarm: at least one target path is required")
	}
	if opts.MaxFilesPerWorker <= 0 {
		opts.MaxFilesPerWorker = 3
	}
	if opts.MaxEntitiesPerWorker <= 0 {
		opts.MaxEntitiesPerWorker = opts.MaxFilesPerWorker
	}
	if opts.MaxConcurrency <= 0 {
		if strings.EqualFold(opts.Profile, "recon") || opts.Isolation == "none" || opts.Isolation == "shared" {
			opts.MaxConcurrency = 32
		} else {
			opts.MaxConcurrency = 8
		}
	}
	if opts.MaxConcurrency > 64 {
		opts.MaxConcurrency = 64
	}

	resolvedRoot, rerr := filepath.EvalSymlinks(absRoot)
	if rerr != nil {
		resolvedRoot = absRoot
	}
	builder := sharedIndexBuilder()
	fileSet := map[string]bool{}
	for _, rawTarget := range targets {
		rel := cleanOverlayRel(stripDeclSuffix(rawTarget))
		if err := ValidateRelPath(rel); err != nil {
			if rawTarget != "." {
				return planTopology{}, fmt.Errorf("plan swarm: invalid target %q: %w", rawTarget, err)
			}
			rel = "."
		}
		absTarget := joinRel(absRoot, rel)
		if rel == "." {
			absTarget = absRoot
		}
		if _, lerr := os.Lstat(absTarget); lerr != nil {
			return planTopology{}, fmt.Errorf("plan swarm: lstat %q: %w", rel, lerr)
		}
		resolvedTarget, eerr := filepath.EvalSymlinks(absTarget)
		if eerr != nil {
			return planTopology{}, fmt.Errorf("plan swarm: resolve %q: %w", rel, eerr)
		}
		relToRoot, rerr := filepath.Rel(resolvedRoot, resolvedTarget)
		if rerr != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) || filepath.IsAbs(relToRoot) {
			return planTopology{}, fmt.Errorf("plan swarm: target %q escapes workspace root", rel)
		}
		info, serr := os.Stat(resolvedTarget)
		if serr != nil {
			return planTopology{}, fmt.Errorf("plan swarm: stat %q: %w", rel, serr)
		}
		if !info.IsDir() {
			if structuralShouldSkipWide(rel) {
				continue
			}
			if builder != nil {
				if p, ok := builder.ParserForPath(rel); !ok || p == nil {
					continue
				}
			}
			fileSet[rel] = true
			continue
		}
		_ = filepath.WalkDir(resolvedTarget, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			relOS, rerr := filepath.Rel(resolvedRoot, p)
			if rerr != nil {
				return nil
			}
			r := cleanOverlayRel(relOS)
			if d.IsDir() {
				if r != "." && structuralShouldSkipWide(r) {
					return filepath.SkipDir
				}
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil || !info.Mode().IsRegular() {
				return nil
			}
			if structuralShouldSkipWide(r) {
				return nil
			}
			if builder != nil {
				if parser, ok := builder.ParserForPath(r); !ok || parser == nil {
					return nil
				}
			}
			fileSet[r] = true
			return nil
		})
	}
	files := structuralSortedKeys(fileSet)
	if len(files) == 0 {
		return planTopology{}, fmt.Errorf("plan swarm: no supported source files found under %v", targets)
	}

	sumByPath := map[string]model.FileSummary{}
	if builder != nil {
		if idx, berr := builder.BuildPaths(context.Background(), absRoot, files); berr == nil && idx != nil {
			for _, f := range idx.Files {
				r := cleanOverlayRel(f.Path)
				if r != "" && r != "." {
					sumByPath[r] = f
				}
			}
		}
	}

	dirFiles := map[string][]string{}
	for _, f := range files {
		dir := path.Dir(f)
		dirFiles[dir] = append(dirFiles[dir], f)
	}
	dirs := make([]string, 0, len(dirFiles))
	for d := range dirFiles {
		slices.Sort(dirFiles[d])
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)

	dirIdx := make(map[string]int, len(dirs))
	for i, d := range dirs {
		dirIdx[d] = i
	}

	modRoot, modulePath := modulePathForDir(absRoot)
	edges := make([]map[int]bool, len(dirs))
	for i := range edges {
		edges[i] = map[int]bool{}
	}
	for v, dir := range dirs {
		for _, f := range dirFiles[dir] {
			sum, ok := sumByPath[f]
			if !ok {
				continue
			}
			for _, rawImp := range sum.Imports {
				imp := strings.Trim(strings.TrimSpace(rawImp), "\"`'")
				if imp == "" {
					continue
				}
				var depDir string
				var matched bool
				if strings.HasPrefix(imp, "./") || strings.HasPrefix(imp, "../") {
					cand := cleanOverlayRel(path.Join(dir, imp))
					if cand != ".." && !strings.HasPrefix(cand, "../") {
						depDir = cand
						matched = true
					}
				} else if modulePath != "" {
					depDir, matched = resolveLocalGoImportDir(absRoot, modRoot, modulePath, imp)
				}
				if !matched {
					continue
				}
				u, exists := dirIdx[depDir]
				if !exists || u == v {
					continue
				}
				edges[u][v] = true
			}
		}
	}

	sccs := planTarjanSCC(len(dirs), edges)
	compOf := make([]int, len(dirs))
	units := make([]planCompUnit, len(sccs))
	for cid, members := range sccs {
		var cdirs []string
		var cfiles []string
		for _, di := range members {
			compOf[di] = cid
			d := dirs[di]
			cdirs = append(cdirs, d)
			cfiles = append(cfiles, dirFiles[d]...)
		}
		slices.Sort(cdirs)
		slices.Sort(cfiles)
		units[cid] = planCompUnit{dirs: cdirs, files: cfiles}
	}

	compDeps := make([]map[int]bool, len(units))
	compOut := make([]map[int]bool, len(units))
	for i := range units {
		compDeps[i] = map[int]bool{}
		compOut[i] = map[int]bool{}
	}
	for u, outs := range edges {
		cu := compOf[u]
		for v := range outs {
			cv := compOf[v]
			if cu == cv {
				continue
			}
			compDeps[cv][cu] = true
			compOut[cu][cv] = true
		}
	}

	unitOrder := make([]int, len(units))
	for i := range unitOrder {
		unitOrder[i] = i
	}
	slices.SortFunc(unitOrder, func(a, b int) int {
		return strings.Compare(units[a].dirs[0], units[b].dirs[0])
	})

	indegree := make([]int, len(units))
	for v := range units {
		indegree[v] = len(compDeps[v])
	}
	var unitWaves [][]int
	placed := make([]bool, len(units))
	placedCount := 0
	ready := make([]int, 0, len(units))
	for _, u := range unitOrder {
		if indegree[u] == 0 {
			ready = append(ready, u)
		}
	}
	for placedCount < len(units) {
		wave := ready
		if len(wave) == 0 {
			// Preserve the deterministic fallback for any residual cycle.
			for _, u := range unitOrder {
				if !placed[u] {
					wave = append(wave, u)
				}
			}
		}
		unitWaves = append(unitWaves, wave)
		nextReady := make([]int, 0)
		for _, u := range wave {
			placed[u] = true
			placedCount++
			for v := range compOut[u] {
				if placed[v] {
					continue
				}
				indegree[v]--
				if indegree[v] == 0 {
					nextReady = append(nextReady, v)
				}
			}
		}
		if len(nextReady) > 1 {
			slices.SortFunc(nextReady, func(a, b int) int {
				return strings.Compare(units[a].dirs[0], units[b].dirs[0])
			})
		}
		ready = nextReady
	}
	return planTopology{
		absRoot:   absRoot,
		opts:      opts,
		sumByPath: sumByPath,
		units:     units,
		compDeps:  compDeps,
		unitWaves: unitWaves,
	}, nil
}

func buildSwarmPlanFromSlices(topo planTopology, goal string, unitResources func(planCompUnit) []string, shardSize int) SwarmPlan {
	if shardSize <= 0 {
		shardSize = 3
	}
	workersByUnit := make([][]string, len(topo.units))
	fileLOC := map[string]int{}
	resourceFileLOC := func(resource string) (string, int) {
		rel := resource
		if decl := strings.Index(rel, "::decl:"); decl >= 0 {
			rel = rel[:decl]
		}
		if lines, ok := fileLOC[rel]; ok {
			return rel, lines
		}
		lines := 0
		if data, err := os.ReadFile(filepath.Join(topo.absRoot, filepath.FromSlash(rel))); err == nil && len(data) > 0 {
			lines = strings.Count(string(data), "\n")
			if data[len(data)-1] != '\n' {
				lines++
			}
		}
		if lines == 0 {
			if summary, ok := topo.sumByPath[rel]; ok {
				for _, symbol := range summary.Symbols {
					lines = max(lines, symbol.EndLine)
				}
			}
		}
		fileLOC[rel] = lines
		return rel, lines
	}
	var workers []PlannedWorker
	var waveWorkerIDs [][]string
	usedIDs := map[string]bool{}
	trimmedGoal := strings.TrimSpace(goal)
	for waveIdx, uWave := range topo.unitWaves {
		var wIDs []string
		shardSeq := 0
		for _, u := range uWave {
			unit := topo.units[u]
			resources := unitResources(unit)
			if len(resources) == 0 {
				continue
			}
			var depIDs []string
			depUnitList := make([]int, 0, len(topo.compDeps[u]))
			for du := range topo.compDeps[u] {
				depUnitList = append(depUnitList, du)
			}
			sort.Ints(depUnitList)
			for _, du := range depUnitList {
				depIDs = append(depIDs, workersByUnit[du]...)
			}
			slug := sanitizePlanSlug(unit.dirs[0])
			for start := 0; start < len(resources); {
				end := start
				shardLOC := 0
				shardFiles := map[string]bool{}
				for end < len(resources) && end-start < shardSize {
					rel, lines := resourceFileLOC(resources[end])
					additionalLOC := 0
					if !shardFiles[rel] {
						additionalLOC = lines
					}
					if limit := 0; topo.opts.Calibration != nil {
						limit = topo.opts.Calibration.RecommendedMaxLOC
						if limit > 0 && end > start && shardLOC+additionalLOC > limit {
							break
						}
					}
					shardFiles[rel] = true
					shardLOC += additionalLOC
					end++
				}
				if end == start {
					end++
				}
				shard := slices.Clone(resources[start:end])
				start = end
				shardSeq++
				id := fmt.Sprintf("w%d_%d_%s", waveIdx+1, shardSeq, slug)
				if len(id) > 64 {
					id = id[:64]
				}
				baseID := id
				for suffix := 2; usedIDs[id]; suffix++ {
					cand := fmt.Sprintf("%s_%d", baseID, suffix)
					if len(cand) > 64 {
						cand = baseID[:64-len(fmt.Sprintf("_%d", suffix))] + fmt.Sprintf("_%d", suffix)
					}
					id = cand
				}
				usedIDs[id] = true

				var taskBuilder strings.Builder
				if trimmedGoal != "" {
					fmt.Fprintf(&taskBuilder, "Goal: %s\n", trimmedGoal)
				}
				fmt.Fprintf(&taskBuilder, "Scoped resources: %s.", strings.Join(shard, ", "))
				if len(depIDs) > 0 {
					fmt.Fprintf(&taskBuilder, " Builds on upstream workers: %s.", strings.Join(depIDs, ", "))
				}
				hasDecl := false
				for _, r := range shard {
					if strings.Contains(r, "::decl:") {
						hasDecl = true
						break
					}
				}
				if hasDecl {
					taskBuilder.WriteString(" Use read_decl, edit_decl, or edit_decls for scoped declarations, stay within declared resources, and verify edits before finishing.")
				} else {
					taskBuilder.WriteString(" Stay within declared resources and verify edits before finishing.")
				}

				pw := PlannedWorker{
					ID:          id,
					DependsOn:   slices.Clone(depIDs),
					Resources:   shard,
					InitialTask: taskBuilder.String(),
					Hydrate:     true,
				}
				if topo.opts.AutoVerify {
					pw.VerificationCommand = SuggestVerificationCommand(topo.absRoot, shard, nil)
				}
				if topo.opts.Calibration != nil {
					if maxToolCalls := topo.opts.Calibration.RecommendedMaxToolCalls; maxToolCalls > 0 {
						pw.MaxToolCalls = maxToolCalls
					}
					if topo.opts.Calibration.RecommendTournament && topo.opts.Calibration.RecommendedMaxLOC > 0 {
						workerLOC := 0
						seenFiles := map[string]bool{}
						for _, resource := range shard {
							rel, lines := resourceFileLOC(resource)
							if !seenFiles[rel] {
								workerLOC += lines
								seenFiles[rel] = true
							}
						}
						if workerLOC > topo.opts.Calibration.RecommendedMaxLOC {
							pw.Strategy = "tournament"
							pw.TournamentN = 2
						}
					}
				}
				workers = append(workers, pw)
				workersByUnit[u] = append(workersByUnit[u], id)
				wIDs = append(wIDs, id)
			}
		}
		if len(wIDs) > 0 {
			waveWorkerIDs = append(waveWorkerIDs, wIDs)
		}
	}

	isolation := strings.TrimSpace(topo.opts.Isolation)
	overlayEnabled := isolation != "none" && isolation != "shared"
	elastic := len(workers) >= 4
	var minConcurrency, maxVerifyConcurrency int
	var verifyMode string
	if overlayEnabled {
		verifyMode = "standard"
		if len(workers) >= 2 {
			maxVerifyConcurrency = 3
		}
		if elastic {
			minConcurrency = min(4, topo.opts.MaxConcurrency)
		}
	} else if elastic {
		minConcurrency = min(8, topo.opts.MaxConcurrency)
	}
	return SwarmPlan{
		Action:               "swarm",
		Model:                strings.TrimSpace(topo.opts.Model),
		Effort:               strings.TrimSpace(topo.opts.Effort),
		Profile:              strings.TrimSpace(topo.opts.Profile),
		Isolation:            isolation,
		ExecutionMode:        "inproc",
		VerifyMode:           verifyMode,
		MaxConcurrency:       topo.opts.MaxConcurrency,
		MinConcurrency:       minConcurrency,
		MaxVerifyConcurrency: maxVerifyConcurrency,
		Elastic:              elastic,
		MinFreeMemMB:         1536,
		PromoteIncremental:   topo.opts.PromoteIncremental,
		VerifyTimeoutSeconds: topo.opts.VerifyTimeoutSeconds,
		Overlay:              overlayEnabled,
		Hydrate:              true,
		Workers:              workers,
		Waves:                waveWorkerIDs,
	}
}

func planTarjanSCC(n int, edges []map[int]bool) [][]int {
	index := 0
	indices := make([]int, n)
	lowlink := make([]int, n)
	onStack := make([]bool, n)
	for i := range indices {
		indices[i] = -1
	}
	var stack []int
	var sccs [][]int
	var strongConnect func(v int)
	strongConnect = func(v int) {
		indices[v] = index
		lowlink[v] = index
		index++
		stack = append(stack, v)
		onStack[v] = true
		outs := make([]int, 0, len(edges[v]))
		for w := range edges[v] {
			outs = append(outs, w)
		}
		sort.Ints(outs)
		for _, w := range outs {
			if indices[w] < 0 {
				strongConnect(w)
				if lowlink[w] < lowlink[v] {
					lowlink[v] = lowlink[w]
				}
			} else if onStack[w] {
				if indices[w] < lowlink[v] {
					lowlink[v] = indices[w]
				}
			}
		}
		if lowlink[v] == indices[v] {
			var comp []int
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			sccs = append(sccs, comp)
		}
	}
	for v := 0; v < n; v++ {
		if indices[v] < 0 {
			strongConnect(v)
		}
	}
	return sccs
}

func sanitizePlanSlug(dir string) string {
	if dir == "" || dir == "." {
		return "root"
	}
	var b strings.Builder
	for _, r := range dir {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		case r == '/' || r == ' ':
			b.WriteByte('_')
		}
	}
	slug := strings.Trim(b.String(), "_")
	if slug == "" {
		slug = "pkg"
	}
	if len(slug) > 40 {
		slug = slug[len(slug)-40:]
	}
	return slug
}
