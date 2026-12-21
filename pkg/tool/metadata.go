package tool

import "m31labs.dev/buckley/pkg/tool/builtin"

// Impact represents the impact level of a tool operation
type Impact string

const (
	ImpactReadOnly    Impact = "readonly"    // read, grep, glob - no modifications
	ImpactModifying   Impact = "modifying"   // edit, write - modifies files
	ImpactDestructive Impact = "destructive" // delete, git reset - destructive operations
)

// Cost represents the resource cost of a tool operation
type Cost string

const (
	CostFree      Cost = "free"      // bash, read - no API calls
	CostCheap     Cost = "cheap"     // grep, glob - minimal processing
	CostExpensive Cost = "expensive" // search (embeddings), compaction - uses LLM
)

// Category represents the functional category of a tool
type Category string

const (
	CategoryCodebase      Category = "codebase"      // grep, find_symbol, search
	CategoryGit           Category = "git"           // git_status, git_diff, git_log
	CategoryTesting       Category = "testing"       // run_tests, generate_test
	CategoryFilesystem    Category = "filesystem"    // read, write, edit, list
	CategoryRefactoring   Category = "refactoring"   // rename_symbol, extract_function
	CategoryDocumentation Category = "documentation" // generate_docstring, explain_code
	CategoryAnalysis      Category = "analysis"      // analyze_complexity, find_duplicates
	CategoryDelegation    Category = "delegation"    // buckley, subagent, codex
	CategoryBrowser       Category = "browser"       // headless_browse
	CategoryShell         Category = "shell"         // shell_command
	CategoryPlanning      Category = "planning"      // todo, checkpoint
)

// ToolMetadata contains rich metadata for enhanced UI display
type ToolMetadata struct {
	Category     Category // Functional category
	Intent       string   // Template for intent display: "Searching for {pattern} in {path}"
	Summary      string   // Template for result summary: "Found {count} matches in {files} files"
	Impact       Impact   // Operation impact level
	Cost         Cost     // Resource cost
	Verification bool     // True only for trusted tools that execute verification/checks
	ExampleUsage string   // Example of how to use this tool
}

// DefaultMetadata returns default metadata for tools without explicit metadata
func DefaultMetadata() ToolMetadata {
	return ToolMetadata{
		Category: CategoryFilesystem,
		Intent:   "Executing {tool}",
		Summary:  "Completed {tool}",
		Impact:   ImpactReadOnly,
		Cost:     CostFree,
	}
}

// RichTool is an optional interface that tools can implement for enhanced UI
// Tools that don't implement this will use default metadata
type RichTool interface {
	Tool
	Metadata() ToolMetadata
}

// TrustedVerificationTool marks in-process tools whose implementation is a
// trusted execution/check surface. Names and generic testing categories alone
// must not grant verification evidence because plugin/external tools can
// replace built-ins by name.
type TrustedVerificationTool interface {
	TrustedVerification() bool
}

type ConservativeMutationTool interface {
	ConservativeMutation() bool
}

// GetMetadata returns metadata for a tool, with fallback to defaults
func GetMetadata(t Tool) ToolMetadata {
	var metadata ToolMetadata
	if rt, ok := t.(RichTool); ok {
		metadata = rt.Metadata()
	} else if _, ok := t.(*builtin.WorkspaceVerificationTool); ok {
		metadata = ToolMetadata{Category: CategoryTesting, Impact: ImpactModifying, Cost: CostFree, Intent: "Running verification", Summary: "Verification completed"}
	} else if conservative, ok := t.(ConservativeMutationTool); ok && conservative.ConservativeMutation() {
		metadata = ToolMetadata{
			Category: CategoryExternal,
			Impact:   ImpactDestructive,
			Cost:     CostExpensive,
			Intent:   "Calling external tool",
			Summary:  "External tool call completed",
		}
	} else {
		metadata = inferMetadata(t)
	}
	if verifier, ok := t.(TrustedVerificationTool); ok && verifier.TrustedVerification() {
		metadata.Verification = true
	} else {
		metadata.Verification = false
	}
	return metadata
}

