package eusocia

import (
	"fmt"
	"path/filepath"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

type claimWorker struct {
	index        int
	id           string
	dependsOn    []string
	resources    []string
	profile      string
	role         string
	allowedTools []string
	hasTools     bool
}

type parsedResource struct {
	raw    string
	path   string
	decl   string
	isDecl bool
	isGo   bool
	pkgDir string
}

// CheckClaims statically validates Buckley worker IDs, dependency references,
// concurrent resource claim overlaps (BUC1001..BUC1103), and concurrent
// same-package Go file edits (BUC1105).
func CheckClaims(rawWorkers []any) []eusocia.Diagnostic {
	if len(rawWorkers) == 0 {
		return nil
	}

	var diags []eusocia.Diagnostic
	workers := make([]claimWorker, 0, len(rawWorkers))
	idToIdx := make(map[string]int, len(rawWorkers))

	for i, raw := range rawWorkers {
		w, _ := raw.(map[string]any)
		cw := claimWorker{index: i}
		if s, ok := w["id"].(string); ok {
			cw.id = strings.TrimSpace(s)
		}
		if hostRaw, ok := w["host"].(string); ok {
			if err := validateWorkerHost(hostRaw); err != nil {
				diags = append(diags, eusocia.Diagnostic{
					Code:     "BUC1107",
					Severity: eusocia.SeverityError,
					Message:  fmt.Sprintf("worker %q has invalid host %q: %v", workerDisplayName(cw), hostRaw, err),
				})
			}
		}
		cw.profile, _ = w["profile"].(string)
		cw.role, _ = w["role"].(string)
		if tools, ok := asStringSlice(w["allowed_tools"]); ok {
			cw.allowedTools = tools
			cw.hasTools = true
		}
		if deps, ok := asStringSlice(w["depends_on"]); ok {
			cw.dependsOn = deps
		}
		if res, ok := asStringSlice(w["resources"]); ok {
			cw.resources = res
		}

		if cw.id != "" {
			if prevIdx, dup := idToIdx[cw.id]; dup {
				diags = append(diags, eusocia.Diagnostic{
					Code:     "BUC1001",
					Severity: eusocia.SeverityError,
					Message:  fmt.Sprintf("duplicate worker id %q (workers[%d] and workers[%d])", cw.id, prevIdx, i),
				})
			} else {
				idToIdx[cw.id] = i
			}
		}
		workers = append(workers, cw)
	}

	// Build adjacency list (dep -> worker) for transitive reachability.
	n := len(workers)
	adj := make([][]int, n)
	for i, cw := range workers {
		for _, dep := range cw.dependsOn {
			dep = strings.TrimSpace(dep)
			if dep == "" {
				continue
			}
			depIdx, ok := idToIdx[dep]
			if !ok {
				diags = append(diags, eusocia.Diagnostic{
					Code:     "BUC1002",
					Severity: eusocia.SeverityError,
					Message:  fmt.Sprintf("worker %q depends_on unknown worker %q", workerDisplayName(cw), dep),
				})
				continue
			}
			adj[depIdx] = append(adj[depIdx], i)
		}
	}
	// Lazy BFS reachability cached per source node (O(V+E) per queried node).
	reachCache := make([][]bool, n)
	reachableFrom := func(src int) []bool {
		if r := reachCache[src]; r != nil {
			return r
		}
		visited := make([]bool, n)
		queue := make([]int, 0, len(adj[src]))
		for _, next := range adj[src] {
			if !visited[next] {
				visited[next] = true
				queue = append(queue, next)
			}
		}
		for head := 0; head < len(queue); head++ {
			cur := queue[head]
			for _, next := range adj[cur] {
				if !visited[next] {
					visited[next] = true
					queue = append(queue, next)
				}
			}
		}
		reachCache[src] = visited
		return visited
	}

	for i := 0; i < n; i++ {
		if len(adj[i]) > 0 && reachableFrom(i)[i] {
			diags = append(diags, eusocia.Diagnostic{
				Code:     "BUC1003",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("worker %q is part of a dependency cycle", workerDisplayName(workers[i])),
			})
		}
	}

	parsed := make([][]parsedResource, n)
	writable := make([]bool, n)
	for i, cw := range workers {
		writable[i] = isWritableWorker(cw)
		if profileWriteNone(cw) && hasWriteCapableTool(cw.allowedTools) {
			diags = append(diags, eusocia.Diagnostic{
				Code:     "BUC1106",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("worker %q has write-capable allowed_tools on a read-only profile", workerDisplayName(cw)),
			})
		}
		for _, r := range cw.resources {
			parsed[i] = append(parsed[i], parseClaimResource(r))
		}
	}

	seenDiags := make(map[string]bool)
	addDiag := func(code string, sev eusocia.Severity, msg string) {
		key := code + "\x00" + msg
		if seenDiags[key] {
			return
		}
		seenDiags[key] = true
		diags = append(diags, eusocia.Diagnostic{
			Code:     code,
			Severity: sev,
			Message:  msg,
		})
	}

	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if (len(adj[i]) > 0 && reachableFrom(i)[j]) || (len(adj[j]) > 0 && reachableFrom(j)[i]) {
				continue
			}
			nameI := workerDisplayName(workers[i])
			nameJ := workerDisplayName(workers[j])
			for _, ri := range parsed[i] {
				for _, rj := range parsed[j] {
					switch {
					case !ri.isDecl && !rj.isDecl && ri.path == rj.path && (writable[i] || writable[j]):
						addDiag("BUC1101", eusocia.SeverityError,
							fmt.Sprintf("concurrent whole-file resource claim overlap on %q between workers %q and %q", ri.path, nameI, nameJ))
					case ri.isDecl && rj.isDecl && ri.path == rj.path && ri.decl == rj.decl && (writable[i] || writable[j]):
						addDiag("BUC1102", eusocia.SeverityError,
							fmt.Sprintf("concurrent declaration claim overlap on %q between workers %q and %q", ri.raw, nameI, nameJ))
					case ri.isDecl != rj.isDecl && ri.path == rj.path && (writable[i] || writable[j]):
						addDiag("BUC1103", eusocia.SeverityError,
							fmt.Sprintf("concurrent whole-file vs declaration claim overlap (%q vs %q) between workers %q and %q", ri.raw, rj.raw, nameI, nameJ))
					case writable[i] && writable[j] && ri.isGo && rj.isGo && ri.pkgDir == rj.pkgDir && ri.path != rj.path:
						addDiag("BUC1105", eusocia.SeverityWarning,
							fmt.Sprintf("concurrent writable workers %q and %q touch distinct Go files in package %q (%s, %s)", nameI, nameJ, ri.pkgDir, ri.path, rj.path))
					}
				}
			}
		}
	}

	return diags
}

