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

type PlanOptions struct {
	Model             string
	MaxConcurrency    int
	MaxFilesPerWorker int
	AutoVerify        bool
}

type PlannedWorker struct {
	ID                  string   `json:"id"`
	DependsOn           []string `json:"depends_on,omitempty"`
	Resources           []string `json:"resources"`
	InitialTask         string   `json:"initial_task"`
	VerificationCommand string   `json:"verification_command,omitempty"`
	Hydrate             bool     `json:"hydrate"`
}

type SwarmPlan struct {
	Action         string          `json:"action"`
	Model          string          `json:"model,omitempty"`
	MaxConcurrency int             `json:"max_concurrency,omitempty"`
	Overlay        bool            `json:"overlay"`
	Hydrate        bool            `json:"hydrate"`
	Workers        []PlannedWorker `json:"workers"`
	Waves          [][]string      `json:"waves"`
}

// PlanSwarmDAG analyzes target files/directories with Canopy and produces a
// topological multi-wave swarm DAG grouped by local import dependencies.
func PlanSwarmDAG(workDir, goal string, targets []string, opts PlanOptions) (SwarmPlan, error) {
	if strings.TrimSpace(workDir) == "" {
		return SwarmPlan{}, fmt.Errorf("plan swarm: workDir is required")
	}
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return SwarmPlan{}, err
	}
	if len(targets) == 0 {
		return SwarmPlan{}, fmt.Errorf("plan swarm: at least one target path is required")
	}
	if opts.MaxFilesPerWorker <= 0 {
		opts.MaxFilesPerWorker = 3
	}
	if opts.MaxConcurrency <= 0 {
		opts.MaxConcurrency = 4
	}
	if opts.MaxConcurrency > 8 {
		opts.MaxConcurrency = 8
	}

	builder := sharedIndexBuilder()
	fileSet := map[string]bool{}
	for _, rawTarget := range targets {
		rel := cleanOverlayRel(stripDeclSuffix(rawTarget))
		if err := ValidateRelPath(rel); err != nil {
			if rawTarget != "." {
				return SwarmPlan{}, fmt.Errorf("plan swarm: invalid target %q: %w", rawTarget, err)
			}
			rel = "."
		}
		absTarget := joinRel(absRoot, rel)
		if rel == "." {
			absTarget = absRoot
		}
		info, serr := os.Stat(absTarget)
		if serr != nil {
			return SwarmPlan{}, fmt.Errorf("plan swarm: stat %q: %w", rel, serr)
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
		_ = filepath.WalkDir(absTarget, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			relOS, rerr := filepath.Rel(absRoot, p)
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
		return SwarmPlan{}, fmt.Errorf("plan swarm: no supported source files found under %v", targets)
	}

	var idxFiles []string
	idxFiles = append(idxFiles, files...)
	sumByPath := map[string]model.FileSummary{}
	if builder != nil {
		if idx, berr := builder.BuildPaths(context.Background(), absRoot, idxFiles); berr == nil && idx != nil {
			for _, f := range idx.Files {
				r := cleanOverlayRel(f.Path)
				if r != "" && r != "." {
					sumByPath[r] = f
				}
			}
		}
	}

	// Group by enclosing directory unit.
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
	// edges[u][v] = true means unit u must run before unit v (v imports u).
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

	// Collapse strongly connected components (Tarjan) into supernodes so cycles cannot break DAG scheduling.
	sccs := planTarjanSCC(len(dirs), edges)
	compOf := make([]int, len(dirs))
	type compUnit struct {
		dirs  []string
		files []string
	}
	units := make([]compUnit, len(sccs))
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
		units[cid] = compUnit{dirs: cdirs, files: cfiles}
	}

	compDeps := make([]map[int]bool, len(units)) // compDeps[v] = set of u that v depends on
	compOut := make([]map[int]bool, len(units))  // compOut[u] = set of v that depend on u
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

	// Sort units deterministically by their first dir.
	unitOrder := make([]int, len(units))
	for i := range unitOrder {
		unitOrder[i] = i
	}
	slices.SortFunc(unitOrder, func(a, b int) int {
		return strings.Compare(units[a].dirs[0], units[b].dirs[0])
	})

	// Level-by-level topological wave computation.
	indegree := make([]int, len(units))
	for v := range units {
		indegree[v] = len(compDeps[v])
	}
	var unitWaves [][]int
	placed := make([]bool, len(units))
	placedCount := 0
	for placedCount < len(units) {
		var wave []int
		for _, u := range unitOrder {
			if !placed[u] && indegree[u] == 0 {
				wave = append(wave, u)
			}
		}
		if len(wave) == 0 {
			for _, u := range unitOrder {
				if !placed[u] {
					wave = append(wave, u)
				}
			}
		}
		for _, u := range wave {
			placed[u] = true
			placedCount++
			for v := range compOut[u] {
				indegree[v]--
			}
		}
		unitWaves = append(unitWaves, wave)
	}

	// Build workers wave by wave, splitting unit files into shards <= MaxFilesPerWorker.
	workersByUnit := make([][]string, len(units))
	var workers []PlannedWorker
	var waveWorkerIDs [][]string
	usedIDs := map[string]bool{}
	trimmedGoal := strings.TrimSpace(goal)
	for waveIdx, uWave := range unitWaves {
		var wIDs []string
		shardSeq := 0
		for _, u := range uWave {
			unit := units[u]
			var depIDs []string
			depUnitList := make([]int, 0, len(compDeps[u]))
			for du := range compDeps[u] {
				depUnitList = append(depUnitList, du)
			}
			sort.Ints(depUnitList)
			for _, du := range depUnitList {
				depIDs = append(depIDs, workersByUnit[du]...)
			}
			slug := sanitizePlanSlug(unit.dirs[0])
			for start := 0; start < len(unit.files); start += opts.MaxFilesPerWorker {
				end := start + opts.MaxFilesPerWorker
				if end > len(unit.files) {
					end = len(unit.files)
				}
				shard := slices.Clone(unit.files[start:end])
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
				taskBuilder.WriteString(" Stay within declared resources and verify edits before finishing.")

				pw := PlannedWorker{
					ID:          id,
					DependsOn:   slices.Clone(depIDs),
					Resources:   shard,
					InitialTask: taskBuilder.String(),
					Hydrate:     true,
				}
				if opts.AutoVerify {
					pw.VerificationCommand = SuggestVerificationCommand(absRoot, shard, nil)
				}
				workers = append(workers, pw)
				workersByUnit[u] = append(workersByUnit[u], id)
				wIDs = append(wIDs, id)
			}
		}
		waveWorkerIDs = append(waveWorkerIDs, wIDs)
	}

	return SwarmPlan{
		Action:         "swarm",
		Model:          strings.TrimSpace(opts.Model),
		MaxConcurrency: opts.MaxConcurrency,
		Overlay:        true,
		Hydrate:        true,
		Workers:        workers,
		Waves:          waveWorkerIDs,
	}, nil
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
