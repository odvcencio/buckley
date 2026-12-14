package builtin

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"m31labs.dev/buckley/pkg/overlay"
)

// ReadDeclTool reads the exact line span of a single declaration.
type ReadDeclTool struct {
	workDirAware
}

func (t *ReadDeclTool) Name() string {
	return "read_decl"
}

func (t *ReadDeclTool) Description() string {
	return "Read one declaration (function, method, type, etc.) by symbol from a file in the workspace, or list all declarations in the file when symbol is omitted or \"*\"."
}

func (t *ReadDeclTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "Path to the file containing the declaration(s), relative to the workspace",
			},
			"symbol": {
				Type:        "string",
				Description: "Declaration to read: bare name (\"Foo\"), qualified name (\"Type.Method\"), \"path::decl:Name\", or omit / \"*\" to list all declarations in the file",
			},
		},
		Required: []string{"path"},
	}
}

func (t *ReadDeclTool) Execute(params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return &Result{Success: false, Error: "path parameter must be a non-empty string"}, nil
	}
	symbol, _ := params["symbol"].(string)
	symbol = strings.TrimSpace(symbol)

	root, err := declRoot(t.workDir)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	hostPath, rel, err := resolveOverlayReadTarget(&t.workDirAware, root, path)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	if err := t.readDeniedError(hostPath); err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	if symbol == "" || symbol == "*" {
		var decls []overlay.DeclSpan
		if t.overlaySession != nil {
			decls, err = overlay.ListFileDeclsInSession(t.overlaySession, rel)
		} else {
			decls, err = overlay.ListFileDecls(root, rel)
		}
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		items := make([]map[string]any, 0, len(decls))
		for _, d := range decls {
			items = append(items, map[string]any{
				"symbol":     d.Symbol,
				"kind":       d.Kind,
				"start_line": d.StartLine,
				"end_line":   d.EndLine,
			})
		}
		return &Result{
			Success: true,
			Data: map[string]any{
				"path":         rel,
				"declarations": items,
			},
		}, nil
	}

	var span overlay.DeclSpan
	if t.overlaySession != nil {
		span, err = overlay.ReadDeclInSession(t.overlaySession, rel, symbol)
	} else {
		span, err = overlay.ReadDecl(root, rel, symbol)
	}
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	return &Result{
		Success: true,
		Data: map[string]any{
			"path":       span.RelPath,
			"symbol":     span.Symbol,
			"kind":       span.Kind,
			"start_line": span.StartLine,
			"end_line":   span.EndLine,
			"content":    span.Text,
		},
	}, nil
}

// EditDeclTool replaces or deletes a single declaration by symbol in a workspace file.
type EditDeclTool struct {
	workDirAware
	// Guard optionally serializes and validates the edit. When nil, the
	// guard configured via SetEditGuard (if any) is used.
	Guard EditGuard
}

func (t *EditDeclTool) Name() string {
	return "edit_decl"
}

func (t *EditDeclTool) Description() string {
	return "Replace or delete one declaration (function, method, type, etc.) by symbol in a workspace file, preserving surrounding lines. Set delete=true to remove the declaration without a replacement. Returns old/new line spans and any syntax diagnostics."
}

func (t *EditDeclTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "Path to the file containing the declaration, relative to the workspace",
			},
			"symbol": {
				Type:        "string",
				Description: "Declaration to replace or delete: bare name (\"Foo\"), qualified name (\"Type.Method\"), or \"path::decl:Name\"",
			},
			"replacement": {
				Type:        "string",
				Description: "Complete replacement text for the declaration (required unless delete is true)",
			},
			"delete": {
				Type:        "boolean",
				Description: "When true, delete the declaration instead of replacing it",
			},
		},
		Required: []string{"path", "symbol"},
	}
}

