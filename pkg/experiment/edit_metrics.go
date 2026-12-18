package experiment

import (
	"strings"

	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/tool"
)

// EditFormatMetrics records tool acceptance separately from the run's
// verification evidence. A recovery is a successful retry on the same target.
type EditFormatMetrics struct {
	Attempts   int
	Failures   int
	Retries    int
	Recoveries int
}

var editFormats = []string{"exact", "tagged", "tolerant", "begin_patch", "unified", "declaration", "structural", "semantic", "other"}

func editProtocol(call model.ToolCall) (format, target string) {
	name := strings.TrimSpace(call.Function.Name)
	switch name {
	case "write_file", "insert_text", "delete_lines", "search_replace", "rename_symbol", "extract_function", "edit_file", "edit_decl", "edit_decls", "structural_edit", "language_server", "apply_patch":
	default:
		return "", ""
	}
	params, _ := tool.DecodeArguments(call.Function.Arguments)
	path, _ := params["path"].(string)
	switch name {
	case "edit_file":
		if _, ok := params["start_line"]; ok {
			return "tagged", path
		}
		if params["whitespace_tolerant"] == true {
			return "tolerant", path
		}
		return "exact", path
	case "apply_patch":
		patch, _ := params["patch"].(string)
		if strings.HasPrefix(strings.TrimSpace(patch), "*** Begin Patch") {
			return "begin_patch", ""
		}
		return "unified", ""
	case "edit_decl", "edit_decls":
		return "declaration", path
	case "structural_edit", "language_server":
		if params["apply"] != true {
			return "", ""
		}
		if name == "structural_edit" {
			return "structural", path
		}
		return "semantic", path
	default:
		return "other", path
	}
}

func (m *runMetrics) observeEdit(call model.ToolCall, success bool) {
	format, target := editProtocol(call)
	if format == "" {
		return
	}
	if m.editFormats == nil {
		m.editFormats = map[string]EditFormatMetrics{}
	}
	stats := m.editFormats[format]
	stats.Attempts++
	m.editAttempts++
	if target != "" && m.lastFailedFormat == format && m.lastFailedTarget == target {
		stats.Retries++
		if success {
			stats.Recoveries++
		}
	}
	m.lastFailedFormat, m.lastFailedTarget = "", ""
	if !success {
		stats.Failures++
		m.editFailures++
		m.lastFailedFormat, m.lastFailedTarget = format, target
	}
	m.editFormats[format] = stats
}

func writeEditMetrics(dst map[string]int, formats map[string]EditFormatMetrics) {
	for format, v := range formats {
		prefix := "edit_" + format + "_"
		dst[prefix+"attempts"] = v.Attempts
		dst[prefix+"failures"] = v.Failures
		dst[prefix+"retries"] = v.Retries
		dst[prefix+"recoveries"] = v.Recoveries
	}
}

func readEditMetrics(src map[string]int) map[string]EditFormatMetrics {
	var formats map[string]EditFormatMetrics
	for _, format := range editFormats {
		prefix := "edit_" + format + "_"
		if src[prefix+"attempts"] == 0 {
			continue
		}
		if formats == nil {
			formats = map[string]EditFormatMetrics{}
		}
		formats[format] = EditFormatMetrics{Attempts: src[prefix+"attempts"], Failures: src[prefix+"failures"], Retries: src[prefix+"retries"], Recoveries: src[prefix+"recoveries"]}
	}
	return formats
}
