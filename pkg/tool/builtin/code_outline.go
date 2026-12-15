package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"m31labs.dev/buckley/pkg/overlay"
)

// CodeOutlineTool reads a live Canopy outline without indexing the repository.
type CodeOutlineTool struct{ canopyRunner }

func (t *CodeOutlineTool) Name() string { return "code_outline" }
func (t *CodeOutlineTool) Description() string {
	return "Inspect a live file's symbol outline before reading implementation bodies. Uses Canopy search outline without building or caching a repository index. Returns bounded preorder symbol rows with kind/name/owner, depth, global parent_index, and inclusive start_line/end_line for read_file. Check coverage.definition_kinds, tree_has_error, parse_stopped_early, decline_reason, query_truncated, and omissions: an absent symbol is not proof of absence. Follow next_cursor unchanged with the same path; edits invalidate cursors. Specialized tool available through discover_tools."
}
func (t *CodeOutlineTool) Parameters() ParameterSchema {
	return ParameterSchema{Type: "object", Properties: map[string]PropertySchema{
		"path":   {Type: "string", Description: "Literal source file inside the active workspace."},
		"limit":  {Type: "integer", Description: "Symbols per page, maximum 100.", Default: 40},
		"cursor": {Type: "string", Description: "Returned next_cursor, unchanged; omit for the first page."},
	}, Required: []string{"path"}, AdditionalProperties: false}
}
func (t *CodeOutlineTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}
func (t *CodeOutlineTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok || path == "" || len(path) > 4096 {
		return &Result{Error: "path must be a non-empty literal file path of at most 4096 bytes"}, nil
	}
	root := t.workDir
	if root == "" {
		var err error
		root, err = os.Getwd()
		if err != nil {
			return &Result{Error: err.Error()}, nil
		}
	}
	runDir := root
	abs, relative, err := resolveRelPath(root, path)
	if err != nil {
		// A file in a read root outline runs from that file's directory.
		var readErr error
		abs, readErr = t.resolveRead(path)
		if readErr != nil {
			return &Result{Error: readErr.Error()}, nil
		}
		if !t.inReadRoot(abs) {
			return &Result{Error: err.Error()}, nil
		}
		runDir, relative = filepath.Dir(abs), filepath.Base(abs)
	}
	if err := t.readDeniedError(abs); err != nil {
		return &Result{Error: err.Error()}, nil
	}
	limit := getIntParam(params, "limit", 40)
	if limit < 1 {
		limit = 40
	}
	limit = min(limit, 100)
	cursor, _ := params["cursor"].(string)
	if len(cursor) > 128 {
		return &Result{Error: "invalid outline cursor"}, nil
	}

	explicitCanopy := t.hasExplicitCanopyBin()
	if t.overlaySession != nil && !explicitCanopy {
		if hostPath, _, hErr := t.overlaySession.ResolveHostPath(relative); hErr == nil && hostPath != "" {
			return t.runInProcessOutline(hostPath, relative, limit, cursor), nil
		}
	}

	args := []string{"search", "outline", "--json", "--limit", strconv.Itoa(limit)}
	if cursor != "" {
		args = append(args, "--cursor", cursor)
	}
	args = append(args, "--", relative)
	output, truncated, err := t.runIn(ctx, runDir, args...)
	if err != nil {
		msg := err.Error()
		if !explicitCanopy && shouldFallbackToInProcessOutline(err, msg, abs) {
			return t.runInProcessOutline(abs, relative, limit, cursor), nil
		}
		if strings.Contains(msg, "unknown command") || strings.Contains(msg, "unknown flag: --json") {
			err = fmt.Errorf("code_outline requires Canopy with search outline support; update the Canopy CLI: %w", err)
		}
		return &Result{Error: err.Error()}, nil
	}
	if truncated {
		return &Result{Error: "Canopy outline exceeded the capture budget; reduce limit and retry"}, nil
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(output), &data); err != nil {
		return &Result{Error: "Canopy returned an invalid outline JSON response"}, nil
	}
	if data["format_version"] != float64(1) {
		return &Result{Error: "unsupported Canopy outline format; update the Canopy CLI"}, nil
	}
	rows, ok := data["symbols"].([]any)
	if !ok {
		return &Result{Error: "Canopy outline response is missing symbol rows"}, nil
	}
	// Uniform optional columns let TOON encode the symbols as a compact table.
	defaults := map[string]any{"owner": "", "name_truncated": false, "owner_truncated": false}
	columns := map[string]bool{}
	for _, value := range rows {
		row, ok := value.(map[string]any)
		if !ok {
			return &Result{Error: "Canopy outline response contains an invalid symbol row"}, nil
		}
		for key := range defaults {
			if _, present := row[key]; present {
				columns[key] = true
			}
		}
	}
	for _, value := range rows {
		row := value.(map[string]any)
		for key := range columns {
			if _, present := row[key]; !present {
				row[key] = defaults[key]
			}
		}
	}
	return &Result{Success: true, Data: data}, nil
}

const maxInProcessOutlineBytes = 4 << 20

func (r *canopyRunner) hasExplicitCanopyBin() bool {
	if r == nil {
		return false
	}
	if strings.TrimSpace(r.env["CANOPY_BIN"]) != "" {
		return true
	}
	return strings.TrimSpace(os.Getenv("CANOPY_BIN")) != ""
}

func shouldFallbackToInProcessOutline(err error, msg, absPath string) bool {
	if errors.Is(err, exec.ErrNotFound) || strings.Contains(strings.ToLower(msg), "not found") {
		return true
	}
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "unknown command") || strings.Contains(lower, "unknown flag: --json") {
		info, statErr := os.Stat(absPath)
		return statErr == nil && info.Mode().IsRegular()
	}
	return false
}

func (t *CodeOutlineTool) runInProcessOutline(absPath, relative string, limit int, cursor string) *Result {
	info, err := os.Stat(absPath)
	if err != nil {
		return &Result{Error: err.Error()}
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return &Result{Error: fmt.Sprintf("path %q is not a regular file", relative)}
	}
	if info.Size() > maxInProcessOutlineBytes {
		return &Result{Error: fmt.Sprintf("file %q exceeds %d byte outline limit", relative, maxInProcessOutlineBytes)}
	}
	raw, err := os.ReadFile(absPath)
	if err != nil {
		return &Result{Error: err.Error()}
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return &Result{Error: fmt.Sprintf("file %q appears to be binary", relative)}
	}
	data, err := overlay.OutlineBytes(relative, raw, limit, cursor)
	if err != nil {
		return &Result{Error: err.Error()}
	}
	return &Result{Success: true, Data: data}
}