func (t *EditDeclTool) Execute(params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return &Result{Success: false, Error: "path parameter must be a non-empty string"}, nil
	}
	symbol, ok := params["symbol"].(string)
	if !ok || strings.TrimSpace(symbol) == "" {
		return &Result{Success: false, Error: "symbol parameter must be a non-empty string"}, nil
	}
	deleteMode, _ := params["delete"].(bool)
	replacement, ok := params["replacement"].(string)
	if !deleteMode && (!ok || strings.TrimSpace(replacement) == "") {
		return &Result{Success: false, Error: "replacement parameter must be a non-empty string unless delete is true"}, nil
	}

	root, err := declRoot(t.workDir)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	hostPath, rel, err := resolveOverlayWriteTarget(&t.workDirAware, root, path)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	if guard := t.effectiveGuard(); guard != nil {
		beforeBytes, err := os.ReadFile(hostPath)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("failed to read file: %v", err)}, nil
		}
		unlock, err := guard.LockEdit(hostPath)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		defer func() {
			if unlock != nil {
				_ = unlock()
			}
		}()
		currentBytes, err := os.ReadFile(hostPath)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("failed to read file: %v", err)}, nil
		}
		if string(currentBytes) != string(beforeBytes) {
			return &Result{Success: false, Error: fmt.Sprintf("file changed since it was read (stale edit): %s", hostPath)}, nil
		}
		var span overlay.DeclSpan
		if t.overlaySession != nil {
			span, err = overlay.ReadDeclInSession(t.overlaySession, rel, symbol)
		} else {
			span, err = overlay.ReadDecl(root, rel, symbol)
		}
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		var after string
		if deleteMode {
			after, err = spliceDeclDeletion(string(beforeBytes), span)
		} else {
			after, err = spliceDeclReplacement(string(beforeBytes), span, replacement)
		}
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		if err := guard.ValidateEdit(hostPath, string(beforeBytes), after); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
	}

	var result overlay.DeclEditResult
	switch {
	case t.overlaySession != nil && deleteMode:
		result, err = overlay.DeleteDeclInSession(t.overlaySession, rel, symbol)
	case t.overlaySession != nil:
		result, err = overlay.EditDeclInSession(t.overlaySession, rel, symbol, replacement)
	case deleteMode:
		result, err = overlay.DeleteDecl(root, rel, symbol)
	default:
		result, err = overlay.EditDecl(root, rel, symbol, replacement)
	}
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	data := map[string]any{
		"path":           result.RelPath,
		"symbol":         result.Symbol,
		"old_start_line": result.OldStartLine,
		"old_end_line":   result.OldEndLine,
		"new_end_line":   result.NewEndLine,
		"diagnostics":    result.Diagnostics,
	}
	if result.Deleted {
		data["deleted"] = true
	}
	return &Result{
		Success: true,
		Data:    data,
	}, nil
}

func (t *EditDeclTool) effectiveGuard() EditGuard {
	if t.Guard != nil {
		return t.Guard
	}
	return t.editGuard
}

func declRoot(workDir string) (string, error) {
	if strings.TrimSpace(workDir) != "" {
		return workDir, nil
	}
	root, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to determine workdir: %w", err)
	}
	return root, nil
}

func resolveOverlayReadTarget(w *workDirAware, root, rawPath string) (string, string, error) {
	abs, rel, err := resolveRelPath(root, rawPath)
	if err != nil {
		return "", "", err
	}
	if w != nil && w.overlaySession != nil {
		hostPath, _, err := w.overlaySession.ResolveHostPath(rel)
		if err != nil {
			return "", "", err
		}
		return hostPath, rel, nil
	}
	return abs, rel, nil
}

func resolveOverlayWriteTarget(w *workDirAware, root, rawPath string) (string, string, error) {
	abs, rel, err := resolveRelPath(root, rawPath)
	if err != nil {
		return "", "", err
	}
	if w != nil && w.overlaySession != nil {
		hostPath, writable, err := w.overlaySession.ResolveHostPath(rel)
		if err != nil {
			return "", "", err
		}
		if !writable {
			return "", "", fmt.Errorf("overlay: refusing write to read-only path %q outside claimed resources", rel)
		}
		return hostPath, rel, nil
	}
	return abs, rel, nil
}

// spliceDeclReplacement builds the full prospective file content after
// replacing span with replacement, mirroring overlay.EditDecl's line
// normalization, so an EditGuard can validate complete before/after content.
func spliceDeclReplacement(before string, span overlay.DeclSpan, replacement string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(before, "\r\n", "\n"), "\n")
	if span.StartLine < 1 || span.EndLine < span.StartLine || span.EndLine > len(lines) {
		return "", fmt.Errorf("symbol %q in %s has invalid span [%d-%d]", span.Symbol, span.RelPath, span.StartLine, span.EndLine)
	}
	repl := strings.TrimLeft(strings.ReplaceAll(replacement, "\r\n", "\n"), "\n")
	repl = strings.TrimRight(repl, "\n")
	replLines := strings.Split(repl, "\n")
	for i := range replLines {
		replLines[i] = strings.TrimSuffix(replLines[i], "\r")
	}
	newLines := make([]string, 0, len(lines)-(span.EndLine-span.StartLine)+len(replLines))
	newLines = append(newLines, lines[:span.StartLine-1]...)
	newLines = append(newLines, replLines...)
	newLines = append(newLines, lines[span.EndLine:]...)
	return strings.Join(newLines, "\n"), nil
}

