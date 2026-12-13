package overlay

import (
	"slices"
	"strings"

	"m31labs.dev/canopy/pkg/model"
)

// PlannedSlice describes a declaration- or file-level unit discovered for
// entity-locked swarm planning.
type PlannedSlice struct {
	Resource string `json:"resource"`
	RelPath  string `json:"rel_path"`
	Symbol   string `json:"symbol,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Lines    int    `json:"lines,omitempty"`
}

// ListEntitySlices decomposes rel using Canopy declaration spans into
// "rel::decl:Symbol" slices when the file contains two or more uniquely
// addressable declarations; otherwise it returns a single whole-file slice.
func ListEntitySlices(sumByPath map[string]model.FileSummary, rel string) []PlannedSlice {
	sum, ok := sumByPath[rel]
	if !ok || len(sum.Symbols) == 0 {
		return []PlannedSlice{{Resource: rel, RelPath: rel}}
	}

	syms := slices.Clone(sum.Symbols)
	slices.SortFunc(syms, func(a, b model.Symbol) int {
		if a.StartLine != b.StartLine {
			return a.StartLine - b.StartLine
		}
		return a.EndLine - b.EndLine
	})

	counts := map[string]int{}
	candidates := make([]PlannedSlice, 0, len(syms))
	for _, sym := range syms {
		display := hydrateDisplayName(sym)
		if display == "" {
			continue
		}
		counts[strings.TrimPrefix(display, "*")]++
		lines := 0
		if sym.EndLine >= sym.StartLine && sym.StartLine > 0 {
			lines = sym.EndLine - sym.StartLine + 1
		}
		candidates = append(candidates, PlannedSlice{
			Resource: rel + "::decl:" + display,
			RelPath:  rel,
			Symbol:   display,
			Kind:     sym.Kind,
			Lines:    lines,
		})
	}
	if len(candidates) < 2 {
		return []PlannedSlice{{Resource: rel, RelPath: rel}}
	}
	for _, c := range candidates {
		if counts[strings.TrimPrefix(c.Symbol, "*")] != 1 {
			return []PlannedSlice{{Resource: rel, RelPath: rel}}
		}
	}
	return candidates
}

// PlanEntitySlices extends PlanSwarmDAG by sharding declarations
// ("path::decl:Symbol") within topological package waves whenever target files
// expose multiple independent declarations.
func PlanEntitySlices(workDir, goal string, targets []string, opts PlanOptions) (SwarmPlan, error) {
	topo, err := buildPlanTopology(workDir, targets, opts)
	if err != nil {
		return SwarmPlan{}, err
	}

	explicitDecls := map[string][]string{}
	for _, raw := range targets {
		if !strings.Contains(raw, "::decl:") {
			continue
		}
		rel, sym, perr := parseDeclTarget(raw, "")
		if perr != nil {
			continue
		}
		target := rel + "::decl:" + sym
		if !slices.Contains(explicitDecls[rel], target) {
			explicitDecls[rel] = append(explicitDecls[rel], target)
		}
	}

	return buildSwarmPlanFromSlices(topo, goal, func(unit planCompUnit) []string {
		var out []string
		for _, f := range unit.files {
			if explicit := explicitDecls[f]; len(explicit) > 0 {
				out = append(out, explicit...)
				continue
			}
			for _, slice := range ListEntitySlices(topo.sumByPath, f) {
				out = append(out, slice.Resource)
			}
		}
		return out
	}, topo.opts.MaxEntitiesPerWorker), nil
}
