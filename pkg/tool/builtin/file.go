package builtin

import (
	"context"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/agentcoord"
)

// ReadFileTool reads a file from disk
type ReadFileTool struct {
	workDirAware
	sourceScope         *agentcoord.SourceScope
	outsideWorkDirReads bool
	editorRead          func(context.Context, string) (string, error)
}

// SetOutsideWorkDirReads enables host reads for an explicitly unrestricted
// session. Source scopes and denied paths still apply.
func (t *ReadFileTool) SetOutsideWorkDirReads(allowed bool, deniedPaths []string) {
	t.outsideWorkDirReads = allowed
	t.deniedReadPaths = append([]string(nil), deniedPaths...)
}

func (t *ReadFileTool) resolveReadPath(path string) (string, error) {
	if !t.outsideWorkDirReads || t.sourceScope != nil {
		if t.sourceScope != nil {
			abs, err := resolvePath(t.workDir, path)
			if err == nil {
				err = t.readDeniedError(abs)
			}
			if err != nil {
				return "", err
			}
			return abs, nil
		}
		return t.resolveRead(path)
	}
	if path == "" {
		return "", fmt.Errorf("path cannot be empty")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(t.workDir, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("invalid path: %w", err)
	}
	if err := t.readDeniedError(abs); err != nil {
		return "", err
	}
	return abs, nil
}

// SetSourceScope validates and installs a deep copy of the scope. A nil scope
// restores unconstrained behavior.
func (t *ReadFileTool) SetSourceScope(scope *agentcoord.SourceScope) error {
	if err := agentcoord.ValidateSourceScope(scope); err != nil {
		return err
	}
	t.sourceScope = agentcoord.CloneSourceScope(scope)
	return nil
}

// sourceFileForPath matches a raw request path against the tool's source
// scope. A nil scope returns nil (unconstrained); undeclared paths fail.
func (t *ReadFileTool) sourceFileForPath(raw string) (*agentcoord.SourceFile, error) {
	if t.sourceScope == nil {
		return nil, nil
	}
	if strings.TrimSpace(t.workDir) == "" {
		return nil, fmt.Errorf("source scope requires a working directory")
	}
	if raw == "" || strings.TrimSpace(raw) != raw {
		return nil, fmt.Errorf("source path must be nonempty without leading or trailing whitespace")
	}
	base, err := filepath.Abs(t.workDir)
	if err != nil {
		return nil, err
	}
	candidate := filepath.Clean(raw)
	if !filepath.IsAbs(raw) {
		candidate = filepath.Join(base, raw)
	}
	for _, f := range t.sourceScope.Files {
		if candidate == filepath.Join(base, f.Path) {
			declared := f
			return &declared, nil
		}
	}
	return nil, fmt.Errorf("file %q is not declared in the source scope", raw)
}

// sourceScopePageParams rejects reads outside the declared range and supplies
// bounded defaults without mutating the caller's parameters.
func sourceScopePageParams(params map[string]any, selected *agentcoord.SourceFile) (map[string]any, error) {
	if selected == nil || (selected.StartLine == 0 && selected.EndLine == 0) {
		return params, nil
	}
	out := maps.Clone(params)
	for _, selector := range []struct {
		name     string
		fallback int
	}{{"start_line", selected.StartLine}, {"end_line", selected.EndLine}} {
		line := selector.fallback
		if value, present := params[selector.name]; present {
			parsed, err := positiveIntParameter(selector.name, value)
			if err != nil {
				return nil, err
			}
			line = parsed
		}
		if line < selected.StartLine || line > selected.EndLine {
			return nil, fmt.Errorf("%s %d is outside the declared range [%d, %d] for %q", selector.name, line, selected.StartLine, selected.EndLine, selected.Path)
		}
		out[selector.name] = line
	}
	return out, nil
}

func (t *ReadFileTool) Name() string {
	return "read_file"
}

func (t *ReadFileTool) Description() string {
	return "Read file contents in bounded, 1-indexed line pages. Use anchor to start at a unique literal matching line in a known file. Pages stop at the line or byte budget; use next_start_line from the result to continue. The content field is serialized file text: decode string escapes once before editing. Use page.snapshot with edit_file to replace an inclusive line range. Wrapper fields and optional line-number prefixes are not file bytes."
}

func (t *ReadFileTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "Path to the file to read",
			},
			"start_line": {
				Type:        "number",
				Description: "First line to return (1-indexed, defaults to 1)",
			},
			"end_line": {
				Type:        "number",
				Description: "Last requested line (1-indexed, inclusive; defaults to start_line + 99). Pages return at most 100 lines and may stop earlier at the byte budget; follow next_start_line.",
			},
			"anchor": {
				Type:        "string",
				Description: "Literal, case-sensitive single-line substring selecting a UNIQUE matching line in the file; mutually exclusive with start_line/end_line. Returns the same 100-line page limit starting at the matched line.",
			},
			"line_numbers": {
				Type:        "boolean",
				Description: "Display-only line-number prefixes (default false). Model content remains raw; page.start_line/end_line provide the absolute range.",
			},
		},
		Required: []string{"path"},
	}
}

