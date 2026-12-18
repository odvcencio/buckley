package builtin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"m31labs.dev/buckley/internal/textdiff"
)

// EditFileTool performs targeted string replacement edits in a file
// Similar to Claude Code's Edit tool - makes exact replacements
// EditGuard optionally serializes and validates edits. Implementations
// must be safe for concurrent use if the tool is used concurrently.
type EditGuard interface {
	LockEdit(absPath string) (func() error, error)
	ValidateEdit(absPath, before, after string) error
}

type EditFileTool struct {
	workDirAware
	// ShowDiffPreview when true will return diff preview requiring approval
	ShowDiffPreview bool
	Guard           EditGuard
}

func (t *EditFileTool) Name() string {
	return "edit_file"
}

func (t *EditFileTool) Description() string {
	return "Replace exact text in one file. Use old_string/new_string for one replacement, or edits for several sequential replacements in one call. Alternatively replace start_line through end_line with new_string and page.snapshot from read_file, or use whitespace_tolerant for a unique whole-line match. Read current text first. All matches must succeed before any write. Completed edits return bounded diff evidence; oversized patches are omitted with hashes, byte counts and an explicit flag. Use read_file for current source. Approval previews retain the complete proposed patch."
}

func (t *EditFileTool) Parameters() ParameterSchema {
	replacement := map[string]PropertySchema{
		"old_string": {
			Type:        "string",
			Description: "Exact existing text to replace. Prefer the smallest unique substring; omit surrounding indentation or context when it is not changing. Whitespace inside the selected text must match exactly.",
		},
		"new_string": {
			Type:        "string",
			Description: "Text to replace old_string with",
		},
		"replace_all": {
			Type:        "boolean",
			Description: "Replace every exact occurrence. Default false requires one unique match; ambiguous matches are rejected without editing.",
			Default:     false,
		},
	}
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "Path to the file to edit",
			},
			"old_string":          replacement["old_string"],
			"new_string":          replacement["new_string"],
			"replace_all":         replacement["replace_all"],
			"snapshot":            {Type: "string", Description: "The page.snapshot tag returned by read_file. Required with a line range."},
			"start_line":          {Type: "integer", Description: "First line to replace (1-based, inclusive). Requires end_line, snapshot and new_string."},
			"end_line":            {Type: "integer", Description: "Last line to replace (inclusive). Use an empty new_string to delete lines."},
			"whitespace_tolerant": {Type: "boolean", Description: "Match a unique block of whole lines ignoring leading and trailing spaces and tabs. Preserve source indentation."},
			"edits": {
				Type:        "array",
				Description: "Non-empty list applied in order to one file, with no write if any edit fails. Use instead of top-level old_string, new_string and replace_all.",
				Items:       &PropertySchema{Type: "object", Properties: replacement, Required: []string{"old_string", "new_string"}},
			},
		},
		Required: []string{"path"},
	}
}

func (t *EditFileTool) Execute(params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok {
		return &Result{
			Success: false,
			Error:   "path parameter must be a string",
		}, nil
	}

	edits := []any{params}
	if raw := params["edits"]; raw != nil {
		if list, ok := raw.([]any); ok && len(list) > 0 && hasEditVariant(params) {
			return &Result{Error: "snapshot, line and whitespace options require a single edit"}, nil
		}
		var err *Result
		edits, err = mergeTopLevelEdit(params, raw)
		if err != nil {
			return err, nil
		}
	}

	absPath, err := t.resolveOverlayWritePath(path)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	oldContent, err := t.readMutationFile(absPath)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("failed to read file: %v", err)}, nil
	}

	newContent, replacements, failed := t.applyFileEdits(oldContent, edits)
	if failed != nil && t.Guard == nil {
		return failed, nil
	}
	var diffPreview *DiffInfo
	if failed == nil && !t.previewMutation {
		diffPreview = generateDiff(absPath, oldContent, newContent)
	}
	result, err := t.commitEdit(path, absPath, edits, failed, oldContent, newContent, replacements, diffPreview)
	if result != nil && result.Success && !t.previewMutation && !t.ShowDiffPreview {
		attachPostEditDiagnostics(result, absPath)
	}
	return result, err
}

