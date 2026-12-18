package protocol

import "slices"

// EditHint narrows guidance to tools exposed by the compiled protocol.
func (p Protocol) EditHint() string {
	if p.Mode != ModeDynamic {
		return ""
	}
	return editFormatHint(p.EditFormat, p.VisibleTools)
}

func editFormatHint(format string, tools []string) string {
	switch format {
	case "exact":
		if slices.Contains(tools, "edit_file") {
			return "Prefer edit_file with a unique exact old_string and new_string."
		}
	case "tolerant":
		if slices.Contains(tools, "edit_file") {
			return "Prefer edit_file with whitespace_tolerant=true for a unique block of whole lines."
		}
	case "tagged":
		if slices.Contains(tools, "edit_file") && slices.Contains(tools, "read_file") {
			return "Read the current file with read_file. Pass page.snapshot as snapshot to edit_file with inclusive start_line, end_line and new_string."
		}
	case "begin_patch":
		if slices.Contains(tools, "apply_patch") {
			return "Prefer apply_patch with *** Begin Patch, *** Update File: path, @@, unique context and -/+ lines, then *** End Patch."
		}
	case "unified":
		if slices.Contains(tools, "apply_patch") {
			return "Prefer apply_patch with unified ---/+++ headers and counted @@ hunks."
		}
	case "declaration":
		if slices.Contains(tools, "edit_decl") {
			return "Prefer edit_decl for changes to a single declaration."
		}
	}
	return ""
}
