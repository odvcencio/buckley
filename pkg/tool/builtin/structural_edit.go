package builtin

import (
	"fmt"
	"os"
	"path/filepath"
)

// StructuralEditTool rewrites one Go expression after a digest-bound preview.
type StructuralEditTool struct{ workDirAware }

func (t *StructuralEditTool) Name() string { return "structural_edit" }
func (t *StructuralEditTool) Description() string {
	return "Preview a unique Go expression rewrite. For example, pattern oldFn(__arg) and replacement newFn(__arg) bind __arg to an expression. Repeat with apply=true and the returned digest."
}
func (t *StructuralEditTool) Parameters() ParameterSchema {
	return ParameterSchema{Type: "object", Required: []string{"path", "pattern", "replacement"}, Properties: map[string]PropertySchema{
		"path":        {Type: "string", Description: "Workspace Go source file"},
		"pattern":     {Type: "string", Description: "Go expression. Identifiers beginning with __ capture expressions."},
		"replacement": {Type: "string", Description: "Go expression using the pattern's __name captures"},
		"digest":      {Type: "string", Description: "Digest from preview. Required to apply."},
		"apply":       {Type: "boolean", Default: false},
	}}
}

func (t *StructuralEditTool) Preview(params map[string]any) (*Result, error) {
	return t.rewrite(params, true)
}
func (t *StructuralEditTool) Execute(params map[string]any) (*Result, error) {
	return t.rewrite(params, false)
}
func (t *StructuralEditTool) rewrite(params map[string]any, approval bool) (*Result, error) {
	path, _ := params["path"].(string)
	pattern, _ := params["pattern"].(string)
	replacement, _ := params["replacement"].(string)
	apply, _ := params["apply"].(bool)
	if filepath.Ext(path) != ".go" || pattern == "" || replacement == "" || len(pattern)+len(replacement) > 16384 {
		return &Result{Error: "expected a .go path, pattern and replacement (up to 16 KiB combined)"}, nil
	}
	abs, err := t.resolveOverlayWritePath(path)
	if err != nil {
		return &Result{Error: err.Error()}, nil
	}
	info, err := os.Lstat(abs)
	if err != nil || !info.Mode().IsRegular() {
		return &Result{Error: "expected a regular Go source file"}, nil
	}
	before, err := t.readMutationFile(abs)
	if err != nil {
		return &Result{Error: err.Error()}, nil
	}
	after, err := t.rewriteGoExpression(before, pattern, replacement)
	if err != nil {
		return &Result{Error: err.Error()}, nil
	}
	digest := fmt.Sprintf("%x", mutationDigest(fmt.Sprintf("%q:%x:%x", abs, mutationDigest(before), mutationDigest(after))))
	if apply && params["digest"] != digest {
		return &Result{Error: "missing or stale structural edit digest. Preview again"}, nil
	}
	if approval {
		return t.mutationPreview(abs, before, after, true)
	}
	if apply {
		resolved, err := t.resolveOverlayWritePath(path)
		if err != nil || resolved != abs {
			return &Result{Error: "structural edit target changed"}, nil
		}
		current, err := t.readMutationFile(abs)
		if err != nil || current != before {
			return &Result{Error: "stale structural edit. Preview again"}, nil
		}
		if err := t.guardedWrite(abs, before, after, info.Mode().Perm()); err != nil {
			return &Result{Error: err.Error()}, nil
		}
	}
	diff := generateDiff(abs, before, after)
	compactAppliedDiff(diff)
	result := &Result{Success: true, DiffPreview: diff, Data: map[string]any{"path": path, "digest": digest, "applied": apply, "diff": diff.Preview, "diff_truncated": diff.DiffTruncated}}
	if apply {
		attachPostEditDiagnostics(result, abs)
	}
	return result, nil
}