func (t *ReadFileTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *ReadFileTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok {
		return &Result{
			Success: false,
			Error:   "path parameter must be a string",
		}, nil
	}

	if t.sourceScope == nil {
		// Source-scoped reads stay strict; ordinary reads tolerate placeholders.
		params = normalizeReadFileParams(params)
	}
	selected, err := t.sourceFileForPath(path)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	absPath, err := t.resolveReadPath(path)
	if err != nil {
		result := readFileFailure("file_access", fmt.Sprintf("%s: %v; use find_files for paths within the allowed workspace %s", path, err, t.workDir))
		if selected != nil {
			result.Data = nil
		}
		return result, nil
	}

	snapshotLimit := t.maxFileSizeBytes
	if snapshotLimit <= 0 {
		snapshotLimit = defaultReadFileSnapshotBytes
	}
	contentStr, size, exceeded, err := t.readSnapshot(ctx, absPath, snapshotLimit)
	if err != nil {
		kind := "file_access"
		if os.IsNotExist(err) {
			kind = "file_not_found"
		}
		return readFileFailure(kind, fmt.Sprintf("cannot read %s: %v; paths are relative to %s; use find_files to locate the file", absPath, err, t.workDir)), nil
	}
	if exceeded {
		if selected != nil {
			if size > snapshotLimit {
				return readFileFailure("file_too_large", fmt.Sprintf("%s has %d bytes (snapshot limit %d); select a smaller source file", absPath, size, snapshotLimit)), nil
			}
			return readFileFailure("file_too_large", fmt.Sprintf("%s exceeds snapshot limit %d; select a smaller source file", absPath, snapshotLimit)), nil
		}
		return t.readLargeFilePage(absPath, params, size, snapshotLimit)
	}

	if strings.IndexByte(contentStr, 0) >= 0 {
		return readFileFailure("binary_file", fmt.Sprintf("%s contains NUL bytes; use a format-specific tool or a bounded hex dump through run_shell", absPath)), nil
	}
	totalLines := strings.Count(contentStr, "\n")
	if contentStr != "" && !strings.HasSuffix(contentStr, "\n") {
		totalLines++
	}
	if _, hasAnchor := params["anchor"]; hasAnchor {
		_, hasStart := params["start_line"]
		_, hasEnd := params["end_line"]
		if hasStart || hasEnd {
			if t.sourceScope != nil {
				return &Result{Success: false, Error: "anchor is mutually exclusive with start_line/end_line; omit anchor for an explicit start_line/end_line range, or omit both line selectors for an anchor read"}, nil
			}
		}
		if (hasStart || hasEnd) && t.sourceScope == nil {
			// Models often send both selectors. An explicit line range is
			// unambiguous, so honor it and ignore the anchor instead of failing.
			params = maps.Clone(params)
			delete(params, "anchor")
		}
	}
	if anchorValue, hasAnchor := params["anchor"]; hasAnchor {
		anchor, ok := anchorValue.(string)
		if !ok {
			return &Result{Success: false, Error: "anchor parameter must be a string"}, nil
		}
		if strings.TrimSpace(anchor) == "" {
			return &Result{Success: false, Error: "anchor must contain non-whitespace characters"}, nil
		}
		if len(anchor) > 256 {
			return &Result{Success: false, Error: fmt.Sprintf("anchor must be at most 256 bytes (got %d)", len(anchor))}, nil
		}
		if strings.ContainsAny(anchor, "\n\r") {
			return &Result{Success: false, Error: "anchor must not contain newline characters"}, nil
		}
		var matches []int
		total := 0
		lineNumber := 0
		for line := range strings.SplitSeq(contentStr, "\n") {
			lineNumber++
			if selected != nil && selected.StartLine > 0 && (lineNumber < selected.StartLine || lineNumber > selected.EndLine) {
				continue
			}
			if strings.Contains(line, anchor) {
				total++
				if len(matches) < 8 {
					matches = append(matches, lineNumber)
				}
			}
		}
		switch total {
		case 0:
			return &Result{Success: false, Error: fmt.Sprintf("anchor %q not found in %s", anchor, path)}, nil
		case 1:
			params = maps.Clone(params)
			params["start_line"] = matches[0]
		default:
			return &Result{Success: false, Error: fmt.Sprintf("anchor %q matched %d lines (%v); omit anchor for start_line/end_line, or use a unique anchor", anchor, total, matches)}, nil
		}
	}
	params, err = sourceScopePageParams(params, selected)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	startLine, endLine, explicitPage, err := readFilePage(params, totalLines)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	numbered := false
	if value, ok := params["line_numbers"]; ok {
		typed, isBool := value.(bool)
		if !isBool {
			return &Result{Success: false, Error: "line_numbers parameter must be a boolean"}, nil
		}
		numbered = typed
	}

	pageLines := make([]string, 0, endLine-startLine+1)
	pageBytes := 0
	if endLine >= startLine {
		lineNumber := 0
		for line := range strings.SplitSeq(contentStr, "\n") {
			lineNumber++
			if lineNumber < startLine {
				continue
			}
			if len(pageLines) > 0 && pageBytes+len(line)+1 > DefaultReadFilePageBytes {
				endLine = lineNumber - 1
				break
			}
			pageLines = append(pageLines, line)
			pageBytes += len(line) + 1
			if lineNumber == endLine {
				break
			}
		}
	}
	pageContent := strings.Join(pageLines, "\n")
	if numbered {
		var sb strings.Builder
		for i, line := range pageLines {
			if i > 0 {
				sb.WriteByte('\n')
			}
			fmt.Fprintf(&sb, "%d: %s", startLine+i, line)
		}
		pageContent = sb.String()
	}
	hasMore := endLine < totalLines
	if selected != nil && selected.EndLine > 0 {
		hasMore = hasMore && endLine < selected.EndLine
	}
	page := map[string]any{
		"start_line":  startLine,
		"end_line":    endLine,
		"total_lines": totalLines,
		"has_more":    hasMore,
	}
	if hasMore {
		page["next_start_line"] = endLine + 1
	}
	if selected == nil {
		page["snapshot"] = FileSnapshotTag(contentStr)
	}
	shouldAbridge := selected != nil || explicitPage || hasMore || numbered

	result := &Result{
		Success: true,
		Data: map[string]any{
			"path":    absPath,
			"content": contentStr, // Full content remains available to non-model callers.
			"size":    len(contentStr),
			"page":    page,
		},
		ShouldAbridge: shouldAbridge,
	}

	if shouldAbridge {
		preview := fmt.Sprintf("Read %s (lines %d-%d of %d, %d bytes)", filepath.Base(absPath), startLine, endLine, totalLines, len(contentStr))
		if hasMore {
			preview += fmt.Sprintf("; continue with start_line=%d", endLine+1)
		}
		result.DisplayData = map[string]any{
			"path":    absPath,
			"content": pageContent,
			"size":    len(contentStr),
			"page":    page,
			"preview": preview,
		}
		if numbered {
			result.DisplayData["line_numbers"] = true
		}
	}

	return result, nil
}

