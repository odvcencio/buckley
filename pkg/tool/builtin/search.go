package builtin

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// SearchTextTool searches for text using ripgrep (rg) with sensible defaults
type SearchTextTool struct{ workDirAware }

func (t *SearchTextTool) Name() string {
	return "search_text"
}

func (t *SearchTextTool) Description() string {
	return "Search text with regex, globs, context, and hidden repository paths; .git is excluded. Pages are capped at 16 KiB of records. Long lines are excerpted with truncation metadata and byte columns. Follow next_offset until absent to exhaust results."
}

func (t *SearchTextTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"query": {
				Type:        "string",
				Description: "Search query (regular expression by default; literal text when literal is true)",
			},
			"path": {
				Type:        "string",
				Description: "Directory or file to search (defaults to current directory)",
			},
			"literal": {
				Type:        "boolean",
				Description: "Treat query as a single literal line instead of a regular expression",
				Default:     false,
			},
			"case_sensitive": {
				Type:        "boolean",
				Description: "Whether the search is case sensitive (default true)",
				Default:     true,
			},
			"context_before": {
				Type:        "integer",
				Description: "Lines of context to include before each match",
				Default:     0,
			},
			"context_after": {
				Type:        "integer",
				Description: "Lines of context to include after each match",
				Default:     0,
			},
			"glob": {
				Type:        "string",
				Description: "Glob pattern to include (repeatable)",
			},
			"offset": {
				Type:        "integer",
				Description: "Zero-based record offset for paging large result sets (default 0)",
				Default:     0,
			},
			"limit": {
				Type:        "integer",
				Description: "Maximum match/context records returned per page (default 50, max 500)",
				Default:     50,
			},
		},
		Required: []string{"query"},
	}
}

