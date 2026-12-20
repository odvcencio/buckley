package eusocia

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// ProfileWriteScope defines the filesystem mutation boundary enforced for a
// swarm worker profile.
type ProfileWriteScope string

const (
	ProfileWriteNone  ProfileWriteScope = "none"
	ProfileWriteCode  ProfileWriteScope = "code"
	ProfileWriteTests ProfileWriteScope = "tests"
	ProfileWriteDocs  ProfileWriteScope = "docs"
	ProfileWriteEUS   ProfileWriteScope = "eus"
)

// WorkerProfile describes a canonical operating mode for a Buckley swarm worker.
type WorkerProfile struct {
	Name                        string            `json:"name"`
	Aliases                     []string          `json:"aliases,omitempty"`
	Category                    string            `json:"category"`
	Description                 string            `json:"description"`
	WriteScope                  ProfileWriteScope `json:"write_scope"`
	AllowedTools                []string          `json:"allowed_tools"`
	DefaultGate                 bool              `json:"default_gate,omitempty"`
	DefaultEffort               string            `json:"default_effort,omitempty"`
	DefaultAutoContext          bool              `json:"default_auto_context,omitempty"`
	ReceiveReviewDiff           bool              `json:"receive_review_diff,omitempty"`
	DefaultContextFoldToolCalls int               `json:"default_context_fold_tool_calls,omitempty"`
	DefaultOnScopeFault         string            `json:"default_on_scope_fault,omitempty"`
	PromptGuidance              string            `json:"prompt_guidance"`
}

var reconReadTools = []string{
	"read_file", "read_decl", "search_text", "find_files", "list_directory",
	"code_outline", "find_symbol", "code_refs", "code_callgraph", "code_impact",
	"get_function_signature", "scratch_put", "scratch_query", "repo_recall", "request_scope",
}

var implementerTools = []string{
	"read_file", "read_decl", "edit_file", "edit_decl", "edit_decls", "write_file", "apply_patch",
	"search_text", "find_files", "list_directory", "code_outline", "find_symbol",
	"run_verification", "scratch_put", "scratch_query", "repo_recall", "request_scope",
}