const readFilePageLines = 100

// DefaultReadFilePageBytes bounds multi-line pages before model encoding.
// A single line may exceed this target; shared output and line limits still apply.
const DefaultReadFilePageBytes = 16 << 10

// normalizeReadFileParams drops placeholder values that models send for unused
// optional arguments: an empty anchor, zero or negative line numbers, and null
// values. It returns a copy and never mutates the caller's map.
func normalizeReadFileParams(params map[string]any) map[string]any {
	out := maps.Clone(params)
	if out == nil {
		return params
	}
	for _, key := range []string{"anchor", "start_line", "end_line"} {
		value, ok := out[key]
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case nil:
			delete(out, key)
		case string:
			if key == "anchor" && strings.TrimSpace(typed) == "" {
				delete(out, key)
			}
		case float64:
			if typed == 0 {
				delete(out, key)
			}
		case int:
			if typed == 0 {
				delete(out, key)
			}
		case int64:
			if typed == 0 {
				delete(out, key)
			}
		}
	}
	return out
}

func readFilePage(params map[string]any, totalLines int) (startLine, endLine int, explicitPage bool, err error) {
	startLine = 1
	if value, ok := params["start_line"]; ok {
		explicitPage = true
		startLine, err = positiveIntParameter("start_line", value)
		if err != nil {
			return 0, 0, false, err
		}
	}

	pageEnd := startLine + min(readFilePageLines-1, math.MaxInt-startLine)
	endLine = pageEnd
	if value, ok := params["end_line"]; ok {
		explicitPage = true
		endLine, err = positiveIntParameter("end_line", value)
		if err != nil {
			return 0, 0, false, err
		}
		if endLine > pageEnd {
			endLine = pageEnd
		}
	}
	if endLine < startLine {
		return 0, 0, false, fmt.Errorf("end_line must be greater than or equal to start_line")
	}
	if totalLines == 0 {
		if startLine != 1 {
			return 0, 0, false, fmt.Errorf("start_line %d exceeds empty file", startLine)
		}
		return 1, 0, explicitPage, nil
	}
	if startLine > totalLines {
		return 0, 0, false, fmt.Errorf("start_line %d exceeds file length of %d lines", startLine, totalLines)
	}
	if endLine > totalLines {
		endLine = totalLines
	}
	return startLine, endLine, explicitPage, nil
}

