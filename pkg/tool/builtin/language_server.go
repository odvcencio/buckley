package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"go/token"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/language"
)

// LanguageServerTool uses the workspace's Go language server for semantic operations.
type LanguageServerTool struct{ workDirAware }

func (t *LanguageServerTool) Name() string { return "language_server" }

func (t *LanguageServerTool) Description() string {
	return "Ask gopls about a workspace Go file at a 1-based line and UTF-16 column. Code actions are suggestions only. Rename previews all affected files; repeat with apply=true and the returned digest and files to apply that exact change."
}

func (t *LanguageServerTool) Parameters() ParameterSchema {
	return ParameterSchema{Type: "object", Required: []string{"action", "path"}, Properties: map[string]PropertySchema{
		"action":   {Type: "string", Enum: []string{"definition", "references", "hover", "code_actions", "diagnostics", "rename"}},
		"path":     {Type: "string", Description: "Workspace-relative .go file"},
		"line":     {Type: "integer", Description: "1-based line, required except for diagnostics"},
		"column":   {Type: "integer", Description: "1-based UTF-16 column, required except for diagnostics"},
		"new_name": {Type: "string", Description: "New identifier for rename"},
		"apply":    {Type: "boolean", Default: false},
		"digest":   {Type: "string", Description: "Rename preview digest"},
		"files":    {Type: "array", Items: &PropertySchema{Type: "string"}, Description: "Exact file list returned by rename preview"},
	}}
}

func (t *LanguageServerTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *LanguageServerTool) Preview(params map[string]any) (*Result, error) {
	return t.execute(context.Background(), params, true)
}

func (t *LanguageServerTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	return t.execute(ctx, params, false)
}

func (t *LanguageServerTool) execute(parent context.Context, params map[string]any, preview bool) (*Result, error) {
	outer, stop := t.execContextWithParent(parent)
	defer stop()
	ctx, cancel := context.WithTimeout(outer, 30*time.Second)
	defer cancel()
	result, err := t.query(ctx, params, preview)
	if err != nil {
		return &Result{Error: err.Error()}, nil
	}
	return result, nil
}

func (t *LanguageServerTool) query(ctx context.Context, params map[string]any, preview bool) (*Result, error) {
	if t.currentOverlaySession() != nil {
		return nil, fmt.Errorf("language_server requires a live workspace, not a partial overlay")
	}
	root, err := filepath.Abs(t.currentWorkDir())
	if err != nil {
		return nil, err
	}
	root = evalSymlinksFallback(root)
	path, _ := params["path"].(string)
	abs, err := t.goFile(root, path)
	if err != nil {
		return nil, err
	}
	content, err := t.readMutationFile(abs)
	if err != nil {
		return nil, err
	}
	action, _ := params["action"].(string)
	name, _ := params["new_name"].(string)
	apply, _ := params["apply"].(bool)
	if (apply || preview) && action != "rename" {
		return nil, fmt.Errorf("only rename can be applied")
	}
	if action == "rename" && (!token.IsIdentifier(name) || name == "_") {
		return nil, fmt.Errorf("new_name must be a Go identifier")
	}
	var pos language.Position
	if action != "diagnostics" {
		line, err := positiveIntParameter("line", params["line"])
		if err != nil {
			return nil, err
		}
		column, err := positiveIntParameter("column", params["column"])
		if err != nil {
			return nil, err
		}
		pos = language.Position{Line: line - 1, Character: column - 1}
		if _, err := sourceLines(content).offset(pos); err != nil {
			return nil, err
		}
	}
	uri := language.FileURI(abs)
	client, diags, closeServer, err := openGoDocument(ctx, root, uri, content)
	if err != nil {
		return nil, err
	}
	defer closeServer()
	var data any
	switch action {
	case "definition":
		data, err = client.Definition(ctx, uri, pos)
	case "references":
		data, err = client.References(ctx, uri, pos)
	case "hover":
		data, err = client.Hover(ctx, uri, pos)
	case "code_actions":
		data, err = client.CodeActions(ctx, uri, language.Range{Start: pos, End: pos}, []language.Diagnostic{})
	case "diagnostics":
		select {
		case data = <-diags:
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for diagnostics: %w", ctx.Err())
		}
	case "rename":
		edits, err := client.Rename(ctx, uri, pos, name)
		if err != nil {
			return nil, err
		}
		return t.rename(ctx, root, abs, content, edits, params, preview)
	default:
		return nil, fmt.Errorf("unsupported language_server action %q", action)
	}
	if err != nil {
		return nil, err
	}
	return boundedToolData(action, data, t.currentMaxOutputBytes())
}

func boundedToolData(key string, data any, limit int) (*Result, error) {
	if limit <= 0 {
		limit = 64 << 10
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, fmt.Errorf("%s response exceeds %d byte output limit", key, limit)
	}
	return &Result{Success: true, Data: map[string]any{key: data}}, nil
}

func (t *LanguageServerTool) goFile(root, path string) (string, error) {
	abs, err := resolvePath(root, path)
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(abs, ".go") {
		return "", fmt.Errorf("language_server supports Go source files only")
	}
	if err := t.readDeniedError(abs); err != nil {
		return "", err
	}
	return abs, nil
}

// Each request owns the process and all of its diagnostics. A late result from
// another workspace or an older snapshot cannot enter the current response.
func openGoDocument(parent context.Context, root, uri, content string) (*language.Client, <-chan []language.Diagnostic, func(), error) {
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, "gopls", "serve")
	cmd.Dir = root
	cmd.Env = mergeEnv(nil, map[string]string{"GOPROXY": "off", "GONOPROXY": "none", "GOVCS": "*:off"})
	configureCommandCancellation(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = in.Close()
		return nil, nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, nil, nil, fmt.Errorf("start gopls: %w", err)
	}
	closeServer := func() { cancel(); _ = cmd.Wait() }
	client, err := language.New(ctx, in, out, language.FileURI(root))
	if err != nil {
		closeServer()
		return nil, nil, nil, fmt.Errorf("initialize gopls: %w", err)
	}
	diags := make(chan []language.Diagnostic, 1)
	client.SetDiagnosticHandler(func(d language.DiagnosticNotification) {
		if d.URI == uri {
			select {
			case diags <- d.Diagnostics:
			default:
			}
		}
	})
	if err := client.DidOpen(ctx, uri, "go", content); err != nil {
		closeServer()
		return nil, nil, nil, err
	}
	return client, diags, closeServer, nil
}
