package tool

import (
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/embeddings"
	"m31labs.dev/buckley/pkg/mission"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/telemetry"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func (r *Registry) registerBuiltins(cfg registryOptions) {
	register := func(tool Tool) {
		if cfg.builtinFilter == nil || cfg.builtinFilter(tool) {
			r.Register(tool)
		}
	}

	// Register built-in file tools
	register(&builtin.ReadFileTool{})
	register(&builtin.WriteFileTool{})
	register(&builtin.ListDirectoryTool{})
	register(&builtin.PatchFileTool{})
	register(&builtin.SearchTextTool{})
	register(&builtin.SearchReplaceTool{})
	register(&builtin.FindFilesTool{})
	register(&builtin.FileExistsTool{})
	register(&builtin.ExcelTool{})

	// Register built-in edit tools (with diff preview)
	register(&builtin.EditFileTool{})
	register(&builtin.InsertTextTool{})
	register(&builtin.DeleteLinesTool{})

	// Register built-in git tools
	register(&builtin.GitStatusTool{})
	register(&builtin.GitDiffTool{})
	register(&builtin.GitLogTool{})
	register(&builtin.GitBlameTool{})
	register(&builtin.ListMergeConflictsTool{})
	register(&builtin.MarkResolvedTool{})
	// Governed commit through Buckley's own commit runtime (no shell, no push)
	register(&builtin.CommitChangesTool{})
	register(&builtin.HeadlessBrowseTool{})
	register(&builtin.WebSearchTool{})
	register(&builtin.ResourceReadTool{Provider: builtin.WorkspaceResources{Lookup: func(name string) any {
		tool, _ := r.Get(name)
		return tool
	}}})
	register(&builtin.BrowserStartTool{})
	register(&builtin.BrowserNavigateTool{})
	register(&builtin.BrowserObserveTool{})
	register(&builtin.BrowserStreamTool{})
	register(&builtin.BrowserActTool{})
	register(&builtin.BrowserClipboardReadTool{})
	register(&builtin.BrowserClipboardWriteTool{})
	register(&builtin.BrowserCloseTool{})
	register(&builtin.ShellCommandTool{})
	register(&builtin.DynamicCodeTool{})

	// Delegation tools with guardrails (depth limits, rate limits, recursion prevention)
	// See pkg/tool/builtin/delegation_guard.go for safety implementation
	register(&builtin.CodexTool{})
	register(&builtin.ClaudeTool{})
	register(&builtin.BuckleyTool{})
	register(&builtin.SubagentTool{})

	// Register built-in code navigation tools
	register(&builtin.FindSymbolTool{})
	register(&builtin.FindReferencesTool{})
	register(&builtin.GetFunctionSignatureTool{})

	// Register canopy structural intelligence tools (call graph, refs, impact)
	register(&builtin.CodeOutlineTool{})
	register(&builtin.CodeCallgraphTool{})
	register(&builtin.CodeRefsTool{})
	register(&builtin.CodeImpactTool{})

	// Wave 1 declaration and swarm worker tools
	register(&builtin.ReadDeclTool{})
	register(&builtin.EditDeclTool{})
	register(&builtin.BatchEditDeclsTool{})
	register(builtin.NewScratchPutTool())
	register(builtin.NewScratchQueryTool())
	register(builtin.NewRepoRecallTool())
	register(builtin.NewRequestScopeTool())

	// Register built-in refactoring tools
	register(&builtin.RenameSymbolTool{})
	register(&builtin.LanguageServerTool{})
	register(&builtin.StructuralEditTool{})
	register(&builtin.DebugTool{})
	register(&builtin.ExtractFunctionTool{})

	// Register built-in code quality tools
	register(&builtin.AnalyzeComplexityTool{})
	register(&builtin.FindDuplicatesTool{})

	// Register built-in testing tools
	register(&builtin.RunTestsTool{})
	register(&builtin.GenerateTestTool{})

	// Register built-in documentation tools
	register(&builtin.GenerateDocstringTool{})
	register(&builtin.ExplainCodeTool{})

	// Register built-in skill authoring tool
	register(&builtin.CreateSkillTool{})

	// Register terminal editor helper
	register(&builtin.TerminalEditorTool{})

	// Register fluffy-ui agent tool for AI-driven UI automation
	register(&builtin.FluffyAgentTool{})

	// Governed interactive access to Buckley CLI and runtime surfaces
	register(&builtin.BuckbotTool{})
	register(&builtin.EusociaTool{})
	register(&builtin.VerifyReceiptTool{})
	register(&builtin.ExperimentTool{})
	register(&builtin.GoalTool{})
	register(&builtin.BuckleyOpsTool{})
	register(&builtin.WorktreeTool{})
	register(&builtin.PullRequestTool{})

	// Note: TODO tool is registered separately with SetTodoStore()
}