// WriteFileTool writes content to a file
type WriteFileTool struct {
	workDirAware
	editorWrite func(context.Context, string, string) error
}

func (t *WriteFileTool) Name() string {
	return "write_file"
}

func (t *WriteFileTool) Description() string {
	return "Write or create a file with the given content. Creates parent directories. Shows a compact summary, not the content."
}

func (t *WriteFileTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "Path to the file to write",
			},
			"content": {
				Type:        "string",
				Description: "Content to write to the file",
			},
		},
		Required: []string{"path", "content"},
	}
}

func (t *WriteFileTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *WriteFileTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok {
		return &Result{
			Success: false,
			Error:   "path parameter must be a string",
		}, nil
	}

	content, ok := params["content"].(string)
	if !ok {
		return &Result{
			Success: false,
			Error:   "content parameter must be a string",
		}, nil
	}

	if int64(len(content)) > t.mutationFileLimit() {
		return &Result{
			Success: false,
			Error:   fmt.Sprintf("content too large: %d bytes (max %d)", len(content), t.mutationFileLimit()),
		}, nil
	}

	absPath, err := t.resolveOverlayWritePath(path)
	if err != nil {
		return &Result{
			Success: false,
			Error:   err.Error(),
		}, nil
	}

	if t.previewMutation {
		before, err := t.readMutationFile(absPath)
		exists := !os.IsNotExist(err)
		if err != nil && exists {
			return &Result{Error: fmt.Sprintf("failed to preview file: %v", err)}, nil
		}
		return t.mutationPreview(absPath, before, content, exists)
	}

	var unlockOnce func()
	if t.editGuard != nil {
		unlock, err := t.editGuard.LockEdit(absPath)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		unlockOnce = sync.OnceFunc(func() { _ = unlock() })
		defer unlockOnce()
		if err := t.editGuard.ValidateEdit(absPath, "", ""); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
	}

	// Check existence independently of readability so an existing file that
	// is writable but not readable is still reported as modified. Treat any
	// stat error other than not-exist as existing/unknown; do not silently
	// label an uncertain target as newly created.
	fileExists := true
	if _, statErr := os.Stat(absPath); statErr != nil && os.IsNotExist(statErr) {
		fileExists = false
	}

	if err := t.writeContent(ctx, absPath, content); err != nil {
		return &Result{
			Success: false,
			Error:   fmt.Sprintf("failed to write file: %v", err),
		}, nil
	}

	lineCount := strings.Count(content, "\n") + 1
	isNew := !fileExists

	result := &Result{
		Success: true,
		Data: map[string]any{
			"path": absPath,
			"size": len(content),
		},
		ShouldAbridge: true,
	}

	// Show compact summary in conversation
	summary := fmt.Sprintf("✓ Wrote %s (%d lines, %d bytes)", filepath.Base(absPath), lineCount, len(content))
	if isNew {
		summary = fmt.Sprintf("✓ Created %s (%d lines, %d bytes)", filepath.Base(absPath), lineCount, len(content))
	}

	result.DisplayData = map[string]any{
		"path":    absPath,
		"size":    len(content),
		"summary": summary,
		"lines":   lineCount,
		"is_new":  isNew,
	}

	if unlockOnce != nil {
		unlockOnce()
	}
	attachPostEditDiagnostics(result, absPath)
	return result, nil
}

// PatchFileTool applies a unified diff patch to the repository
type PatchFileTool struct{ workDirAware }

const DefaultPatchOutputBytes = 4 << 10
const maxPatchBytes = 10 << 20

func (t *PatchFileTool) Name() string {
	return "apply_patch"
}

func (t *PatchFileTool) Description() string {
	return "Apply a standard unified diff with ---/+++ file headers and counted @@ hunks. Or use *** Begin Patch with Add, Update, Delete File and Move to directives. Keep patches small and read current lines before editing. Command diagnostics are bounded; truncated output reports its full byte count."
}

func (t *PatchFileTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"patch": {
				Type:        "string",
				Description: "Use *** Begin Patch\n*** Update File: path/to/file\n@@\n-old line\n+new line\n*** End Patch with exact, unique context and no strip. Or use a standard unified diff, for example:\n--- path/to/file\n+++ path/to/file\n@@ -1 +1 @@\n-old line\n+new line\nUse --- /dev/null when adding a file, and count every line in each hunk. For a/ and b/ path prefixes, set strip to 1.",
			},
			"strip": {
				Type:        "integer",
				Description: "Number of leading path components to strip when applying (patch -pN). When omitted, Buckley infers -p1 only for safe git-style a/ and b/ file headers; all other patches use -p0. An explicit value always takes precedence.",
			},
		},
		Required: []string{"patch"},
	}
}