// toolMetadataOverrides holds per-tool metadata for tools whose real
// capability isn't reliably signalled by the generic name-substring rules
// below. run_code, for example, executes arbitrary Python/JS/Go/Bash and
// must carry the same category and impact as run_shell.
var toolMetadataOverrides = map[string]ToolMetadata{
	"read_resource":   {Category: CategoryCodebase, Impact: ImpactReadOnly, Cost: CostFree, Intent: "Reading {uri}", Summary: "Resource read"},
	"web_search":      {Category: CategoryBrowser, Impact: ImpactReadOnly, Cost: CostExpensive, Intent: "Searching the web for {query}", Summary: "Found {count} results"},
	"debug":           {Category: CategoryShell, Impact: ImpactDestructive, Cost: CostFree, Intent: "Debugging Go program", Summary: "Debugger request finished"},
	"structural_edit": {Category: CategoryRefactoring, Impact: ImpactModifying, Cost: CostFree, Intent: "Editing syntax in {path}", Summary: "Structural edit finished"},
	"language_server": {Category: CategoryRefactoring, Impact: ImpactModifying, Cost: CostFree, Intent: "Querying Go language server", Summary: "Language server request finished"},
	// commit_changes is a git-category operation that modifies the repository
	// and is expensive because Buckley's governed commit runtime calls the
	// configured default commit model. The name gives inferMetadata's
	// substring rules nothing to work with, and the tool cannot implement
	// RichTool from inside pkg/tool/builtin without an import cycle, so its
	// accurate metadata is pinned here declaratively (no init-time mutation).
	"commit_changes": {
		Category:     CategoryGit,
		Intent:       "Creating scoped commit",
		Summary:      "Governed commit created",
		Impact:       ImpactModifying,
		Cost:         CostExpensive,
		ExampleUsage: `commit_changes {"paths": ["cmd/buckley/commit.go"]}`,
	},
	"run_code": {
		Category: CategoryShell,
		Impact:   ImpactDestructive, // executes arbitrary code, same as run_shell
		Cost:     CostFree,
		Intent:   "Executing code snippet",
		Summary:  "Code snippet executed",
	},
	"run_tests": {
		Category: CategoryTesting,
		Impact:   ImpactReadOnly,
		Cost:     CostFree,
		Intent:   "Running tests",
		Summary:  "Tests completed",
	},
	"run_verification": {
		Category: CategoryTesting,
		Impact:   ImpactReadOnly,
		Cost:     CostFree,
		Intent:   "Running verification",
		Summary:  "Verification completed",
	},
	"generate_test": {
		Category: CategoryTesting,
		Impact:   ImpactModifying,
		Cost:     CostFree,
		Intent:   "Generating tests",
		Summary:  "Test generation completed",
	},
	"insert_text": {
		Category: CategoryFilesystem,
		Impact:   ImpactModifying,
		Cost:     CostFree,
		Intent:   "Inserting text",
		Summary:  "Text inserted",
	},
	"search_replace": {
		Category: CategoryFilesystem,
		Impact:   ImpactModifying,
		Cost:     CostFree,
		Intent:   "Replacing text",
		Summary:  "Text replaced",
	},
	"excel": {
		Category: CategoryFilesystem,
		Impact:   ImpactModifying,
		Cost:     CostFree,
		Intent:   "Working with spreadsheet",
		Summary:  "Spreadsheet operation completed",
	},
	"mark_conflict_resolved": {
		Category: CategoryGit,
		Impact:   ImpactModifying,
		Cost:     CostFree,
		Intent:   "Marking conflict resolved",
		Summary:  "Conflict resolution staged",
	},
	// code_callgraph, code_refs, and code_impact shell out to the canopy CLI
	// for read-only structural analysis. Explicit entries pin them to the
	// filesystem/read-only tier rather than relying on inferMetadata's
	// name-substring fallback.
	"code_callgraph": {
		Category: CategoryFilesystem,
		Impact:   ImpactReadOnly,
		Cost:     CostFree,
		Intent:   "Querying call graph",
		Summary:  "Call graph query completed",
	},
	"code_refs": {
		Category: CategoryFilesystem,
		Impact:   ImpactReadOnly,
		Cost:     CostFree,
		Intent:   "Finding symbol references",
		Summary:  "Reference query completed",
	},
	"code_impact": {
		Category: CategoryFilesystem,
		Impact:   ImpactReadOnly,
		Cost:     CostFree,
		Intent:   "Computing blast radius",
		Summary:  "Impact query completed",
	},
	"generate_docstring": {
		Category: CategoryDocumentation,
		Impact:   ImpactModifying,
		Cost:     CostFree,
		Intent:   "Generating documentation",
		Summary:  "Documentation generated",
	},
	"create_skill": {
		Category: CategoryFilesystem,
		Impact:   ImpactModifying,
		Cost:     CostFree,
		Intent:   "Creating skill",
		Summary:  "Skill created",
	},
	"manage_embeddings_index": {
		Category: CategoryCodebase,
		Impact:   ImpactModifying,
		Cost:     CostExpensive,
		Intent:   "Managing embeddings index",
		Summary:  "Embeddings index operation completed",
	},
	"invoke_codex": {
		Category: CategoryDelegation,
		Impact:   ImpactModifying,
		Cost:     CostExpensive,
		Intent:   "Delegating to Codex",
		Summary:  "Codex delegation completed",
	},
	"invoke_claude": {
		Category: CategoryDelegation,
		Impact:   ImpactModifying,
		Cost:     CostExpensive,
		Intent:   "Delegating to Claude",
		Summary:  "Claude delegation completed",
	},
	"invoke_buckley": {
		Category: CategoryDelegation,
		Impact:   ImpactModifying,
		Cost:     CostExpensive,
		Intent:   "Delegating to Buckley",
		Summary:  "Buckley delegation completed",
	},
	"spawn_subagent": {
		Category: CategoryDelegation,
		Impact:   ImpactModifying,
		Cost:     CostExpensive,
		Intent:   "Spawning subagent",
		Summary:  "Subagent completed",
	},
	"read_decl": {
		Category: CategoryFilesystem,
		Impact:   ImpactReadOnly,
		Cost:     CostFree,
		Intent:   "Reading declaration",
		Summary:  "Declaration read",
	},
	"edit_decl": {
		Category: CategoryFilesystem,
		Impact:   ImpactModifying,
		Cost:     CostFree,
		Intent:   "Editing declaration",
		Summary:  "Declaration edited",
	},
	"scratch_put": {
		Category: CategoryPlanning,
		Impact:   ImpactModifying,
		Cost:     CostFree,
		Intent:   "Storing scratch note",
		Summary:  "Scratch note stored",
	},
	"scratch_query": {
		Category: CategoryPlanning,
		Impact:   ImpactReadOnly,
		Cost:     CostFree,
		Intent:   "Querying scratch space",
		Summary:  "Scratch query completed",
	},
	"request_scope": {
		Category: CategoryPlanning,
		Impact:   ImpactModifying,
		Cost:     CostFree,
		Intent:   "Requesting scope from parent swarm",
		Summary:  "Scope request sent",
	},
	"buckbot": {
		Category:     CategoryAnalysis,
		Impact:       ImpactModifying,
		Cost:         CostExpensive,
		Intent:       "Running Buckbot review or triage",
		Summary:      "Buckbot command completed",
		ExampleUsage: `buckbot {"action": "review", "scope": "worktree"}`,
	},
	"eusocia": {
		Category:     CategoryDelegation,
		Impact:       ImpactModifying,
		Cost:         CostExpensive,
		Intent:       "Planning, checking, and running Eusocia swarms",
		Summary:      "Eusocia swarm workflow completed",
		ExampleUsage: `eusocia {"action":"plan","targets":["pkg/foo"],"goal":"..."} -> {"action":"check","path":"plan.eus"} -> {"action":"run","path":"plan.eus"}`,
	},
	"verify_receipt": {
		Category:     CategoryTesting,
		Impact:       ImpactReadOnly,
		Cost:         CostFree,
		Intent:       "Managing verification receipts",
		Summary:      "Verification receipt action completed",
		ExampleUsage: `verify_receipt {"action": "list"}`,
	},
	"experiment": {
		Category:     CategoryTesting,
		Impact:       ImpactModifying,
		Cost:         CostExpensive,
		Intent:       "Running Buckley experiment",
		Summary:      "Experiment action completed",
		ExampleUsage: `experiment {"action": "list"}`,
	},
	"goal": {
		Category:     CategoryPlanning,
		Impact:       ImpactModifying,
		Cost:         CostCheap,
		Intent:       "Managing durable Buckley goal",
		Summary:      "Goal action completed",
		ExampleUsage: `goal {"action": "list"}`,
	},
	"buckley_ops": {
		Category:     CategoryAnalysis,
		Impact:       ImpactModifying,
		Cost:         CostCheap,
		Intent:       "Running Buckley operational check",
		Summary:      "Buckley operational action completed",
		ExampleUsage: `buckley_ops {"action": "doctor"}`,
	},
	"worktree": {
		Category:     CategoryGit,
		Impact:       ImpactModifying,
		Cost:         CostFree,
		Intent:       "Managing git worktree",
		Summary:      "Worktree action completed",
		ExampleUsage: `worktree {"action": "list"}`,
	},
	"pull_request": {
		Category:     CategoryGit,
		Impact:       ImpactModifying,
		Cost:         CostCheap,
		Intent:       "Managing pull request",
		Summary:      "Pull request action completed",
		ExampleUsage: `pull_request {"action": "draft"}`,
	},
}