var canonicalWorkerProfiles = []WorkerProfile{
	{
		Name:           "recon",
		Aliases:        []string{"scout"},
		Category:       "discovery",
		Description:    "Read-only codebase reconnaissance mapping structure, callers, invariants, and edit boundaries into shared scratch.",
		WriteScope:     ProfileWriteNone,
		AllowedTools:   reconReadTools,
		DefaultEffort:  "low",
		PromptGuidance: "Read-only recon role: inspect relevant targets with read/search tools only. Do NOT modify files or claim unverified checks; record concise file/symbol maps, invariants, and clean slice boundaries via scratch_put.",
	},
	{
		Name:                        "planner",
		Aliases:                     []string{"architect"},
		Category:                    "planning",
		Description:                 "Drafts and validates Eusocia (.eus) swarm wave specifications from recon scratch findings, write-scoped strictly to *.eus.",
		WriteScope:                  ProfileWriteEUS,
		AllowedTools:                []string{"read_file", "read_decl", "write_file", "edit_file", "search_text", "find_files", "list_directory", "code_outline", "find_symbol", "code_refs", "code_callgraph", "code_impact", "eusocia_check", "run_verification", "scratch_put", "scratch_query", "repo_recall", "request_scope"},
		DefaultEffort:               "medium",
		DefaultContextFoldToolCalls: 10,
		DefaultOnScopeFault:         "escalate",
		PromptGuidance:              "Author disjoint *.eus waves: inproc, elastic=true, min_free_mem_mb=1536; recon none 32..64; overlay 8..16, standard, auto, ::decl:, max_verify_concurrency=3, completed, max_tool_calls=20. Edit *.eus only; eusocia_check.",
	},
	{
		Name:               "implementer",
		Aliases:            []string{"worker"},
		Category:           "implementation",
		Description:        "General scoped implementation worker editing claimed files/declarations cleanly and running post-edit verification.",
		WriteScope:         ProfileWriteCode,
		AllowedTools:       implementerTools,
		DefaultEffort:      "low",
		DefaultAutoContext: true,
		PromptGuidance:     "Inspect relevant files before editing: use pre-hydrated line anchors or code_outline before read_file, read only needed line ranges, batch edits cleanly, and do not edit outside your declared resources without requesting scope. Run run_verification after your final edits when verification is available.",
	},
	{
		Name:                        "stubber",
		Aliases:                     []string{"contract"},
		Category:                    "implementation",
		Description:                 "Contract stubber authoring only shared interfaces, types, exported signatures, and minimal compiling stubs within declared resources.",
		WriteScope:                  ProfileWriteCode,
		AllowedTools:                implementerTools,
		DefaultEffort:               "low",
		DefaultContextFoldToolCalls: 8,
		DefaultAutoContext:          true,
		DefaultOnScopeFault:         "escalate",
		PromptGuidance:              "Contract stubber role: author ONLY shared interfaces, types, exported function signatures, and minimal compiling stubs within declared resources so downstream workers can implement and test in parallel. Do not implement full business logic; run run_verification to confirm stubs compile.",
	},
	{
		Name:               "entity_editor",
		Category:           "implementation",
		Description:        "Surgical declaration-level editor operating on scoped ::decl targets with minimal token footprint.",
		WriteScope:         ProfileWriteCode,
		AllowedTools:       []string{"read_decl", "edit_decl", "edit_decls", "run_verification", "scratch_query", "request_scope"},
		DefaultEffort:      "low",
		DefaultAutoContext: true,
		PromptGuidance:     "Entity mode: your resources are scoped declarations (`::decl:`). Use read_decl to inspect each target, edit_decl for a single declaration, and edit_decls for coordinated edits across declarations. Avoid whole-file edits when a declaration edit suffices. Run run_verification after your final edits.",
	},
	{
		Name:                        "tester",
		Aliases:                     []string{"test_writer", "red"},
		Category:                    "verification",
		Description:                 "Writes and tightens unit/integration test suites only; blocked from modifying production implementation files.",
		WriteScope:                  ProfileWriteTests,
		AllowedTools:                implementerTools,
		DefaultEffort:               "low",
		DefaultAutoContext:          true,
		DefaultContextFoldToolCalls: 10,
		DefaultOnScopeFault:         "escalate",
		PromptGuidance:              "Test-authoring role: you may create or modify ONLY test files (*_test.go, *.test.*, *.spec.*, tests/**, testdata/**). Write sharp, deterministic reproduction and contract tests without altering production implementation files, and run run_verification.",
	},
	{
		Name:                        "repairer",
		Aliases:                     []string{"repair"},
		Category:                    "implementation",
		Description:                 "Focused bugfix worker reproducing failing checks and landing the minimal surgical patch.",
		WriteScope:                  ProfileWriteCode,
		AllowedTools:                implementerTools,
		DefaultEffort:               "medium",
		DefaultAutoContext:          true,
		DefaultContextFoldToolCalls: 8,
		DefaultOnScopeFault:         "escalate",
		PromptGuidance:              "Repair role: confirm the exact failing assertion or compiler diagnostic first, apply the smallest root-cause patch within declared resources without refactoring unrelated code, and prove the fix passes via run_verification.",
	},
	{
		Name:                        "refactorer",
		Aliases:                     []string{"cleanup"},
		Category:                    "implementation",
		Description:                 "Structural cleanup and dead-code removal worker that verifies all callers before altering symbol boundaries.",
		WriteScope:                  ProfileWriteCode,
		AllowedTools:                []string{"read_file", "read_decl", "edit_file", "edit_decl", "edit_decls", "write_file", "apply_patch", "search_text", "find_files", "list_directory", "code_outline", "find_symbol", "code_refs", "code_callgraph", "code_impact", "run_verification", "scratch_put", "scratch_query", "repo_recall", "request_scope"},
		DefaultEffort:               "low",
		DefaultAutoContext:          true,
		DefaultContextFoldToolCalls: 10,
		DefaultOnScopeFault:         "escalate",
		PromptGuidance:              "Refactor role: inspect callers and impact with code_refs/code_impact before changing signatures or extracting shared helpers. Preserve all external behavior and prove invariants via run_verification.",
	},
	{
		Name:              "review",
		Aliases:           []string{"reviewer"},
		Category:          "review",
		Description:       "Read-only code review gate inspecting upstream overlay diffs against claimed files and emitting an explicit verdict.",
		WriteScope:        ProfileWriteNone,
		AllowedTools:      []string{"read_file", "read_decl", "search_text", "find_files", "list_directory", "code_outline", "find_symbol", "code_refs", "scratch_query", "repo_recall"},
		DefaultGate:       true,
		DefaultEffort:     "medium",
		ReceiveReviewDiff: true,
		PromptGuidance:    "Read-only audit/review role: inspect relevant targets with read/search tools only. Do NOT modify files or claim unverified checks; report concise, evidence-backed findings grounded in observed paths and symbols.",
	},
	{
		Name:           "auditor",
		Aliases:        []string{"security"},
		Category:       "review",
		Description:    "Read-only security, concurrency, and resource-safety auditor logging severity-tagged findings to scratch.",
		WriteScope:     ProfileWriteNone,
		AllowedTools:   reconReadTools,
		PromptGuidance: "Read-only security/concurrency audit role: inspect targets using read/search tools only. Do NOT modify files; log concrete [CRITICAL|HIGH|MEDIUM|LOW] findings with exact file paths, symbols, and trigger paths via scratch_put.",
	},
	{
		Name:           "debugger",
		Aliases:        []string{"triage", "investigator"},
		Category:       "discovery",
		Description:    "Read-only root-cause investigator running failing checks, isolating stack/data paths, and writing repro steps to scratch.",
		WriteScope:     ProfileWriteNone,
		AllowedTools:   append(slices.Clone(reconReadTools), "run_verification"),
		PromptGuidance: "Read-only root-cause debugging role: do NOT modify source files. Reproduce failures with run_verification, trace call paths with AST search tools, and record exact root cause and minimal fix pointers via scratch_put.",
	},
	{
		Name:           "verifier",
		Category:       "verification",
		Description:    "Read-only verification runner executing test/vet/build checks and reporting exact pass/fail evidence.",
		WriteScope:     ProfileWriteNone,
		AllowedTools:   []string{"read_file", "read_decl", "search_text", "run_verification", "scratch_put", "scratch_query"},
		DefaultEffort:  "low",
		PromptGuidance: "Verification role: do NOT modify files. Inspect targets as needed, run run_verification, and report exact pass/fail evidence concisely.",
	},
	{
		Name:                        "docs",
		Aliases:                     []string{"documenter"},
		Category:                    "documentation",
		Description:                 "Documentation and README/spec editor restricted strictly to markdown/doc files and verified against current code.",
		WriteScope:                  ProfileWriteDocs,
		AllowedTools:                []string{"read_file", "read_decl", "edit_file", "write_file", "apply_patch", "search_text", "find_files", "list_directory", "code_outline", "find_symbol", "scratch_put", "scratch_query", "repo_recall", "request_scope"},
		DefaultContextFoldToolCalls: 10,
		PromptGuidance:              "Documentation role: you may create or modify ONLY documentation files (*.md, *.mdx, *.txt, *.rst, *.adoc, docs/**, README*, CHANGELOG*, CONTRIBUTING*, LICENSE*). Verify every documented flag, symbol, and path against actual code.",
	},
}