func (t *EditFileTool) applyFileEdits(oldContent string, edits []any) (string, int, *Result) {
	newContent, replacements := oldContent, 0
	for i, raw := range edits {
		edit, ok := raw.(map[string]any)
		if !ok {
			return "", 0, &Result{Success: false, Error: fmt.Sprintf("edit %d must be a replacement object", i+1)}
		}
		if hasEditVariant(edit) {
			if len(edits) != 1 {
				return "", 0, &Result{Error: "snapshot, line and whitespace options require a single edit"}
			}
			updated, handled, err := t.applyEditVariant(newContent, edit)
			if err != nil {
				return "", 0, &Result{Error: err.Error()}
			}
			if handled {
				return updated, 1, nil
			}
		}
		oldString, ok := edit["old_string"].(string)
		if !ok {
			return "", 0, &Result{Success: false, Error: fmt.Sprintf("edit %d: old_string parameter must be a string", i+1)}
		}
		newString, ok := edit["new_string"].(string)
		if !ok {
			return "", 0, &Result{Success: false, Error: fmt.Sprintf("edit %d: new_string parameter must be a string", i+1)}
		}
		replaceAll, _ := edit["replace_all"].(bool)
		count := strings.Count(newContent, oldString)
		if count == 0 {
			hintData := findEditMismatchHint(newContent, oldString)
			if i == 0 {
				return "", 0, &Result{Success: false, Data: hintData, Error: fmt.Sprintf("edit %d: old_string not found in file. Reread the relevant range using read_file with line_numbers:false and copy its decoded content exactly, including whitespace; do not guess indentation or copy line-number prefixes.", i+1)}
			}
			return "", 0, &Result{Success: false, Data: hintData, Error: fmt.Sprintf("edit %d: old_string not found in the staged text after preceding batch edits. The file remains unchanged; reread the original text using read_file with line_numbers:false and account for preceding replacements before retrying.", i+1)}
		}
		if !replaceAll && count > 1 {
			locHint := ""
			if oldString != "" {
				var locs []int
				pos, line := 0, 1
				for len(locs) < 8 {
					idx := strings.Index(newContent[pos:], oldString)
					if idx < 0 {
						break
					}
					start := pos + idx
					end := start + len(oldString)
					line += strings.Count(newContent[pos:start], "\n")
					locs = append(locs, line)
					line += strings.Count(newContent[start:end], "\n")
					pos = end
				}
				locHint = fmt.Sprintf(" (starting lines %v", locs)
				if count > len(locs) {
					locHint += fmt.Sprintf("; %d more omitted", count-len(locs))
				}
				locHint += ")"
			}
			where := "in the file"
			unchanged := ""
			if i > 0 {
				where = "in the staged text after preceding batch edits"
				unchanged = ". The file remains unchanged."
			}
			return "", 0, &Result{Success: false, Error: fmt.Sprintf("edit %d: old_string appears %d times %s%s. Either provide a more specific string or use replace_all=true%s", i+1, count, where, locHint, unchanged)}
		}
		if err := t.checkReplacementGrowth(len(newContent), len(oldString), len(newString), count); err != nil {
			return "", 0, &Result{Success: false, Error: fmt.Sprintf("edit %d: %v", i+1, err)}
		}
		if replaceAll {
			newContent = strings.ReplaceAll(newContent, oldString, newString)
		} else {
			newContent = strings.Replace(newContent, oldString, newString, 1)
			count = 1
		}
		replacements += count
	}

	return newContent, replacements, nil
}