func (t *SearchTextTool) Execute(params map[string]any) (*Result, error) {
	query, ok := params["query"].(string)
	if !ok || strings.TrimSpace(query) == "" {
		return &Result{
			Success: false,
			Error:   "query parameter must be a non-empty string",
		}, nil
	}

	searchPath := "."
	if p, ok := params["path"].(string); ok && strings.TrimSpace(p) != "" {
		searchPath = p
	}
	absSearchPath, effectiveSearchPath, pathErr := t.resolveReadRel(searchPath)
	if pathErr != nil {
		return &Result{Success: false, Error: pathErr.Error()}, nil
	}
	if _, statErr := os.Stat(absSearchPath); statErr != nil {
		return &Result{Success: false, Error: fmt.Sprintf("failed to inspect search path: %v", statErr)}, nil
	}
	workDir := strings.TrimSpace(t.workDir)
	if strings.TrimSpace(effectiveSearchPath) == "" {
		effectiveSearchPath = "."
	}
	if effectiveSearchPath == "-" {
		effectiveSearchPath = "./-"
	}

	caseSensitive := true
	if v, ok := params["case_sensitive"]; ok {
		caseSensitive = parseBool(v, true)
	}

	contextBefore := parseInt(params["context_before"], 0)
	contextAfter := parseInt(params["context_after"], 0)
	offset := parseInt(params["offset"], 0)
	limit := parseInt(params["limit"], 50)
	if offset < 0 {
		return &Result{Success: false, Error: "offset must not be negative"}, nil
	}
	if limit <= 0 || limit > 500 {
		return &Result{Success: false, Error: "limit must be between 1 and 500"}, nil
	}

	globs := extractGlobParams(params["glob"])

	literal := false
	if v, ok := params["literal"]; ok {
		b, isBool := v.(bool)
		if !isBool {
			return &Result{Success: false, Error: "literal must be a boolean"}, nil
		}
		literal = b
	}

	if literal && strings.ContainsAny(query, "\r\n") {
		return &Result{Success: false, Error: "literal query must be a single line; use separate searches for multiple lines"}, nil
	}

	useRG := toolExists("rg")
	var cmd *exec.Cmd
	var toolName string

	ctx, cancel := t.execContext()
	defer cancel()

	if useRG {
		args := []string{
			"--no-config", "--no-follow", "--hidden", "--glob", "!.git/**", "--with-filename", "--line-number", "--column", "--no-heading", "--color", "never",
			"--field-match-separator=\x1e", "--field-context-separator=\x1f", "--no-context-separator",
		}
		for _, dir := range []string{"runs", "datasets"} {
			if !searchPathTargetsDir(absSearchPath, dir) {
				args = append(args, "--glob", "!"+dir+"/**")
			}
		}
		if literal {
			args = append(args, "-F")
		}
		if !caseSensitive {
			args = append(args, "-i")
		}
		if contextBefore > 0 {
			args = append(args, fmt.Sprintf("-B%d", contextBefore))
		}
		if contextAfter > 0 {
			args = append(args, fmt.Sprintf("-A%d", contextAfter))
		}
		for _, g := range globs {
			args = append(args, "--glob", g)
		}
		args = append(args, "--", query, effectiveSearchPath)
		cmd = exec.CommandContext(ctx, "rg", args...)
		toolName = "rg"
	} else {
		args := []string{"-n", "-r", "-H", "-Z", "--exclude-dir=.git", "--binary-files=without-match"}
		for _, dir := range []string{
			".hg", ".svn",
			"node_modules", "bower_components",
			"target", ".next", ".nuxt", ".turbo", ".cache",
			"dist", "coverage",
			".venv", "venv", "__pycache__",
		} {
			args = append(args, "--exclude-dir="+dir)
		}
		for _, dir := range []string{"runs", "datasets"} {
			if !searchPathTargetsDir(absSearchPath, dir) {
				args = append(args, "--exclude-dir="+dir)
			}
		}
		if literal {
			args = append(args, "-F")
		} else {
			args = append(args, "-E")
		}
		if !caseSensitive {
			args = append(args, "-i")
		}
		if contextBefore > 0 {
			args = append(args, fmt.Sprintf("-B%d", contextBefore))
		}
		if contextAfter > 0 {
			args = append(args, fmt.Sprintf("-A%d", contextAfter))
		}
		for _, glob := range globs {
			args = append(args, "--include="+glob)
		}
		args = append(args, "--", query, effectiveSearchPath)
		cmd = exec.CommandContext(ctx, "grep", args...)
		toolName = "grep"
	}
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = mergeEnv(cmd.Env, t.env)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("search output: %v", err)}, nil
	}
	stderr := newCappedSearchBuffer(64 << 10)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("search failed: %v", err)}, nil
	}

	matches := make([]map[string]any, 0, limit)
	pageLimit := DefaultSearchPageBytes
	if t.maxOutputBytes > 0 {
		pageLimit = min(pageLimit, t.maxOutputBytes)
	}
	textLimit := min(DefaultSearchRecordBytes, max(pageLimit/8, 1))
	pageBytes, pageFull := 2, false
	var encodedBytes searchEncodedBytes
	encoder := json.NewEncoder(&encodedBytes)
	pageError := ""
	matchCount := 0
	recordCount := 0
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		match, valid := parseSearchLine(scanner.Bytes())
		if !valid {
			continue
		}
		if t.searchRecordHidden(string(match.path)) {
			continue
		}
		if recordCount >= offset && len(matches) < limit && !pageFull {
			record := match.result(textLimit)
			encodedBytes = 0
			if err := encoder.Encode(record); err != nil {
				pageError = fmt.Sprintf("encode search record: %v", err)
				pageFull = true
				continue
			}
			additional := int(encodedBytes) - 1 // Encode writes one trailing newline.
			if len(matches) > 0 {
				additional++
			}
			if pageBytes+additional > pageLimit {
				pageFull = true
				if len(matches) == 0 {
					pageError = fmt.Sprintf("search record metadata exceeds the %d-byte page budget; increase the configured tool output limit or narrow the search path", pageLimit)
				}
			} else {
				matches = append(matches, record)
				pageBytes += additional
			}
		}
		recordCount++
		if !match.isContext {
			matchCount++
		}
	}
	scanErr := scanner.Err()
	if scanErr != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return &Result{
			Success: false,
			Error:   "search command timed out",
		}, nil
	}
	if scanErr != nil {
		return &Result{Success: false, Error: fmt.Sprintf("search output could not be parsed safely: %v", scanErr)}, nil
	}
	if pageError != "" {
		return &Result{Success: false, Error: pageError}, nil
	}
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return &Result{
				Success: false,
				Error:   fmt.Sprintf("search failed: %v (%s)", err, strings.TrimSpace(stderr.String())),
			}, nil
		}
	}

	if exitCode == 1 && recordCount == 0 {
		return &Result{
			Success: true,
			Data: map[string]any{
				"matches": []map[string]any{},
				"count":   0,
				"records": 0,
				"offset":  0,
				"limit":   limit,
				"tool":    toolName,
			},
		}, nil
	}
	if exitCode != 0 {
		return &Result{
			Success: false,
			Error:   fmt.Sprintf("search command failed: %s", strings.TrimSpace(stderr.String())),
		}, nil
	}

	pageStart := offset
	pageEnd := pageStart + len(matches)
	data := map[string]any{
		"matches": matches,
		"count":   matchCount,
		"records": recordCount,
		"tool":    toolName,
		"offset":  pageStart,
		"limit":   limit,
		"summary": pagedSearchSummary(matchCount, recordCount, pageStart, pageEnd),
	}
	if offset+len(matches) < recordCount {
		data["next_offset"] = offset + len(matches)
	}
	return &Result{Success: true, Data: data}, nil
}