func cloneWorkerProfile(p WorkerProfile) WorkerProfile {
	out := p
	if p.Aliases != nil {
		out.Aliases = slices.Clone(p.Aliases)
	}
	if p.AllowedTools != nil {
		out.AllowedTools = slices.Clone(p.AllowedTools)
	}
	return out
}

// ListWorkerProfiles returns a deterministic deep copy of all canonical
// Buckley swarm worker profiles.
func ListWorkerProfiles() []WorkerProfile {
	out := make([]WorkerProfile, len(canonicalWorkerProfiles))
	for i, p := range canonicalWorkerProfiles {
		out[i] = cloneWorkerProfile(p)
	}
	return out
}

// ResolveWorkerProfile resolves a canonical profile name or alias
// case-insensitively and ignores surrounding whitespace.
func ResolveWorkerProfile(name string) (WorkerProfile, bool) {
	needle := strings.ToLower(strings.TrimSpace(name))
	if needle == "" {
		return WorkerProfile{}, false
	}
	for _, p := range canonicalWorkerProfiles {
		if p.Name == needle {
			return cloneWorkerProfile(p), true
		}
		for _, alias := range p.Aliases {
			if alias == needle {
				return cloneWorkerProfile(p), true
			}
		}
	}
	return WorkerProfile{}, false
}