func (t *PatchFileTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *PatchFileTool) ExecuteWithContext(parent context.Context, params map[string]any) (*Result, error) {
	rawPatch, ok := params["patch"].(string)
	if !ok || strings.TrimSpace(rawPatch) == "" {
		return &Result{
			Success: false,
			Error:   "patch parameter must be a non-empty string",
		}, nil
	}

	if len(rawPatch) > maxPatchBytes {
		return &Result{
			Success: false,
			Error:   fmt.Sprintf("patch too large: %d bytes (max %d)", len(rawPatch), maxPatchBytes),
		}, nil
	}

	if strings.HasPrefix(rawPatch, "*** Begin Patch") {
		if strip, ok := params["strip"]; ok && strip != 0 && strip != float64(0) && strip != "0" {
			return &Result{Error: "Begin Patch paths require strip=0"}, nil
		}
		ctx, cancel := t.execContextWithParent(parent)
		defer cancel()
		return t.applyBeginPatch(ctx, rawPatch)
	}
	files, err := parseUnifiedPatch(rawPatch, t.maxFileSizeBytes > 0)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	if !strings.HasSuffix(rawPatch, "\n") {
		rawPatch += "\n"
	}

	strip := inferPatchStrip(files)
	if v, exists := params["strip"]; exists {
		var parsedStrip int
		var err error
		switch value := v.(type) {
		case float64:
			if math.IsNaN(value) || math.IsInf(value, 0) || value != math.Trunc(value) {
				return &Result{
					Success: false,
					Error:   "strip parameter must be an integer",
				}, nil
			}
			parsedStrip = int(value)
		case int:
			parsedStrip = value
		case string:
			if strings.TrimSpace(value) == "" {
				parsedStrip = 0
			} else {
				parsedStrip, err = strconv.Atoi(value)
				if err != nil {
					return &Result{
						Success: false,
						Error:   fmt.Sprintf("strip parameter must be an integer: %v", err),
					}, nil
				}
			}
		default:
			return &Result{
				Success: false,
				Error:   "strip parameter must be an integer",
			}, nil
		}

		if parsedStrip < 0 {
			return &Result{
				Success: false,
				Error:   "strip parameter cannot be negative",
			}, nil
		}
		strip = parsedStrip
	}
	if err := validatePatchTargets(t.workDir, files, strip); err != nil {
		return &Result{
			Success: false,
			Error:   err.Error(),
		}, nil
	}

	env := mergeEnv(os.Environ(), t.env)
	if err := t.checkPatchFileBudget(files, strip, env); err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	ctx, cancel := t.execContextWithParent(parent)
	defer cancel()

	outputLimit := DefaultPatchOutputBytes
	if t.maxOutputBytes > 0 {
		outputLimit = min(outputLimit, t.maxOutputBytes)
	}
	runPatch := func(dryRun bool) *Result {
		args := []string{
			fmt.Sprintf("-p%d", strip),
			"-N",
			"-s",
			"--batch",
			"--no-backup-if-mismatch",
			"-r", "-",
		}
		if t.maxFileSizeBytes > 0 {
			args = append(args, "--get=0")
		}
		if dryRun {
			args = append(args, "--dry-run")
		}

		execBin := "patch"
		execArgs := args
		execDir := strings.TrimSpace(t.workDir)
		if t.overlaySession != nil {
			execBin, execArgs, execDir = t.overlaySession.WrapCommand("patch", args)
		}
		cmd := exec.CommandContext(ctx, execBin, execArgs...)
		if execDir != "" {
			cmd.Dir = execDir
		}
		cmd.Env = env
		cmd.Stdin = strings.NewReader(rawPatch)
		configureCommandCancellation(cmd)
		defer func() {
			if cmd.Process != nil {
				_ = cmd.Cancel()
			}
		}()
		output := newLimitedBuffer(outputLimit)
		cmd.Stdout, cmd.Stderr = output, output
		err := cmd.Run()
		text := strings.ToValidUTF8(strings.TrimSpace(output.String()), "�")
		truncated := output.Truncated() || len(text) > outputLimit
		if truncated {
			keep := min(len(text), outputLimit)
			for keep > 0 && !utf8.ValidString(text[:keep]) {
				keep--
			}
			text = text[:keep] + fmt.Sprintf("\n... (patch output truncated, %d bytes total)", output.TotalBytes())
		}
		result := &Result{Success: err == nil && ctx.Err() == nil, Data: map[string]any{"strip": strip}}
		if truncated {
			result.Data["output_truncated"] = true
			result.Data["output_bytes"] = output.TotalBytes()
		}
		if ctx.Err() != nil {
			result.Error = fmt.Sprintf("patch command canceled: %v\n%s", ctx.Err(), text)
		} else if err != nil {
			result.Error = fmt.Sprintf("patch command failed: %v\n%s", err, text)
		} else {
			result.Data["message"] = text
		}
		return result
	}

	if result := runPatch(true); !result.Success {
		return result, nil
	}

	if err := t.checkPatchFileBudget(files, strip, env); err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	if t.editGuard != nil {
		locker, ok := t.editGuard.(interface {
			LockFiles([]string) (func() error, error)
		})
		if !ok {
			return &Result{Success: false, Error: "edit guard does not support locking multiple files"}, nil
		}
		var lockPaths []string
		seen := make(map[string]bool)
		for _, file := range files {
			for _, candidate := range []string{file.oldPath, file.newPath, file.indexPath} {
				if candidate == "" || candidate == "/dev/null" {
					continue
				}
				stripped, ok := patchPathAfterStrip(candidate, strip)
				if !ok {
					return &Result{Success: false, Error: "patch contains an unsafe file path"}, nil
				}
				resolved, err := t.resolveOverlayWritePath(filepath.FromSlash(stripped))
				if err != nil {
					return &Result{Success: false, Error: err.Error()}, nil
				}
				if !seen[resolved] {
					seen[resolved] = true
					lockPaths = append(lockPaths, resolved)
				}
			}
		}
		unlock, err := locker.LockFiles(lockPaths)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		defer func() { _ = unlock() }()
	}

	return runPatch(false), nil
}

