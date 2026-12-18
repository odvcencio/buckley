package commands

import (
	"context"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type canopyProjectGraphs struct {
	forward *canopyGraphBatch
	reverse *canopyGraphBatch
}

type canopyGraphBatch struct {
	report       canopyGraphReport
	reverse      bool
	edgesByNode  map[string][]int
	nodePosition map[string]int
}

func canopyProjectDepth(reverse bool) int {
	// The overview retains only immediate callers. Callee walks also supply
	// the depth-limited reachable-node and edge counts.
	if reverse {
		return 1
	}
	return canopyProjectGraphDepth
}

func (graphs canopyProjectGraphs) collectSeed(ctx context.Context, executable, repoRoot, cachePath string, seed canopyProjectSeed, reverse bool) (canopyGraphReport, bool) {
	batch := graphs.forward
	if reverse {
		batch = graphs.reverse
	}
	if report, ok := batch.selectSeed(seed); ok {
		return report, true
	}
	report, err := runCanopyGraph(ctx, executable, repoRoot, cachePath, seed, reverse)
	if err != nil {
		return canopyGraphReport{}, false
	}
	return newCanopyGraphBatch(report, reverse).selectSeed(seed)
}

func collectCanopyProjectGraphs(ctx context.Context, executable, repoRoot, cachePath string, seeds []canopyProjectSeed) canopyProjectGraphs {
	names := make([]string, 0, len(seeds))
	for _, seed := range seeds {
		names = append(names, regexp.QuoteMeta(seed.Name))
	}
	query := canopyProjectSeed{Name: "^(" + strings.Join(names, "|") + ")$"}
	var graphs canopyProjectGraphs
	if report, err := runCanopyGraph(ctx, executable, repoRoot, cachePath, query, false, "--regex"); err == nil {
		graphs.forward = newCanopyGraphBatch(report, false)
	}
	if report, err := runCanopyGraph(ctx, executable, repoRoot, cachePath, query, true, "--regex"); err == nil {
		graphs.reverse = newCanopyGraphBatch(report, true)
	}
	return graphs
}

func newCanopyGraphBatch(report canopyGraphReport, reverse bool) *canopyGraphBatch {
	if len(report.Roots) == 0 {
		return nil
	}
	nodes := make(map[string]int, len(report.Nodes))
	for i, node := range report.Nodes {
		if node.ID == "" {
			return nil
		}
		if _, exists := nodes[node.ID]; exists {
			return nil
		}
		nodes[node.ID] = i
	}
	for _, root := range report.Roots {
		if _, exists := nodes[root.ID]; !exists {
			return nil
		}
	}
	batch := &canopyGraphBatch{report: report, reverse: reverse, edgesByNode: make(map[string][]int), nodePosition: nodes}
	for i, edge := range report.Edges {
		if _, exists := nodes[edge.Caller.ID]; !exists {
			return nil
		}
		if _, exists := nodes[edge.Callee.ID]; !exists {
			return nil
		}
		id := edge.Caller.ID
		if reverse {
			id = edge.Callee.ID
		}
		batch.edgesByNode[id] = append(batch.edgesByNode[id], i)
	}
	return batch
}

// A union-root walk contains each root's depth-limited walk. Slice it using
// the same breadth-first depth bound, retaining the provider's output order.
func (b *canopyGraphBatch) selectSeed(seed canopyProjectSeed) (canopyGraphReport, bool) {
	if b == nil {
		return canopyGraphReport{}, false
	}
	var selected canopyGraphReport
	seen := make(map[string]bool)
	var frontier []string
	for _, root := range b.report.Roots {
		if root.Name != seed.Name || filepath.ToSlash(filepath.Clean(root.File)) != filepath.ToSlash(filepath.Clean(seed.File)) {
			continue
		}
		if seed.StartLine > 0 && root.StartLine != seed.StartLine {
			continue
		}
		selected.Roots = append(selected.Roots, root)
		seen[root.ID] = true
		frontier = append(frontier, root.ID)
	}
	if len(frontier) != 1 {
		return canopyGraphReport{}, false
	}

	edgePositions := make(map[int]bool)
	for depth := 0; depth < canopyProjectDepth(b.reverse) && len(frontier) > 0; depth++ {
		var next []string
		for _, id := range frontier {
			for _, i := range b.edgesByNode[id] {
				edgePositions[i] = true
				edge := b.report.Edges[i]
				nextID := edge.Callee.ID
				if b.reverse {
					nextID = edge.Caller.ID
				}
				if !seen[nextID] {
					seen[nextID] = true
					next = append(next, nextID)
				}
			}
		}
		frontier = next
	}
	positions := make([]int, 0, len(seen))
	for id := range seen {
		positions = append(positions, b.nodePosition[id])
	}
	sort.Ints(positions)
	for _, position := range positions {
		selected.Nodes = append(selected.Nodes, b.report.Nodes[position])
	}
	positions = positions[:0]
	for position := range edgePositions {
		positions = append(positions, position)
	}
	sort.Ints(positions)
	for _, position := range positions {
		selected.Edges = append(selected.Edges, b.report.Edges[position])
	}
	return selected, true
}