func (t *EditFileTool) commitEdit(path, absPath string, edits []any, failed *Result, oldContent, newContent string, replacements int, diffPreview *DiffInfo) (result *Result, err error) {
	if t.Guard != nil {
		unlock, lockErr := t.Guard.LockEdit(absPath)
		if lockErr != nil {
			return &Result{Success: false, Error: fmt.Sprintf("failed to lock file for edit: %v", lockErr)}, nil
		}
		if unlock == nil {
			unlock = func() error { return nil }
		}
		defer func() {
			if unlockErr := unlock(); unlockErr != nil && err == nil {
				err = fmt.Errorf("failed to unlock file after edit: %w", unlockErr)
				if result == nil {
					result = &Result{Success: false, Error: err.Error()}
				}
			}
		}()

		resolved, resolveErr := t.resolveOverlayWritePath(path)
		if resolveErr != nil {
			return &Result{Error: resolveErr.Error()}, nil
		}
		if resolved != absPath {
			return &Result{Error: "file target changed during edit"}, nil
		}
		current, readErr := t.readMutationFile(resolved)
		if readErr != nil {
			return &Result{Error: fmt.Sprintf("failed to read file: %v", readErr)}, nil
		}
		if current != oldContent {
			oldContent = current
			newContent, replacements, failed = t.applyFileEdits(current, edits)
			if failed == nil && !t.previewMutation {
				diffPreview = generateDiff(absPath, current, newContent)
			}
		}
		if failed != nil {
			return failed, nil
		}
		if err := t.Guard.ValidateEdit(absPath, oldContent, newContent); err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("edit rejected by guard: %v", err)}, nil
		}
	}

	if t.previewMutation {
		return t.mutationPreview(absPath, oldContent, newContent, true)
	}

	// If showing diff preview, return without writing
	if t.ShowDiffPreview {
		return &Result{
			Success:       true,
			NeedsApproval: true,
			DiffPreview:   diffPreview,
			Data: map[string]any{
				"path":        absPath,
				"old_content": oldContent,
				"new_content": newContent,
				"preview":     diffPreview.Preview,
			},
			ShouldAbridge: true,
			DisplayData: map[string]any{
				"path":      absPath,
				"summary":   diffPreview.Preview,
				"diff_only": true,
			},
		}, nil
	}
	compactAppliedDiff(diffPreview)

	if oldContent != newContent {
		info, err := os.Stat(absPath)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("failed to stat file: %v", err)}, nil
		}
		if err := writeMutationFile(absPath, newContent, info.Mode().Perm()); err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("failed to write file: %v", err)}, nil
		}
	}

	summary := fmt.Sprintf("✓ Edited %s (+%d/-%d lines, %d replacement%s)",
		filepath.Base(absPath),
		diffPreview.LinesAdded,
		diffPreview.LinesRemoved,
		replacements,
		pluralize(replacements))

	result = &Result{
		Success:       true,
		ShouldAbridge: true,
		DiffPreview:   diffPreview,
		Data: map[string]any{
			"path":          absPath,
			"replacements":  replacements,
			"lines_added":   diffPreview.LinesAdded,
			"lines_removed": diffPreview.LinesRemoved,
		},
		DisplayData: map[string]any{
			"path":    absPath,
			"summary": summary,
			"diff":    diffPreview.Preview,
		},
	}
	if diffPreview.DiffTruncated {
		result.DisplayData["diff_truncated"] = true
		result.DisplayData["diff_bytes"] = diffPreview.DiffBytes
		result.DisplayData["diff_sha256"] = diffPreview.DiffSHA256
	}

	return result, nil
}