// inferMetadata attempts to infer reasonable metadata from tool name and description
func inferMetadata(t Tool) ToolMetadata {
	name := t.Name()
	if override, ok := toolMetadataOverrides[name]; ok {
		return override
	}

	metadata := DefaultMetadata()

	// Infer category from name
	switch {
	case contains(name, "git"):
		metadata.Category = CategoryGit
		metadata.Intent = "Running git operation"
		metadata.Summary = "Git operation completed"
	case contains(name, "test"):
		metadata.Category = CategoryTesting
		metadata.Intent = "Running tests"
		metadata.Summary = "Tests completed"
	case contains(name, "search", "grep", "find"):
		metadata.Category = CategoryCodebase
		metadata.Impact = ImpactReadOnly
		metadata.Intent = "Searching codebase"
		metadata.Summary = "Search completed"
	case contains(name, "read", "list", "get", "status"):
		metadata.Category = CategoryFilesystem
		metadata.Impact = ImpactReadOnly
		metadata.Intent = "Reading file"
		metadata.Summary = "Read completed"
	case contains(name, "write", "patch", "edit"):
		metadata.Category = CategoryFilesystem
		metadata.Impact = ImpactModifying
		metadata.Intent = "Modifying file"
		metadata.Summary = "File modified"
	case contains(name, "delete", "remove"):
		metadata.Category = CategoryFilesystem
		metadata.Impact = ImpactDestructive
		metadata.Intent = "Deleting file"
		metadata.Summary = "File deleted"
	case contains(name, "rename", "extract", "refactor"):
		metadata.Category = CategoryRefactoring
		metadata.Impact = ImpactModifying
		metadata.Intent = "Refactoring code"
		metadata.Summary = "Refactoring completed"
	case contains(name, "generate_docstring", "explain"):
		metadata.Category = CategoryDocumentation
		metadata.Intent = "Generating documentation"
		metadata.Summary = "Documentation generated"
	case contains(name, "analyze", "complexity", "duplicate"):
		metadata.Category = CategoryAnalysis
		metadata.Intent = "Analyzing code"
		metadata.Summary = "Analysis completed"
	case contains(name, "buckley", "subagent", "codex", "claude"):
		metadata.Category = CategoryDelegation
		metadata.Cost = CostExpensive
		metadata.Intent = "Delegating to agent"
		metadata.Summary = "Agent task completed"
	case contains(name, "browse", "browser"):
		metadata.Category = CategoryBrowser
		metadata.Intent = "Browsing URL"
		metadata.Summary = "Browser task completed"
	case contains(name, "shell", "command"):
		metadata.Category = CategoryShell
		metadata.Impact = ImpactDestructive // Shell commands can do anything
		metadata.Intent = "Executing shell command"
		metadata.Summary = "Command executed"
	case contains(name, "todo", "checkpoint"):
		metadata.Category = CategoryPlanning
		metadata.Intent = "Managing tasks"
		metadata.Summary = "Task list updated"
	}

	return metadata
}

// contains checks if any of the substrings are in the string (case insensitive)
func contains(s string, substrings ...string) bool {
	lower := toLower(s)
	for _, substr := range substrings {
		if containsSubstring(lower, toLower(substr)) {
			return true
		}
	}
	return false
}

func toLower(s string) string {
	result := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			result[i] = c + ('a' - 'A')
		} else {
			result[i] = c
		}
	}
	return string(result)
}

func containsSubstring(s, substr string) bool {
	if len(substr) == 0 {
		return true
	}
	if len(s) < len(substr) {
		return false
	}
	for i := 0; i <= len(s)-len(substr); i++ {
		match := true
		for j := 0; j < len(substr); j++ {
			if s[i+j] != substr[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
