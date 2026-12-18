package builtin

import (
	"encoding/hex"
	"fmt"
	"strings"
)

// FileSnapshotTag fingerprints the complete source for optimistic edit validation.
func FileSnapshotTag(content string) string {
	sum := mutationDigest(content)
	return hex.EncodeToString(sum[:8])
}

func hasEditVariant(edit map[string]any) bool {
	for _, k := range []string{"start_line", "end_line", "snapshot", "whitespace_tolerant"} {
		if _, ok := edit[k]; ok {
			return true
		}
	}
	return false
}

func (t *EditFileTool) applyEditVariant(source string, edit map[string]any) (string, bool, error) {
	_, hasStart := edit["start_line"]
	_, hasEnd := edit["end_line"]
	_, hasTag := edit["snapshot"]
	if hasTag || hasStart || hasEnd {
		if edit["snapshot"] != FileSnapshotTag(source) {
			return "", false, fmt.Errorf("snapshot is missing or stale. Reread the file and use page.snapshot")
		}
	}
	tolerant, typed := edit["whitespace_tolerant"].(bool)
	if _, exists := edit["whitespace_tolerant"]; exists && !typed {
		return "", false, fmt.Errorf("whitespace_tolerant must be a boolean")
	}
	if !hasStart && !hasEnd && !tolerant {
		return "", false, nil
	}
	replacement, ok := edit["new_string"].(string)
	if !ok || edit["replace_all"] == true {
		return "", false, fmt.Errorf("a single new_string replacement is required")
	}
	if int64(len(replacement)) > t.mutationFileLimit() {
		return "", false, mutationBudgetError(t.mutationFileLimit())
	}
	var start, end int
	if hasStart || hasEnd {
		if _, hasOld := edit["old_string"]; hasOld || tolerant {
			return "", false, fmt.Errorf("line edits cannot also match old_string or use whitespace_tolerant")
		}
		first, err := positiveIntParameter("start_line", edit["start_line"])
		if err != nil {
			return "", false, err
		}
		last, err := positiveIntParameter("end_line", edit["end_line"])
		if err != nil {
			return "", false, err
		}
		if first > last || source == "" || last > 1+strings.Count(strings.TrimSuffix(source, "\n"), "\n") {
			return "", false, fmt.Errorf("invalid or out-of-bounds line range")
		}
		start, end = mutationLineOffset(source, first), mutationLineOffset(source, last+1)
	} else {
		old, _ := edit["old_string"].(string)
		var err error
		start, end, replacement, err = t.matchTolerantLines(source, old, replacement)
		if err != nil {
			return "", false, err
		}
	}
	if replacement != "" {
		replacement = strings.ReplaceAll(replacement, "\r\n", "\n")
		if strings.HasSuffix(source[start:end], "\n") && !strings.HasSuffix(replacement, "\n") {
			replacement += "\n"
		}
		if strings.Contains(source[start:end], "\r\n") {
			replacement = strings.ReplaceAll(replacement, "\n", "\r\n")
		}
	}
	if err := t.checkReplacementGrowth(len(source), end-start, len(replacement), 1); err != nil {
		return "", false, err
	}
	return source[:start] + replacement + source[end:], true, nil
}

func trimmedBlock(block string) string {
	var b strings.Builder
	for line := range strings.SplitSeq(strings.TrimSuffix(block, "\n"), "\n") {
		b.WriteString(strings.Trim(line, " \t\r"))
		b.WriteByte('\n')
	}
	return b.String()
}

// Compare only whole lines. Internal whitespace can be meaningful in strings.
func (t *EditFileTool) matchTolerantLines(source, old, replacement string) (int, int, string, error) {
	if strings.TrimSpace(old) == "" || int64(len(old)) > t.mutationFileLimit() {
		return 0, 0, "", fmt.Errorf("expected non-empty old_string within the edit budget")
	}
	text, needle := trimmedBlock(source), trimmedBlock(old)
	pos := findPatchLine(text, 0, needle)
	if pos < 0 || findPatchLine(text, pos+1, needle) >= 0 {
		return 0, 0, "", fmt.Errorf("whitespace-tolerant match is missing or ambiguous")
	}
	line := 1 + strings.Count(text[:pos], "\n")
	start, end := mutationLineOffset(source, line), mutationLineOffset(source, line+strings.Count(needle, "\n"))
	sourceLine := source[start:end]
	indent := sourceLine[:len(sourceLine)-len(strings.TrimLeft(sourceLine, " \t"))]
	original := replacement[:len(replacement)-len(strings.TrimLeft(replacement, " \t"))]
	var b strings.Builder
	first := true
	for line := range strings.SplitSeq(strings.ReplaceAll(replacement, "\r\n", "\n"), "\n") {
		if !first {
			b.WriteByte('\n')
		}
		first = false
		if line != "" {
			line = strings.TrimPrefix(line, original)
			if int64(b.Len()+len(indent)+len(line)) > t.mutationFileLimit() {
				return 0, 0, "", mutationBudgetError(t.mutationFileLimit())
			}
			b.WriteString(indent)
			b.WriteString(line)
		}
	}
	return start, end, b.String(), nil
}