func inferPatchStrip(files []unifiedPatchFile) int {
	seenPatchPath := false
	for _, file := range files {
		for _, path := range []string{file.oldPath, file.newPath} {
			if path == "/dev/null" {
				continue
			}
			seenPatchPath = true
			if !strings.HasPrefix(path, "a/") && !strings.HasPrefix(path, "b/") {
				return 0
			}
			stripped := strings.TrimPrefix(strings.TrimPrefix(path, "a/"), "b/")
			if !safeRelativePatchPath(stripped) {
				return 0
			}
		}
	}
	if seenPatchPath {
		return 1
	}
	return 0
}

func safeRelativePatchPath(path string) bool {
	if path == "" || path != strings.TrimSpace(path) || strings.ContainsRune(path, '\x00') || strings.ContainsRune(path, '\\') || strings.HasPrefix(path, "/") || looksLikeWindowsAbsolutePath(path) {
		return false
	}
	cleaned := pathpkg.Clean(path)
	return cleaned != "." && cleaned != ".." && !strings.HasPrefix(cleaned, "../")
}

func looksLikeWindowsAbsolutePath(path string) bool {
	return len(path) >= 2 && ((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')) && path[1] == ':'
}

func validatePatchTargets(workDir string, files []unifiedPatchFile, strip int) error {
	base := strings.TrimSpace(workDir)
	if base == "" {
		var err error
		base, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("resolve patch workdir: %w", err)
		}
	}
	for _, file := range files {
		for _, path := range []string{file.oldPath, file.newPath} {
			if path == "/dev/null" {
				continue
			}
			path, ok := patchPathAfterStrip(path, strip)
			if !ok {
				return fmt.Errorf("patch contains an unsafe file path")
			}
			if _, err := resolvePath(base, filepath.FromSlash(path)); err != nil {
				return fmt.Errorf("patch target is outside the workdir: %w", err)
			}
		}
	}
	return nil
}

func patchPathAfterStrip(path string, strip int) (string, bool) {
	if !safeRelativePatchPath(path) || strip < 0 {
		return "", false
	}
	parts := strings.Split(path, "/")
	if strip >= len(parts) {
		return "", false
	}
	stripped := strings.Join(parts[strip:], "/")
	if !safeRelativePatchPath(stripped) {
		return "", false
	}
	return stripped, true
}

// FindFilesTool finds files matching a pattern
type FindFilesTool struct{ workDirAware }

func (t *FindFilesTool) Name() string {
	return "find_files"
}

func (t *FindFilesTool) Description() string {
	return "Find files recursively with repository-relative globs and bounded pages, skipping dependency and build-output directories. Use next_offset until absent to exhaust a large result set."
}

func (t *FindFilesTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"pattern": {
				Type:        "string",
				Description: "Glob pattern to match files (e.g., '*.go', 'src/**/*.ts')",
			},
			"base_path": {
				Type:        "string",
				Description: "Base directory to search from (default: current directory)",
				Default:     ".",
			},
			"offset": {
				Type:        "integer",
				Description: "Zero-based match offset for paging large result sets (default 0)",
				Default:     0,
			},
			"limit": {
				Type:        "integer",
				Description: "Maximum matches returned to the model per page (default 200, max 1000)",
				Default:     200,
			},
		},
		Required: []string{"pattern"},
	}
}