// generateDiff creates a diff preview between old and new content
func generateDiff(path, oldContent, newContent string) *DiffInfo {
	info := &DiffInfo{
		FilePath:   path,
		IsNew:      oldContent == "",
		OldContent: oldContent,
		NewContent: newContent,
	}
	if oldContent == newContent {
		return info
	}

	info.UnifiedDiff = textdiff.Unified(path, oldContent, newContent)
	inHunk := false
	for line := range strings.SplitSeq(info.UnifiedDiff, "\n") {
		if strings.HasPrefix(line, "@@ ") {
			inHunk = true
			continue
		}
		if !inHunk || line == "" {
			continue
		}
		switch line[0] {
		case '+':
			info.LinesAdded++
		case '-':
			info.LinesRemoved++
		}
	}
	info.Preview = info.UnifiedDiff
	lineCount := strings.Count(info.UnifiedDiff, "\n") + 1
	if lineCount > 15 {
		end := 0
		for range 15 {
			end += strings.IndexByte(info.UnifiedDiff[end:], '\n') + 1
		}
		info.Preview = info.UnifiedDiff[:end-1] + fmt.Sprintf("\n... (%d more lines)", lineCount-15)
	}
	return info
}

func pluralize(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}

// InsertTextTool inserts text at a specific position in a file
type InsertTextTool struct{ workDirAware }

func (t *InsertTextTool) Name() string {
	return "insert_text"
}

func (t *InsertTextTool) Description() string {
	return "Insert text before a given line number (1-indexed) without replacing existing content."
}

func (t *InsertTextTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "Path to the file to edit",
			},
			"line": {
				Type:        "integer",
				Description: "Line number to insert at (1-indexed). Text is inserted before this line.",
			},
			"text": {
				Type:        "string",
				Description: "Text to insert. Line separators are added automatically; omit a trailing newline unless you want an extra blank line.",
			},
		},
		Required: []string{"path", "line", "text"},
	}
}

func (t *InsertTextTool) Execute(params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok {
		return &Result{
			Success: false,
			Error:   "path parameter must be a string",
		}, nil
	}

	lineNum := 0
	switch v := params["line"].(type) {
	case float64:
		lineNum = int(v)
	case int:
		lineNum = v
	default:
		return &Result{
			Success: false,
			Error:   "line parameter must be an integer",
		}, nil
	}

	text, ok := params["text"].(string)
	if !ok {
		return &Result{
			Success: false,
			Error:   "text parameter must be a string",
		}, nil
	}

	absPath, err := t.resolveOverlayWritePath(path)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	oldContent, err := t.readMutationFile(absPath)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("failed to read file: %v", err)}, nil
	}

	limit := t.mutationFileLimit()
	// Insertion adds a line separator even when text is empty.
	if int64(len(text)) >= limit-int64(len(oldContent)) {
		return &Result{Success: false, Error: mutationBudgetError(limit).Error()}, nil
	}
	lineCount := strings.Count(oldContent, "\n") + 1
	if lineNum < 1 {
		lineNum = 1
	}
	if lineNum > lineCount+1 {
		lineNum = lineCount + 1
	}

	var newContent string
	if lineNum == lineCount+1 {
		newContent = oldContent + "\n" + text
	} else {
		offset := mutationLineOffset(oldContent, lineNum)
		newContent = oldContent[:offset] + text + "\n" + oldContent[offset:]
	}
	linesInserted := strings.Count(text, "\n") + 1

	if t.previewMutation {
		return t.mutationPreview(absPath, oldContent, newContent, true)
	}

	// Generate diff
	diffPreview := generateDiff(absPath, oldContent, newContent)

	// Write file
	info, err := os.Stat(absPath)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("failed to stat file: %v", err)}, nil
	}
	if err := t.guardedWrite(absPath, oldContent, newContent, info.Mode().Perm()); err != nil {
		return &Result{
			Success: false,
			Error:   fmt.Sprintf("failed to write file: %v", err),
		}, nil
	}

	summary := fmt.Sprintf("✓ Inserted %d line%s at line %d in %s",
		linesInserted, pluralize(linesInserted),
		lineNum, filepath.Base(absPath))

	res := &Result{
		Success:       true,
		ShouldAbridge: true,
		DiffPreview:   diffPreview,
		Data: map[string]any{
			"path":           absPath,
			"line":           lineNum,
			"lines_inserted": linesInserted,
		},
		DisplayData: map[string]any{
			"path":    absPath,
			"summary": summary,
			"diff":    diffPreview.Preview,
		},
	}
	attachPostEditDiagnostics(res, absPath)
	return res, nil
}