// Note: commit_changes UI metadata is declared in the toolMetadataOverrides
// map in metadata.go; there is no init-time mutation here.

// applyDefaultKinds sets ACP tool_call kinds for built-in tools.
func (r *Registry) applyDefaultKinds() {
	for name, kind := range defaultToolKinds() {
		if _, exists := r.tools[name]; exists {
			r.toolKinds[name] = kind
		}
	}
}

// defaultToolKinds returns the built-in tool name -> ACP tool_call kind map.
// Every key here must match the tool's actual Name() value, not a prior or
// assumed name -- renamed tools (apply_patch was patch_file,
// edit_file_terminal was terminal_editor, mark_conflict_resolved had no
// entry at all) silently fall out of applyDefaultKinds' existence guard and
// render as ACP kind "other" instead of their real kind. See
// TestApplyDefaultKinds_KeysMatchRegisteredTools.
func defaultToolKinds() map[string]string {
	return map[string]string{
		// File read tools
		"read_file":       "read",
		"read_resource":   "read",
		"web_search":      "fetch",
		"language_server": "edit",
		"structural_edit": "edit",
		"debug":           "execute",
		"list_directory":  "read",
		"find_files":      "search",
		"file_exists":     "read",
		"search_text":     "search",
		"excel":           "read",
		"lookup_context":  "read",

		// File edit tools
		"write_file":     "edit",
		"edit_file":      "edit",
		"insert_text":    "edit",
		"delete_lines":   "delete",
		"apply_patch":    "edit",
		"search_replace": "edit",

		// Git tools
		"git_status":             "read",
		"git_diff":               "read",
		"git_log":                "read",
		"git_blame":              "read",
		"list_merge_conflicts":   "read",
		"mark_conflict_resolved": "edit",
		"commit_changes":         "execute",

		// Code navigation
		"find_symbol":            "search",
		"find_references":        "search",
		"get_function_signature": "read",

		// Canopy structural intelligence
		"code_outline":   "read",
		"code_callgraph": "search",
		"code_refs":      "search",
		"code_impact":    "read",

		// Wave 1 declaration and swarm worker tools
		"read_decl":     "read",
		"edit_decl":     "edit",
		"edit_decls":    "edit",
		"scratch_put":   "edit",
		"scratch_query": "search",
		"repo_recall":   "search",
		"request_scope": "think",

		// Refactoring
		"rename_symbol":    "edit",
		"extract_function": "edit",

		// Analysis
		"analyze_complexity": "read",
		"find_duplicates":    "search",

		// Testing
		"run_tests":     "execute",
		"generate_test": "edit",

		// Documentation
		"generate_docstring": "edit",
		"explain_code":       "think",

		// Shell and dynamic code
		"run_shell": "execute",
		"run_code":  "execute",

		// Browser
		"browse_url":              "fetch",
		"browser_start":           "execute",
		"browser_navigate":        "fetch",
		"browser_observe":         "read",
		"browser_stream":          "read",
		"browser_act":             "execute",
		"browser_clipboard_read":  "read",
		"browser_clipboard_write": "edit",
		"browser_close":           "execute",

		// Delegation
		"invoke_codex":   "execute",
		"invoke_claude":  "execute",
		"invoke_buckley": "execute",
		"spawn_subagent": "execute",

		// Misc
		"create_skill":       "edit",
		"edit_file_terminal": "execute",
		"todo":               "edit",
		"fluffy_agent":       "execute",

		// Governed Buckley CLI and orchestration surfaces
		"buckbot":        "execute",
		"eusocia":        "execute",
		"verify_receipt": "execute",
		"experiment":     "execute",
		"goal":           "execute",
		"buckley_ops":    "execute",
		"worktree":       "execute",
		"pull_request":   "execute",
	}
}