func (t *FindFilesTool) Execute(params map[string]any) (*Result, error) {
	pattern, ok := params["pattern"].(string)
	if !ok || pattern == "" {
		return &Result{
			Success: false,
			Error:   "pattern parameter must be a non-empty string",
		}, nil
	}

	basePath := "."
	if bp, ok := params["base_path"].(string); ok && bp != "" {
		basePath = bp
	}
	offset := parseInt(params["offset"], 0)
	limit := parseInt(params["limit"], 200)
	if offset < 0 {
		return &Result{Success: false, Error: "offset must not be negative"}, nil
	}
	if limit <= 0 || limit > 1000 {
		return &Result{Success: false, Error: "limit must be between 1 and 1000"}, nil
	}

	absBasePath, err := t.resolveRead(basePath)
	if err != nil {
		return &Result{
			Success: false,
			Error:   err.Error(),
		}, nil
	}
	baseInfo, err := os.Stat(absBasePath)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("failed to inspect base path: %v", err)}, nil
	}
	if !baseInfo.IsDir() {
		return &Result{Success: false, Error: fmt.Sprintf("base path is not a directory: %s", basePath)}, nil
	}
	expandedPatterns, err := expandFindFilesPatterns(pattern)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("invalid glob pattern: %v", err)}, nil
	}
	patterns := compileFindFilesPatterns(expandedPatterns)

	matches := make([]string, 0, limit)
	matchCount := 0
	err = filepath.WalkDir(absBasePath, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if t.readRootEntryHidden(path) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if shouldSkipFindFilesDir(path, absBasePath) {
				return filepath.SkipDir
			}
			return nil
		}

		relPath, err := filepath.Rel(absBasePath, path)
		if err != nil {
			return nil
		}

		relPath = filepath.ToSlash(relPath)
		if matchesFindFilesPattern(patterns, relPath) {
			// WalkDir visits entries in lexical order, so retain only this page
			// instead of materializing and sorting the repository-wide corpus.
			if matchCount >= offset && len(matches) < limit {
				matches = append(matches, relPath)
			}
			matchCount++
		}

		return nil
	})

	if err != nil {
		return &Result{
			Success: false,
			Error:   fmt.Sprintf("failed to search files: %v", err),
		}, nil
	}
	pageStart := offset
	pageEnd := pageStart + len(matches)
	data := map[string]any{
		"pattern": pattern,
		"matches": matches,
		"count":   matchCount,
		"offset":  pageStart,
		"limit":   limit,
		"summary": pagedFindFilesSummary(pattern, matchCount, pageStart, pageEnd),
	}
	if offset+len(matches) < matchCount {
		data["next_offset"] = offset + len(matches)
	}
	return &Result{Success: true, Data: data}, nil
}

func pagedFindFilesSummary(pattern string, count, start, end int) string {
	if end <= start {
		return fmt.Sprintf("Found %d files matching %q (no records at offset %d)", count, pattern, start)
	}
	return fmt.Sprintf("Found %d files matching %q (showing %d-%d)", count, pattern, start+1, end)
}

const maxFindFilesPatternExpansions = 64

// expandFindFilesPatterns adds the small brace-alternation surface models
// commonly use for repository inventories (for example **/*.{go,rs,ts}).
// Expansion is bounded so a tool argument cannot create unbounded matching
// work. Each expanded pattern is validated before the filesystem walk.
func expandFindFilesPatterns(pattern string) ([]string, error) {
	pattern = filepath.ToSlash(strings.TrimSpace(pattern))
	pattern = strings.TrimPrefix(pattern, "./")
	if pattern == "" {
		return nil, fmt.Errorf("pattern is empty")
	}

	patterns := []string{pattern}
	for {
		expanded := false
		next := make([]string, 0, len(patterns))
		for _, candidate := range patterns {
			open := strings.IndexByte(candidate, '{')
			if open < 0 {
				next = append(next, candidate)
				continue
			}
			closeOffset := strings.IndexByte(candidate[open+1:], '}')
			if closeOffset < 0 {
				return nil, fmt.Errorf("unclosed brace")
			}
			closeIndex := open + 1 + closeOffset
			choices := strings.Split(candidate[open+1:closeIndex], ",")
			if len(choices) < 2 {
				return nil, fmt.Errorf("brace expression must contain alternatives")
			}
			for _, choice := range choices {
				choice = strings.TrimSpace(choice)
				if choice == "" {
					return nil, fmt.Errorf("brace expression contains an empty alternative")
				}
				next = append(next, candidate[:open]+choice+candidate[closeIndex+1:])
				if len(next) > maxFindFilesPatternExpansions {
					return nil, fmt.Errorf("brace expansion exceeds %d patterns", maxFindFilesPatternExpansions)
				}
			}
			expanded = true
		}
		patterns = next
		if !expanded {
			break
		}
	}

	for _, candidate := range patterns {
		segments := strings.Split(candidate, "/")
		for _, segment := range segments {
			if segment == "**" {
				continue
			}
			if _, err := pathpkg.Match(segment, "probe"); err != nil {
				return nil, err
			}
		}
	}
	return patterns, nil
}