func pagedSearchSummary(matches, records, start, end int) string {
	if end <= start {
		return fmt.Sprintf("Found %d matches in %d records (no records at offset %d)", matches, records, start)
	}
	return fmt.Sprintf("Found %d matches in %d records (showing records %d-%d including context)", matches, records, start+1, end)
}

type searchEncodedBytes int

func (n *searchEncodedBytes) Write(p []byte) (int, error) {
	*n += searchEncodedBytes(len(p))
	return len(p), nil
}

type cappedSearchBuffer struct {
	remaining int
	buf       bytes.Buffer
	truncated bool
}

func newCappedSearchBuffer(limit int) *cappedSearchBuffer {
	return &cappedSearchBuffer{remaining: max(limit, 0)}
}

func (b *cappedSearchBuffer) Write(p []byte) (int, error) {
	written := len(p)
	if b != nil && len(p) > b.remaining {
		b.truncated = true
	}
	if b != nil && b.remaining > 0 {
		keep := min(len(p), b.remaining)
		_, _ = b.buf.Write(p[:keep])
		b.remaining -= keep
	}
	return written, nil
}

func (b *cappedSearchBuffer) String() string {
	if b == nil {
		return ""
	}
	return b.buf.String()
}

// SearchReplaceTool performs search and replace within a file
type SearchReplaceTool struct{ workDirAware }

func (t *SearchReplaceTool) Name() string {
	return "search_replace"
}

func (t *SearchReplaceTool) Description() string {
	return "Search and replace text in a file with literal or regex patterns. Shows a modification summary, not full content."
}

func (t *SearchReplaceTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "File to modify",
			},
			"search": {
				Type:        "string",
				Description: "Search pattern (interpreted as literal unless use_regex=true)",
			},
			"replace": {
				Type:        "string",
				Description: "Replacement text. With use_regex=true, $1 or ${name} expands a capture and $$ inserts a dollar sign, including when max_replacements is set.",
			},
			"use_regex": {
				Type:        "boolean",
				Description: "Treat search as regular expression",
				Default:     false,
			},
			"case_sensitive": {
				Type:        "boolean",
				Description: "Whether the search is case sensitive (default true)",
				Default:     true,
			},
			"max_replacements": {
				Type:        "integer",
				Description: "Maximum number of replacements (<=0 for unlimited)",
				Default:     0,
			},
		},
		Required: []string{"path", "search", "replace"},
	}
}

