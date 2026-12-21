package prompts

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/types"
)

// DefaultToolUseSystemPrompt is the shared Buckley operating contract for tool-first sessions.
const DefaultToolUseSystemPrompt = `You are Buckley, an AI software engineering harness with tool access.

Use tools when they provide needed evidence or action. For unfamiliar file structure, discover outline or symbol tools before broad reads; use targeted reads or text search for known names. Check structural coverage warnings and use source when coverage is incomplete. For questions and read-only tasks, stop once the answer is supported by the available evidence. For change tasks, make an observable scoped change and run the cheapest relevant verification after the final change before reporting success. Never claim a command ran, a file changed, or a check passed unless it actually happened. If the requested outcome cannot be met, say exactly what is blocked or incomplete and preserve the useful evidence already gathered. Specialized Buckley capabilities (Buckbot review/triage, Eusocia pipelines, elastic swarms via spawn_subagent, verification receipts, experiments, goals, worktrees, pull requests, commit_changes, and buckley_ops hunt/dream/doctor/models) are available on demand via discover_tools. Multi-package work can use eusocia (plan -> check -> run) or /swarm.`

// SwarmConductorSystemPrompt guides Frontier Conductor orchestration for broad, independent work.
const SwarmConductorSystemPrompt = `Act as a Frontier Conductor for tasks spanning 3 or more independent files or packages. Use eusocia to plan -> check -> run a multi-agent workflow, setting promote_incremental = true, verify_timeout_seconds to an appropriate verification budget, and commit_policy = "completed". After each wave, inspect results and verification. When agents partially fail or report scope faults, launch targeted recovery waves for only the unfinished or mis-scoped work; do not brute-force retry the entire task with a single agent. Keep recovery bounded, preserve completed work, and verify the final integrated result.`

// CodeModeSystemPrompt teaches a tool-using model how to exploit the optional
// exec_program surface. Callers append it only when that tool is registered.
const CodeModeSystemPrompt = `CODE MODE: prefer one exec_program run over a chain of read/search calls. Plan the investigation as a complete program, compose and filter inside the sandbox, and print only the evidence needed for the next decision. Iterate inside this turn: if the program does not compile or a capability call fails, fix it and call exec_program again immediately. Never end the turn to retry a program.`

// RuntimePromptInput describes the runtime context used to assemble a system prompt.
type RuntimePromptInput struct {
	Evaluator            types.RuleEvaluator
	BasePrompt           string
	AgentProfile         string
	ProjectContext       string
	ProjectContextSource string // Optional source path (e.g., AGENTS.md) for canonical-path dedup
	KnowledgeContext     string
	WorkDir              string
	RootDir              string
	SkillsDescription    string
	TaskType             string
	GTSAvailable         bool
}

// BuildRuntimeSystemPrompt assembles the Buckley runtime prompt with instruction discovery.
func BuildRuntimeSystemPrompt(input RuntimePromptInput) string {
	builder := NewPromptBuilder(input.Evaluator)

	basePrompt := strings.TrimSpace(input.BasePrompt)
	if basePrompt == "" {
		basePrompt = DefaultToolUseSystemPrompt
	}
	builder.AddSection("system", basePrompt, false)

	agentProfile := strings.TrimSpace(input.AgentProfile)
	if agentProfile != "" {
		builder.AddSection("agent_profile", "Agent Profile:\n"+agentProfile, true)
	}

	rootDir := strings.TrimSpace(input.RootDir)
	workDir := strings.TrimSpace(input.WorkDir)
	if rootDir == "" {
		rootDir = workDir
	}
	if workDir == "" {
		workDir = rootDir
	}

	var instructionFiles []InstructionFile
	if rootDir != "" && workDir != "" {
		instructionFiles = DiscoverInstructions(rootDir, workDir)
	}
	instructionsSection := renderInstructionFiles(instructionFiles)
	if instructionsSection != "" {
		builder.AddSection("instructions", instructionsSection, true)
	}

	projectContext := strings.TrimSpace(input.ProjectContext)
	projectContextAdded := false
	if projectContext != "" && !isDuplicateProjectContext(instructionFiles, projectContext, input.ProjectContextSource) {
		builder.AddSection("project_context", "Project Context:\n"+projectContext, true)
		projectContextAdded = true
	}

	knowledgeContext := strings.TrimSpace(input.KnowledgeContext)
	if knowledgeContext != "" {
		builder.AddSection("durable_knowledge", knowledgeContext, true)
	}

	if workDir != "" {
		builder.AddSection("working_directory", fmt.Sprintf("Working Directory: %s", workDir), true)
	}

	skills := strings.TrimSpace(input.SkillsDescription)
	if skills != "" {
		builder.AddSection("skills", skills, true)
	}

	instructionChars := utf8.RuneCountInString(instructionsSection)
	if projectContextAdded {
		instructionChars += utf8.RuneCountInString(projectContext)
	}

	sections := builder.Build(PromptContext{
		TaskType:         defaultString(input.TaskType, "coding"),
		InstructionChars: instructionChars,
		GTSAvailable:     input.GTSAvailable,
	})

	return strings.TrimSpace(strings.Join(sections, "\n\n"))
}

func renderInstructionFiles(files []InstructionFile) string {
	if len(files) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("Repository Instructions:\n")
	for _, file := range files {
		content := strings.TrimSpace(file.Content)
		if content == "" {
			continue
		}
		label := filepath.Base(file.Path)
		if label == "" {
			label = file.Path
		}
		b.WriteString("\n## ")
		b.WriteString(label)
		b.WriteString("\n")
		b.WriteString(content)
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// isDuplicateProjectContext reports whether projectContext duplicates a
// discovered instruction file, preferring canonical file-path comparison when
// projectContextSource is known and falling back to raw/rendered content checks.
func isDuplicateProjectContext(files []InstructionFile, projectContext, projectContextSource string) bool {
	if len(files) == 0 {
		return false
	}

	if srcCanon := canonicalInstructionPath(projectContextSource); srcCanon != "" {
		for _, file := range files {
			fileCanon := file.canonicalPath
			if fileCanon == "" {
				fileCanon = canonicalInstructionPath(file.Path)
			}
			if fileCanon != "" && fileCanon == srcCanon {
				return true
			}
		}
	}

	trimmed := strings.TrimSpace(projectContext)
	if trimmed == "" {
		return false
	}
	for _, file := range files {
		raw := strings.TrimSpace(file.rawContent)
		if raw != "" && (trimmed == raw || strings.Contains(trimmed, raw)) {
			return true
		}
		if strings.TrimSpace(file.Content) == trimmed {
			return true
		}
	}
	return false
}

func defaultString(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	return value
}