// DeleteLinesool deletes a range of lines from a file
type DeleteLinesTool struct{ workDirAware }

func (t *DeleteLinesTool) Name() string {
	return "delete_lines"
}

func (t *DeleteLinesTool) Description() string {
	return "Delete a range of lines from a file (1-indexed, inclusive). Shows the deleted content before removal."
}

func (t *DeleteLinesTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "Path to the file to edit",
			},
			"start_line": {
				Type:        "integer",
				Description: "First line to delete (1-indexed, inclusive)",
			},
			"end_line": {
				Type:        "integer",
				Description: "Last line to delete (1-indexed, inclusive)",
			},
		},
		Required: []string{"path", "start_line", "end_line"},
	}
}

func (t *DeleteLinesTool) Execute(params map[string]any) (*Result, error) {
	path, ok := params["path"].(string)
	if !ok {
		return &Result{
			Success: false,
			Error:   "path parameter must be a string",
		}, nil
	}

	startLine := 0
	switch v := params["start_line"].(type) {
	case float64:
		startLine = int(v)
	case int:
		startLine = v
	default:
		return &Result{
			Success: false,
			Error:   "start_line parameter must be an integer",
		}, nil
	}

	endLine := 0
	switch v := params["end_line"].(type) {
	case float64:
		endLine = int(v)
	case int:
		endLine = v
	default:
		return &Result{
			Success: false,
			Error:   "end_line parameter must be an integer",
		}, nil
	}

	absPath, err := t.resolveOverlayWritePath(path)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	oldContent, err := t.readMutationFile(absPath)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("failed to read file: %v", err)}, nil
	}

	lineCount := strings.Count(oldContent, "\n") + 1

	if startLine < 1 {
		startLine = 1
	}
	if endLine > lineCount {
		endLine = lineCount
	}
	if startLine > endLine {
		return &Result{
			Success: false,
			Error:   "start_line must be less than or equal to end_line",
		}, nil
	}

	start := mutationLineOffset(oldContent, startLine)
	var newContent string
	if endLine == lineCount {
		newContent = oldContent[:max(0, start-1)]
	} else {
		stop := start + mutationLineOffset(oldContent[start:], endLine-startLine+2)
		newContent = oldContent[:start] + oldContent[stop:]
	}

	if t.previewMutation {
		return t.mutationPreview(absPath, oldContent, newContent, true)
	}

	// Generate diff
	diffPreview := generateDiff(absPath, oldContent, newContent)

	// Write file
	info, err := os.Stat(absPath)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("failed to stat file: %v", err)}, nil
	}
	if err := t.guardedWrite(absPath, oldContent, newContent, info.Mode().Perm()); err != nil {
		return &Result{
			Success: false,
			Error:   fmt.Sprintf("failed to write file: %v", err),
		}, nil
	}

	linesDeleted := endLine - startLine + 1
	summary := fmt.Sprintf("✓ Deleted %d line%s (%d-%d) from %s",
		linesDeleted, pluralize(linesDeleted),
		startLine, endLine, filepath.Base(absPath))

	res := &Result{
		Success:       true,
		ShouldAbridge: true,
		DiffPreview:   diffPreview,
		Data: map[string]any{
			"path":          absPath,
			"start_line":    startLine,
			"end_line":      endLine,
			"lines_deleted": linesDeleted,
		},
		DisplayData: map[string]any{
			"path":    absPath,
			"summary": summary,
			"diff":    diffPreview.Preview,
		},
	}
	attachPostEditDiagnostics(res, absPath)
	return res, nil
}

const editsRetryHint = "Send either `edits` or old_string/new_string, not both; retry with only `edits`."

