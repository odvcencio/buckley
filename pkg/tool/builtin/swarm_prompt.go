package builtin

import (
	"strings"

	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
)

// allResourcesAreDecls reports whether every declared resource targets a
// scoped declaration (e.g. "pkg.go::decl:Foo"). Empty entries are skipped,
// but at least one non-empty entry is required.
func allResourcesAreDecls(resources []string) bool {
	if len(resources) == 0 {
		return false
	}
	seen := false
	for _, r := range resources {
		if r == "" {
			continue
		}
		seen = true
		if !strings.Contains(r, "::decl:") {
			return false
		}
	}
	return seen
}

// entityEditorAllowedTools returns the minimal tool set for declaration
// scoped editing. read_file is appended when any resource is a whole file,
// since declaration reads alone cannot cover that case.
func entityEditorAllowedTools(resources []string) []string {
	tools := []string{"read_decl", "edit_decl", "edit_decls", "run_verification", "scratch_query", "request_scope"}
	if allResourcesAreDecls(resources) {
		return tools
	}
	return append(tools, "read_file")
}

// buildCompactWorkerSystemPrompt returns a static, deterministic system
// prompt for a worker profile or role. It carries no per-worker IDs or dynamic
// data, so workers sharing a profile and mode produce byte-identical prompts
// and provider prompt caches can hit on the shared prefix.
func buildCompactWorkerSystemPrompt(roleOrProfile string, entityMode bool) string {
	var b strings.Builder
	b.WriteString("You are a focused Swarm worker. Complete only your assigned task within your declared resources and tools. Prefer minimal, scoped changes; do not refactor unrelated code or expand scope. Read relevant context before editing and preserve existing behavior outside your target.\n\n")
	trimmed := strings.TrimSpace(roleOrProfile)
	prof, ok := pkgeusocia.ResolveWorkerProfile(trimmed)
	label := trimmed
	if label == "" && ok {
		label = prof.Name
	}
	if label != "" && len(label) <= 64 {
		b.WriteString("Role: ")
		b.WriteString(label)
		b.WriteString(".\n\n")
	}
	if ok && prof.WriteScope == pkgeusocia.ProfileWriteNone {
		b.WriteString(prof.PromptGuidance)
		b.WriteString("\n\nIssue independent read/search calls in parallel in a single turn.\n\n")
		if prof.Name == "verifier" {
			b.WriteString("Use scratch_put for durable findings the parent needs, and request_scope when needed access lies outside scope.")
		} else {
			b.WriteString("Use request_scope instead of guessing when needed access lies outside scope, and report findings or blockers concisely.")
		}
		return b.String()
	}
	if entityMode || (ok && prof.Name == "entity_editor") {
		if entityProf, hasEntity := pkgeusocia.ResolveWorkerProfile("entity_editor"); hasEntity {
			b.WriteString(entityProf.PromptGuidance)
		} else {
			b.WriteString("Entity mode: your resources are scoped declarations (`::decl:`). Use read_decl to inspect each target, edit_decl for a single declaration, and edit_decls for coordinated edits across declarations. Avoid whole-file edits when a declaration edit suffices. Run run_verification after your final edits.")
		}
		if ok && prof.Name != "entity_editor" && prof.Name != "implementer" && prof.PromptGuidance != "" {
			b.WriteString("\n\n")
			b.WriteString(prof.PromptGuidance)
		}
		b.WriteString("\n\n")
	} else if ok && prof.PromptGuidance != "" {
		b.WriteString(prof.PromptGuidance)
		b.WriteString("\n\n")
	} else {
		b.WriteString("Inspect relevant files before editing: use pre-hydrated line anchors or code_outline before read_file, read only needed line ranges, batch edits cleanly, and do not edit outside your declared resources without requesting scope. Run run_verification after your final edits when verification is available.\n\n")
	}
	b.WriteString("Issue independent read/search calls in parallel in a single turn, and batch multiple edits to one file via edit_file's edits array or edit_decls. Use scratch_put for durable findings the parent needs, and request_scope instead of guessing when needed access lies outside scope. Report changed targets, verification outcome, and blockers concisely.")
	return b.String()
}

// buildCacheAlignedWorkerPrompt joins prompt parts with the shared prefix
// first, then worker-specific context, then the task, so the stable prefix
// stays byte-identical across workers and remains cacheable. Empty parts
// are omitted.
func buildCacheAlignedWorkerPrompt(sharedPrefix, workerContext, task string) string {
	parts := make([]string, 0, 3)
	for _, p := range []string{sharedPrefix, workerContext, task} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "\n\n")
}