func spliceDeclDeletion(before string, span overlay.DeclSpan) (string, error) {
	lines := strings.Split(strings.ReplaceAll(before, "\r\n", "\n"), "\n")
	if span.StartLine < 1 || span.EndLine < span.StartLine || span.EndLine > len(lines) {
		return "", fmt.Errorf("symbol %q in %s has invalid span [%d-%d]", span.Symbol, span.RelPath, span.StartLine, span.EndLine)
	}
	cutIdx := span.StartLine - 1
	newLines := make([]string, 0, len(lines)-(span.EndLine-span.StartLine+1))
	newLines = append(newLines, lines[:cutIdx]...)
	newLines = append(newLines, lines[span.EndLine:]...)
	if cutIdx > 0 && cutIdx < len(newLines) &&
		strings.TrimSpace(newLines[cutIdx-1]) == "" &&
		strings.TrimSpace(newLines[cutIdx]) == "" {
		newLines = append(newLines[:cutIdx], newLines[cutIdx+1:]...)
	}
	return strings.Join(newLines, "\n"), nil
}

// BatchEditDeclsTool atomically replaces or deletes multiple declarations
// across one or more workspace files.
type BatchEditDeclsTool struct {
	workDirAware
	Guard EditGuard
}

func (t *BatchEditDeclsTool) Name() string {
	return "edit_decls"
}

func (t *BatchEditDeclsTool) Description() string {
	return "Atomically replace or delete multiple declarations across one or more workspace files. Either all declaration edits succeed or every modified file is restored to its prior contents."
}

func (t *BatchEditDeclsTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"edits": {
				Type:        "array",
				Description: "Ordered list of declaration replacements/deletions to apply atomically",
				Items: &PropertySchema{
					Type: "object",
					Properties: map[string]PropertySchema{
						"path":        {Type: "string", Description: "Relative path to the file"},
						"symbol":      {Type: "string", Description: "Declaration name (bare, Type.Method, or path::decl:Name)"},
						"replacement": {Type: "string", Description: "Replacement declaration text (required unless delete is true)"},
						"delete":      {Type: "boolean", Description: "When true, remove the declaration"},
					},
					Required: []string{"path", "symbol"},
				},
			},
		},
		Required: []string{"edits"},
	}
}

func (t *BatchEditDeclsTool) effectiveGuard() EditGuard {
	if t.Guard != nil {
		return t.Guard
	}
	return t.editGuard
}