type findFilesPattern struct {
	basename string
	segments []string
}

func compileFindFilesPatterns(patterns []string) []findFilesPattern {
	compiled := make([]findFilesPattern, 0, len(patterns))
	for _, pattern := range patterns {
		if !strings.Contains(pattern, "/") {
			compiled = append(compiled, findFilesPattern{basename: pattern})
			continue
		}
		compiled = append(compiled, findFilesPattern{segments: strings.Split(pattern, "/")})
	}
	return compiled
}

func matchesFindFilesPattern(patterns []findFilesPattern, relPath string) bool {
	relPath = filepath.ToSlash(strings.TrimPrefix(relPath, "./"))
	base := pathpkg.Base(relPath)
	var pathSegments []string
	for _, pattern := range patterns {
		if pattern.basename != "" {
			matched, _ := pathpkg.Match(pattern.basename, base)
			if matched {
				return true
			}
			continue
		}
		if pathSegments == nil {
			pathSegments = strings.Split(relPath, "/")
		}
		if matchFindFilesSegments(pattern.segments, pathSegments) {
			return true
		}
	}
	return false
}

func matchFindFilesSegments(pattern, name []string) bool {
	doubleStars := 0
	for _, segment := range pattern {
		if segment == "**" {
			doubleStars++
		}
	}
	if doubleStars <= 1 {
		return matchFindFilesSegmentsLinear(pattern, name)
	}

	type state struct{ pattern, name int }
	stateCapacity := (len(pattern) + 1) * (len(name) + 1)
	memo := make(map[state]bool, stateCapacity)
	seen := make(map[state]bool, stateCapacity)
	var match func(int, int) bool
	match = func(patternIndex, nameIndex int) bool {
		key := state{pattern: patternIndex, name: nameIndex}
		if seen[key] {
			return memo[key]
		}
		seen[key] = true

		matched := false
		switch {
		case patternIndex == len(pattern):
			matched = nameIndex == len(name)
		case pattern[patternIndex] == "**":
			matched = match(patternIndex+1, nameIndex) ||
				(nameIndex < len(name) && match(patternIndex, nameIndex+1))
		case nameIndex < len(name):
			segmentMatched, err := pathpkg.Match(pattern[patternIndex], name[nameIndex])
			matched = err == nil && segmentMatched && match(patternIndex+1, nameIndex+1)
		}
		memo[key] = matched
		return matched
	}
	return match(0, 0)
}

// A single ** has no overlapping wildcard states, which makes this common
// repository pattern linear without allocating a memo table for every file.
func matchFindFilesSegmentsLinear(pattern, name []string) bool {
	if len(pattern) == 0 {
		return len(name) == 0
	}
	if pattern[0] == "**" {
		for offset := 0; offset <= len(name); offset++ {
			if matchFindFilesSegmentsLinear(pattern[1:], name[offset:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	matched, err := pathpkg.Match(pattern[0], name[0])
	return err == nil && matched && matchFindFilesSegmentsLinear(pattern[1:], name[1:])
}

func shouldSkipFindFilesDir(path, base string) bool {
	name := filepath.Base(path)
	if path == base {
		return false
	}
	switch name {
	case ".git", ".hg", ".svn",
		"node_modules", "bower_components",
		"target", ".next", ".nuxt", ".turbo", ".cache",
		"dist", "coverage",
		".venv", "venv", "__pycache__":
		return true
	default:
		return false
	}
}

// FileExistsTool checks if a file exists
type FileExistsTool struct{ workDirAware }

func (t *FileExistsTool) Name() string {
	return "file_exists"
}

func (t *FileExistsTool) Description() string {
	return "Check if a file or directory exists and get its metadata: name, size, type, permissions, mtime."
}

func (t *FileExistsTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "Path to check for existence",
			},
		},
		Required: []string{"path"},
	}
}

func (t *FileExistsTool) Execute(params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok || path == "" {
		return &Result{
			Success: false,
			Error:   "path parameter must be a non-empty string",
		}, nil
	}

	absPath, err := t.resolveRead(path)
	if err != nil {
		return &Result{
			Success: false,
			Error:   err.Error(),
		}, nil
	}

	info, err := os.Stat(absPath)
	exists := err == nil

	result := map[string]any{
		"path":   absPath,
		"exists": exists,
	}

	if exists {
		result["is_dir"] = info.IsDir()
		result["size"] = info.Size()
		result["mode"] = info.Mode().String()
		result["modified"] = info.ModTime().Format("2006-01-02 15:04:05")
		result["name"] = info.Name()
	}

	return &Result{
		Success: true,
		Data:    result,
	}, nil
}
