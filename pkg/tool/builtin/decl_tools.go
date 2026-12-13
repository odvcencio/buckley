package builtin

import (
	"fmt"
	"os"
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
	return "Read one declaration (function, method, type, etc.) by symbol from a file in the workspace, returning its exact 1-based inclusive line span and verbatim content. Symbol may be a bare name (\"Foo\"), a qualified name (\"Type.Method\"), or a \"path::decl:Name\" target."
}

func (t *ReadDeclTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "Path to the file containing the declaration, relative to the workspace",
			},
			"symbol": {
				Type:        "string",
				Description: "Declaration to read: bare name (\"Foo\"), qualified name (\"Type.Method\"), or \"path::decl:Name\"",
			},
		},
		Required: []string{"path", "symbol"},
	}
}

func (t *ReadDeclTool) Execute(params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return &Result{Success: false, Error: "path parameter must be a non-empty string"}, nil
	}
	symbol, ok := params["symbol"].(string)
	if !ok || strings.TrimSpace(symbol) == "" {
		return &Result{Success: false, Error: "symbol parameter must be a non-empty string"}, nil
	}

	root, err := declRoot(t.workDir)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	abs, rel, err := resolveRelPath(root, path)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	if err := t.readDeniedError(abs); err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	span, err := overlay.ReadDecl(root, rel, symbol)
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

// EditDeclTool replaces a single declaration by symbol in a workspace file.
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
	return "Replace one declaration (function, method, type, etc.) by symbol in a file in the workspace with replacement text, preserving surrounding lines. Returns the old and new line spans and any syntax diagnostics for the updated file (empty when valid; diagnostics do not prevent the edit)."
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
				Description: "Declaration to replace: bare name (\"Foo\"), qualified name (\"Type.Method\"), or \"path::decl:Name\"",
			},
			"replacement": {
				Type:        "string",
				Description: "Complete replacement text for the declaration",
			},
		},
		Required: []string{"path", "symbol", "replacement"},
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
	replacement, ok := params["replacement"].(string)
	if !ok || strings.TrimSpace(replacement) == "" {
		return &Result{Success: false, Error: "replacement parameter must be a non-empty string"}, nil
	}

	root, err := declRoot(t.workDir)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	abs, rel, err := resolveRelPath(root, path)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	if guard := t.effectiveGuard(); guard != nil {
		beforeBytes, err := os.ReadFile(abs)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("failed to read file: %v", err)}, nil
		}
		unlock, err := guard.LockEdit(abs)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		defer func() {
			if unlock != nil {
				_ = unlock()
			}
		}()
		currentBytes, err := os.ReadFile(abs)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("failed to read file: %v", err)}, nil
		}
		if string(currentBytes) != string(beforeBytes) {
			return &Result{Success: false, Error: fmt.Sprintf("file changed since it was read (stale edit): %s", abs)}, nil
		}
		span, err := overlay.ReadDecl(root, rel, symbol)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		after, err := spliceDeclReplacement(string(beforeBytes), span, replacement)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		if err := guard.ValidateEdit(abs, string(beforeBytes), after); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
	}

	result, err := overlay.EditDecl(root, rel, symbol, replacement)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	return &Result{
		Success: true,
		Data: map[string]any{
			"path":           result.RelPath,
			"symbol":         result.Symbol,
			"old_start_line": result.OldStartLine,
			"old_end_line":   result.OldEndLine,
			"new_end_line":   result.NewEndLine,
			"diagnostics":    result.Diagnostics,
		},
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