// EnableTelemetry wires telemetry events for selected built-in tools.
func (r *Registry) EnableTelemetry(hub *telemetry.Hub, sessionID string) {
	r.mu.Lock()
	r.telemetryHub = hub
	r.telemetrySession = sessionID
	tools := make([]Tool, 0, len(r.tools))
	for _, current := range r.tools {
		tools = append(tools, current)
	}
	r.mu.Unlock()
	for _, current := range tools {
		if setter, ok := current.(interface {
			SetTelemetry(*telemetry.Hub, string)
		}); ok {
			setter.SetTelemetry(hub, sessionID)
		}
	}
}

// EnableMissionControl configures mission-control-backed approvals for mutating tools.
// When requireApproval is true, write_file/apply_patch will block until approved.
func (r *Registry) EnableMissionControl(store *mission.Store, agentID string, requireApproval bool, timeout time.Duration) {
	if store == nil {
		return
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.missionStore = store
	r.missionAgent = agentID
	r.missionTimeout = timeout
	r.requireMissionApproval = requireApproval
}

// UpdateMissionSession updates the active session used when recording pending changes.
func (r *Registry) UpdateMissionSession(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.missionSession = strings.TrimSpace(sessionID)
}

// UpdateMissionAgent updates the agent identifier recorded alongside pending changes.
func (r *Registry) UpdateMissionAgent(agentID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.missionAgent = strings.TrimSpace(agentID)
}

// UpdateTelemetrySession updates the active session used for telemetry fan-out.
func (r *Registry) UpdateTelemetrySession(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.telemetrySession = sessionID
}

// SetTodoStore initializes the TODO tool with a storage backend
func (r *Registry) SetTodoStore(store builtin.TodoStore) {
	r.Register(&builtin.TodoTool{Store: store})
}

// SetCompactionManager registers the compact_context tool.
func (r *Registry) SetCompactionManager(compactor builtin.Compactor) {
	if r == nil || compactor == nil {
		return
	}
	r.Register(builtin.NewCompactContextTool(compactor))
}

// GetTodoTool returns the registered TodoTool, or nil if not registered
func (r *Registry) GetTodoTool() *builtin.TodoTool {
	t, ok := r.Get("todo")
	if !ok {
		return nil
	}
	if todoTool, ok := t.(*builtin.TodoTool); ok {
		return todoTool
	}
	return nil
}

// ConfigureTodoPlanning enables planning capabilities on the TodoTool
func (r *Registry) ConfigureTodoPlanning(llmClient builtin.PlanningClient, planningModel string) {
	if todoTool := r.GetTodoTool(); todoTool != nil {
		todoTool.LLMClient = llmClient
		todoTool.PlanningModel = planningModel
	}
}

// EnableSemanticSearch registers semantic search tools
func (r *Registry) EnableSemanticSearch(searcher *embeddings.Searcher) {
	if searcher == nil {
		return
	}
	r.Register(builtin.NewSemanticSearchTool(searcher))
	r.Register(builtin.NewIndexManagementTool(searcher))
}

// EnableCodeIndex registers context lookup tools backed by storage.
func (r *Registry) EnableCodeIndex(store *storage.Store) {
	if store == nil {
		return
	}
	r.Register(&builtin.LookupContextTool{Store: store})
	if tool, ok := r.Get("find_symbol"); ok {
		if fs, ok := tool.(*builtin.FindSymbolTool); ok {
			fs.Store = store
			return
		}
	}
	r.Register(&builtin.FindSymbolTool{Store: store})
}