// mergeTopLevelEdit resolves a call that carries an edits array. Top-level
// replacement fields that repeat an entry of edits are ignored. A complete,
// different top-level replacement is appended as the last edit: the batch is
// atomic, so a conflict with earlier edits fails without writing. Incomplete
// top-level fields cannot be applied safely and get a corrective error.
func mergeTopLevelEdit(params map[string]any, raw any) ([]any, *Result) {
	edits, ok := raw.([]any)
	if !ok || len(edits) == 0 {
		// An empty edits array with a complete top-level edit is a plain single edit.
		if ok && (hasTopLevelString(params) || editUsesRange(params)) {
			return []any{params}, nil
		}
		return nil, &Result{Success: false, Error: "edits must be a non-empty array of replacement objects. " + editsRetryHint}
	}
	_, hasOld := params["old_string"]
	_, hasNew := params["new_string"]
	_, hasAll := params["replace_all"]
	if !hasOld && !hasNew && !hasAll {
		return edits, nil
	}
	oldS, oldOK := params["old_string"].(string)
	newS, newOK := params["new_string"].(string)
	if !oldOK || !newOK {
		if !hasOld && !hasNew {
			// A lone replace_all:false is the default and changes nothing; ignore it.
			// replace_all:true would silently under-apply, so it gets an error.
			if all, _ := params["replace_all"].(bool); !all {
				return edits, nil
			}
		}
		return nil, &Result{Success: false, Error: "edits cannot be combined with incomplete top-level replacement fields (old_string and new_string must both be strings). " + editsRetryHint}
	}
	if oldS == "" && newS == "" {
		// Empty placeholders for unused optional fields; the batch is the edit.
		return edits, nil
	}
	replaceAll, _ := params["replace_all"].(bool)
	for _, e := range edits {
		m, isMap := e.(map[string]any)
		if !isMap {
			continue
		}
		eo, _ := m["old_string"].(string)
		en, _ := m["new_string"].(string)
		er, _ := m["replace_all"].(bool)
		if eo == oldS && en == newS && er == replaceAll {
			return edits, nil
		}
	}
	merged := make([]any, 0, len(edits)+1)
	merged = append(merged, edits...)
	merged = append(merged, map[string]any{"old_string": oldS, "new_string": newS, "replace_all": replaceAll})
	return merged, nil
}

func hasTopLevelString(params map[string]any) bool {
	_, o := params["old_string"].(string)
	_, n := params["new_string"].(string)
	return o && n
}