func workerDisplayName(cw claimWorker) string {
	if cw.id != "" {
		return cw.id
	}
	return fmt.Sprintf("workers[%d]", cw.index)
}

func asStringSlice(v any) ([]string, bool) {
	if v == nil {
		return nil, false
	}
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		out := make([]string, 0, len(s))
		for _, el := range s {
			str, ok := el.(string)
			if !ok {
				continue
			}
			out = append(out, str)
		}
		return out, true
	default:
		return nil, false
	}
}

func isWritableWorker(cw claimWorker) bool {
	if profileWriteNone(cw) {
		return false
	}
	if cw.hasTools {
		return hasWriteCapableTool(cw.allowedTools)
	}
	return true
}

func profileWriteNone(cw claimWorker) bool {
	target := strings.TrimSpace(cw.profile)
	if target == "" {
		target = strings.TrimSpace(cw.role)
	}
	if prof, ok := ResolveWorkerProfile(target); ok {
		return prof.WriteScope == ProfileWriteNone
	}
	switch strings.ToLower(target) {
	case "scout", "review", "reviewer", "verifier", "recon", "auditor", "debugger":
		return true
	default:
		return false
	}
}

func hasWriteCapableTool(tools []string) bool {
	for _, t := range tools {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "write_file", "edit_file", "edit_decl", "edit_decls", "apply_patch", "patch_file", "edit_entity", "insert_text", "delete_lines", "search_replace", "delete_file":
			return true
		}
	}
	return false
}

func validateWorkerHost(raw string) error {
	h := strings.TrimSpace(raw)
	switch {
	case h == "", h == "local", h == "auto":
		return nil
	case strings.HasPrefix(h, "peer:"):
		if strings.TrimSpace(strings.TrimPrefix(h, "peer:")) == "" {
			return fmt.Errorf("peer: target cannot be empty")
		}
		return nil
	case strings.HasPrefix(h, "remote:"):
		if strings.TrimSpace(strings.TrimPrefix(h, "remote:")) == "" {
			return fmt.Errorf("remote: target cannot be empty")
		}
		return nil
	default:
		return fmt.Errorf("expected local, auto, peer:<spec>, or remote:<name>")
	}
}

func parseClaimResource(raw string) parsedResource {
	trimmed := strings.TrimSpace(raw)
	pathPart := trimmed
	decl := ""
	isDecl := false
	if idx := strings.Index(trimmed, "::decl:"); idx >= 0 {
		pathPart = trimmed[:idx]
		decl = trimmed[idx+len("::decl:"):]
		isDecl = true
	}
	if strings.HasPrefix(pathPart, "file:") {
		pathPart = strings.TrimPrefix(pathPart, "file:")
	}
	cleanPath := filepath.ToSlash(filepath.Clean(pathPart))
	pkgDir := filepath.ToSlash(filepath.Dir(cleanPath))
	return parsedResource{
		raw:    trimmed,
		path:   cleanPath,
		decl:   decl,
		isDecl: isDecl,
		isGo:   strings.HasSuffix(cleanPath, ".go"),
		pkgDir: pkgDir,
	}
}