func (t *BatchEditDeclsTool) Execute(params map[string]any) (*Result, error) {
	rawEdits, ok := params["edits"]
	if !ok {
		return &Result{Success: false, Error: "edits parameter is required"}, nil
	}
	root, err := declRoot(t.workDir)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	items, err := parseBatchDeclParams(rawEdits)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	batchEdits := make([]overlay.DeclBatchEdit, 0, len(items))
	absTargets := make([]string, 0, len(items))
	seenAbs := map[string]bool{}
	for i, item := range items {
		pathVal, _ := item["path"].(string)
		symVal, _ := item["symbol"].(string)
		delVal, _ := item["delete"].(bool)
		replVal, _ := item["replacement"].(string)
		if strings.TrimSpace(pathVal) == "" || strings.TrimSpace(symVal) == "" {
			return &Result{Success: false, Error: fmt.Sprintf("edits[%d]: path and symbol must be non-empty strings", i)}, nil
		}
		if !delVal && strings.TrimSpace(replVal) == "" {
			return &Result{Success: false, Error: fmt.Sprintf("edits[%d]: replacement is required unless delete is true", i)}, nil
		}
		hostPath, rel, err := resolveOverlayWriteTarget(&t.workDirAware, root, pathVal)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("edits[%d]: %v", i, err)}, nil
		}
		if !seenAbs[hostPath] {
			seenAbs[hostPath] = true
			absTargets = append(absTargets, hostPath)
		}
		batchEdits = append(batchEdits, overlay.DeclBatchEdit{
			RelPath:     rel,
			Symbol:      symVal,
			Replacement: replVal,
			Delete:      delVal,
		})
	}

	if guard := t.effectiveGuard(); guard != nil {
		sort.Strings(absTargets)
		type snapshot struct {
			data []byte
			perm os.FileMode
		}
		snapshots := make(map[string]snapshot, len(absTargets))
		for _, abs := range absTargets {
			st, err := os.Stat(abs)
			if err != nil {
				return &Result{Success: false, Error: fmt.Sprintf("failed to stat %s: %v", abs, err)}, nil
			}
			raw, err := os.ReadFile(abs)
			if err != nil {
				return &Result{Success: false, Error: fmt.Sprintf("failed to read %s: %v", abs, err)}, nil
			}
			snapshots[abs] = snapshot{data: raw, perm: st.Mode().Perm()}
		}

		unlocks := make([]func() error, 0, len(absTargets))
		defer func() {
			for i := len(unlocks) - 1; i >= 0; i-- {
				if unlocks[i] != nil {
					_ = unlocks[i]()
				}
			}
		}()
		for _, abs := range absTargets {
			unlock, err := guard.LockEdit(abs)
			if err != nil {
				return &Result{Success: false, Error: err.Error()}, nil
			}
			unlocks = append(unlocks, unlock)
			currentBytes, err := os.ReadFile(abs)
			if err != nil {
				return &Result{Success: false, Error: fmt.Sprintf("failed to read %s: %v", abs, err)}, nil
			}
			if string(currentBytes) != string(snapshots[abs].data) {
				return &Result{Success: false, Error: fmt.Sprintf("file changed since it was read (stale edit): %s", abs)}, nil
			}
		}

		var results []overlay.DeclEditResult
		if t.overlaySession != nil {
			results, err = overlay.BatchEditDeclsInSession(t.overlaySession, batchEdits)
		} else {
			results, err = overlay.BatchEditDecls(root, batchEdits)
		}
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		for _, abs := range absTargets {
			afterBytes, rerr := os.ReadFile(abs)
			if rerr != nil {
				for restorePath, snap := range snapshots {
					_ = os.WriteFile(restorePath, snap.data, snap.perm)
				}
				return &Result{Success: false, Error: fmt.Sprintf("failed to read updated %s: %v", abs, rerr)}, nil
			}
			if verr := guard.ValidateEdit(abs, string(snapshots[abs].data), string(afterBytes)); verr != nil {
				for restorePath, snap := range snapshots {
					_ = os.WriteFile(restorePath, snap.data, snap.perm)
				}
				return &Result{Success: false, Error: verr.Error()}, nil
			}
		}
		return formatBatchDeclResult(results), nil
	}

	var results []overlay.DeclEditResult
	if t.overlaySession != nil {
		results, err = overlay.BatchEditDeclsInSession(t.overlaySession, batchEdits)
	} else {
		results, err = overlay.BatchEditDecls(root, batchEdits)
	}
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	return formatBatchDeclResult(results), nil
}

func parseBatchDeclParams(raw any) ([]map[string]any, error) {
	switch v := raw.(type) {
	case []map[string]any:
		if len(v) == 0 {
			return nil, fmt.Errorf("edits parameter must not be empty")
		}
		return v, nil
	case []any:
		if len(v) == 0 {
			return nil, fmt.Errorf("edits parameter must not be empty")
		}
		out := make([]map[string]any, 0, len(v))
		for i, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("edits[%d] must be an object", i)
			}
			out = append(out, m)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("edits parameter must be an array of edit objects")
	}
}

func formatBatchDeclResult(results []overlay.DeclEditResult) *Result {
	entries := make([]map[string]any, 0, len(results))
	var diags []string
	for _, r := range results {
		entry := map[string]any{
			"path":           r.RelPath,
			"symbol":         r.Symbol,
			"old_start_line": r.OldStartLine,
			"old_end_line":   r.OldEndLine,
			"new_end_line":   r.NewEndLine,
			"diagnostics":    r.Diagnostics,
		}
		if r.Deleted {
			entry["deleted"] = true
		}
		entries = append(entries, entry)
		if r.Diagnostics != "" {
			diags = append(diags, fmt.Sprintf("%s::decl:%s: %s", r.RelPath, r.Symbol, r.Diagnostics))
		}
	}
	return &Result{
		Success: true,
		Data: map[string]any{
			"count":       len(entries),
			"results":     entries,
			"diagnostics": strings.Join(diags, "\n"),
		},
	}
}