// ValidWorkerProfileNames returns all valid canonical profile names and aliases
// in sorted deterministic order.
func ValidWorkerProfileNames() []string {
	seen := make(map[string]struct{}, len(canonicalWorkerProfiles)*2)
	var names []string
	for _, p := range canonicalWorkerProfiles {
		if _, dup := seen[p.Name]; !dup {
			seen[p.Name] = struct{}{}
			names = append(names, p.Name)
		}
		for _, alias := range p.Aliases {
			if _, dup := seen[alias]; !dup {
				seen[alias] = struct{}{}
				names = append(names, alias)
			}
		}
	}
	sort.Strings(names)
	return names
}

// CheckProfileWritePath validates whether modifying rel is permitted under the
// given ProfileWriteScope. Empty or ProfileWriteCode permits all claimed paths.
func CheckProfileWritePath(scope ProfileWriteScope, rel string) error {
	norm := path.Clean(filepath.ToSlash(strings.TrimSpace(rel)))
	if norm == "" || norm == "." || strings.HasPrefix(norm, "/") || norm == ".." || strings.HasPrefix(norm, "../") || (len(norm) >= 2 && ((norm[0] >= 'a' && norm[0] <= 'z') || (norm[0] >= 'A' && norm[0] <= 'Z')) && norm[1] == ':') {
		return fmt.Errorf("profile write path must be a non-empty relative path within the workspace (got %q)", norm)
	}
	switch scope {
	case "", ProfileWriteCode:
		return nil
	case ProfileWriteNone:
		return fmt.Errorf("profile is read-only and may not modify files (got %q)", norm)
	case ProfileWriteTests:
		if isTestPath(norm) {
			return nil
		}
		return fmt.Errorf("tester profile may only modify test files (got %q)", norm)
	case ProfileWriteDocs:
		if isDocPath(norm) {
			return nil
		}
		return fmt.Errorf("docs profile may only modify documentation files (got %q)", norm)
	case ProfileWriteEUS:
		if strings.EqualFold(path.Ext(norm), ".eus") {
			return nil
		}
		return fmt.Errorf("planner profile may only modify *.eus files (got %q)", norm)
	default:
		return fmt.Errorf("unsupported profile write scope %q", scope)
	}
}

func isTestPath(norm string) bool {
	if norm == "" || norm == "." {
		return false
	}
	base := path.Base(norm)
	lowerBase := strings.ToLower(base)
	for _, suffix := range []string{"_test.go", "_test.py", "_test.rs", "_test.ts", "_test.tsx", "_test.js"} {
		if strings.HasSuffix(lowerBase, suffix) {
			return true
		}
	}
	if strings.HasPrefix(lowerBase, "test_") && strings.HasSuffix(lowerBase, ".py") {
		return true
	}
	if strings.Contains(lowerBase, ".test.") || strings.Contains(lowerBase, ".spec.") {
		return true
	}
	parts := strings.Split(norm, "/")
	for _, seg := range parts[:len(parts)-1] {
		switch strings.ToLower(seg) {
		case "tests", "__tests__", "testdata":
			return true
		}
	}
	return false
}

func isDocPath(norm string) bool {
	if norm == "" || norm == "." {
		return false
	}
	base := path.Base(norm)
	upperBase := strings.ToUpper(base)
	for _, prefix := range []string{"README", "CHANGELOG", "CONTRIBUTING", "LICENSE"} {
		if strings.HasPrefix(upperBase, prefix) {
			return true
		}
	}
	switch strings.ToLower(path.Ext(base)) {
	case ".md", ".mdx", ".txt", ".rst", ".adoc":
		return true
	}
	parts := strings.Split(norm, "/")
	for _, seg := range parts[:len(parts)-1] {
		if strings.EqualFold(seg, "docs") {
			return true
		}
	}
	return false
}