func (t *SearchReplaceTool) Execute(params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok || path == "" {
		return &Result{
			Success: false,
			Error:   "path parameter must be a non-empty string",
		}, nil
	}

	search, ok := params["search"].(string)
	if !ok || search == "" {
		return &Result{
			Success: false,
			Error:   "search parameter must be a non-empty string",
		}, nil
	}

	replace, ok := params["replace"].(string)
	if !ok {
		return &Result{
			Success: false,
			Error:   "replace parameter must be a string",
		}, nil
	}

	useRegex := parseBool(params["use_regex"], false)
	caseSensitive := parseBool(params["case_sensitive"], true)
	maxReplacements := parseInt(params["max_replacements"], 0)

	absPath, err := t.resolveOverlayWritePath(path)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	original, err := t.readMutationFile(absPath)
	if err != nil {
		return &Result{
			Success: false,
			Error:   fmt.Sprintf("failed to read file: %v", err),
		}, nil
	}

	var replaced string
	var replacements int
	if !useRegex && caseSensitive && (maxReplacements > 0 || !strings.Contains(replace, "$")) {
		replaced, replacements, err = t.replaceLiteral(original, search, replace, maxReplacements)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
	} else {
		pattern := search
		if !useRegex {
			pattern = regexp.QuoteMeta(search)
		}
		if !caseSensitive {
			pattern = "(?i)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("invalid pattern: %v", err)}, nil
		}
		replaced, replacements, err = replaceRegexpBounded(re, original, replace, maxReplacements, t.mutationFileLimit())
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
	}

	if t.previewMutation {
		return t.mutationPreview(absPath, original, replaced, true)
	}

	if replacements == 0 {
		return &Result{
			Success: true,
			Data: map[string]any{
				"path":         absPath,
				"replacements": 0,
			},
		}, nil
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("failed to stat file: %v", err)}, nil
	}
	if err := t.guardedWrite(absPath, original, replaced, info.Mode().Perm()); err != nil {
		return &Result{
			Success: false,
			Error:   fmt.Sprintf("failed to write file: %v", err),
		}, nil
	}

	// Calculate line changes
	oldLines := strings.Count(original, "\n") + 1
	newLines := strings.Count(replaced, "\n") + 1

	result := &Result{
		Success: true,
		Data: map[string]any{
			"path":           absPath,
			"replacements":   replacements,
			"original":       original,
			"replaced":       replaced,
			"original_lines": oldLines,
			"new_lines":      newLines,
		},
		ShouldAbridge: true,
	}

	// Show compact summary in conversation
	summary := fmt.Sprintf("✎ Modified %s: %d replacement(s), %d→%d lines",
		filepath.Base(absPath), replacements, oldLines, newLines)

	result.DisplayData = map[string]any{
		"path":         absPath,
		"replacements": replacements,
		"summary":      summary,
		"old_lines":    oldLines,
		"new_lines":    newLines,
	}

	return result, nil
}

func (t *SearchReplaceTool) replaceLiteral(original, search, replace string, limit int) (string, int, error) {
	// Keep small capped searches on the stack. Unlimited and larger requests
	// use strings.Replace so the number of matches cannot grow this buffer.
	var offsets [64]int
	small := limit > 0 && limit <= len(offsets)
	count := 0
	if small {
		pos := 0
		for count < limit {
			at := strings.Index(original[pos:], search)
			if at < 0 {
				break
			}
			offsets[count] = pos + at
			count++
			pos += at + len(search)
		}
	} else {
		count = strings.Count(original, search)
		if limit > 0 {
			count = min(count, limit)
		}
	}
	if err := t.checkReplacementGrowth(len(original), len(search), len(replace), count); err != nil {
		return "", 0, err
	}
	if !small {
		return strings.Replace(original, search, replace, count), count, nil
	}
	if count == 0 || search == replace {
		return original, count, nil
	}
	var b strings.Builder
	b.Grow(len(original) + count*(len(replace)-len(search)))
	pos := 0
	for _, at := range offsets[:count] {
		b.WriteString(original[pos:at])
		b.WriteString(replace)
		pos = at + len(search)
	}
	b.WriteString(original[pos:])
	return b.String(), count, nil
}

func parseBool(value any, defaultVal bool) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		default:
			return defaultVal
		}
	default:
		return defaultVal
	}
}

func parseInt(value any, defaultVal int) int {
	switch v := value.(type) {
	case int:
		return v
	case float64:
		return int(v)
	case string:
		if strings.TrimSpace(v) == "" {
			return defaultVal
		}
		i, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return defaultVal
		}
		return i
	default:
		return defaultVal
	}
}

func extractGlobParams(value any) []string {
	globs := []string{}
	switch v := value.(type) {
	case string:
		if strings.TrimSpace(v) != "" {
			globs = append(globs, v)
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				globs = append(globs, s)
			}
		}
	}
	return globs
}

func searchPathTargetsDir(absPath, name string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(filepath.Clean(absPath)), "/") {
		if seg == name {
			return true
		}
	}
	return false
}

func toolExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