func findEditMismatchHint(content, oldString string) map[string]any {
	if oldString == "" || content == "" {
		return nil
	}
	hint := make(map[string]any)
	if hasLineNumberPrefixes(oldString) {
		hint["line_number_prefix_detected"] = true
	}

	contentLines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	queryLines := strings.Split(strings.TrimSuffix(oldString, "\n"), "\n")
	if len(contentLines) > 0 && len(contentLines) <= 20000 && len(queryLines) > 0 && len(queryLines) <= len(contentLines) {
		normQuery := make([]string, len(queryLines))
		nonEmptyQuery := 0
		hasDistinctive := false
		for i, line := range queryLines {
			norm := normalizeEditLine(line)
			normQuery[i] = norm
			if norm != "" {
				nonEmptyQuery++
				if len(norm) >= 6 {
					hasDistinctive = true
				}
			}
		}
		if nonEmptyQuery > 0 {
			normContent := make([]string, len(contentLines))
			for i, line := range contentLines {
				normContent[i] = normalizeEditLine(line)
			}
			// Pass 1: exact normalized whitespace-only sequence match.
			for start := 0; start+len(normQuery) <= len(normContent); start++ {
				matchedAll := true
				for j := range normQuery {
					if normContent[start+j] != normQuery[j] {
						matchedAll = false
						break
					}
				}
				if matchedAll {
					startLine := start + 1
					endLine := start + len(normQuery)
					sStart, sEnd := clampReadRange(startLine, endLine, len(contentLines))
					hint["whitespace_only_mismatch"] = true
					hint["closest_match_start_line"] = startLine
					hint["closest_match_end_line"] = endLine
					hint["suggested_read_start_line"] = sStart
					hint["suggested_read_end_line"] = sEnd
					return hint
				}
			}
			// Pass 2: anchor-indexed near-match sliding window.
			if len(normQuery) <= 80 && hasDistinctive {
				querySet := make(map[string]bool, len(normQuery))
				for _, q := range normQuery {
					if q != "" {
						querySet[q] = true
					}
				}
				posByNorm := make(map[string][]int, len(querySet))
				for idx, line := range normContent {
					if querySet[line] {
						posByNorm[line] = append(posByNorm[line], idx)
					}
				}
				bestScore := 0
				bestStart := -1
				visited := make(map[int]bool)
				for j, q := range normQuery {
					if q == "" {
						continue
					}
					for _, pos := range posByNorm[q] {
						start := pos - j
						if start < 0 {
							start = 0
						}
						if start >= len(normContent) {
							continue
						}
						if visited[start] {
							continue
						}
						visited[start] = true

						winStart := start - 1
						if winStart < 0 {
							winStart = 0
						}
						winEnd := start + len(normQuery) + 1
						if winEnd > len(normContent) {
							winEnd = len(normContent)
						}
						winLines := make(map[string]bool, winEnd-winStart)
						for k := winStart; k < winEnd; k++ {
							if normContent[k] != "" {
								winLines[normContent[k]] = true
							}
						}
						matched := 0
						distinctiveMatched := false
						for _, qLine := range normQuery {
							if qLine == "" {
								continue
							}
							if winLines[qLine] {
								matched++
								if len(qLine) >= 6 {
									distinctiveMatched = true
								}
							}
						}
						if distinctiveMatched && matched*2 >= nonEmptyQuery && matched > bestScore {
							bestScore = matched
							bestStart = start
						}
					}
				}
				if bestStart >= 0 {
					startLine := bestStart + 1
					endLine := bestStart + len(normQuery)
					if endLine > len(contentLines) {
						endLine = len(contentLines)
					}
					sStart, sEnd := clampReadRange(startLine, endLine, len(contentLines))
					hint["closest_match_start_line"] = startLine
					hint["closest_match_end_line"] = endLine
					hint["suggested_read_start_line"] = sStart
					hint["suggested_read_end_line"] = sEnd
					hint["matched_lines"] = bestScore
					hint["query_lines"] = nonEmptyQuery
					return hint
				}
			}
		}
	}

	if len(hint) == 0 {
		return nil
	}
	return hint
}

func clampReadRange(startLine, endLine, totalLines int) (int, int) {
	s := startLine - 2
	if s < 1 {
		s = 1
	}
	e := endLine + 2
	if e > totalLines {
		e = totalLines
	}
	return s, e
}

func normalizeEditLine(line string) string {
	var b strings.Builder
	b.Grow(len(line))
	inSpace := false
	wrote := false
	for _, r := range line {
		if unicode.IsSpace(r) {
			if wrote {
				inSpace = true
			}
			continue
		}
		if inSpace {
			b.WriteByte(' ')
			inSpace = false
		}
		b.WriteRune(r)
		wrote = true
	}
	return b.String()
}

func hasLineNumberPrefixes(s string) bool {
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed == "" {
			continue
		}
		i := 0
		if trimmed[0] == 'L' || trimmed[0] == 'l' {
			i++
		}
		digits := 0
		for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' && digits < 6 {
			i++
			digits++
		}
		if digits > 0 && i < len(trimmed) && trimmed[i] == ':' {
			if i+1 == len(trimmed) || trimmed[i+1] == ' ' || trimmed[i+1] == '\t' || trimmed[i+1] == '|' {
				return true
			}
		}
	}
	return false
}
