package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildRuntimeSystemPrompt_IncludesRuntimeContext(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "subdir")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Use focused edits."), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	prompt := BuildRuntimeSystemPrompt(RuntimePromptInput{
		BasePrompt:        "Base prompt",
		AgentProfile:      "Agent: verifier\nAgent Instructions:\nRun tests.",
		ProjectContext:    "Project context block",
		KnowledgeContext:  "Hyphae Project Knowledge:\n- Available: hypha://m31labs/buckley",
		WorkDir:           workDir,
		RootDir:           root,
		SkillsDescription: "Skills:\n- Example skill",
		TaskType:          "coding",
	})

	for _, want := range []string{
		"Base prompt",
		"Agent Profile:\nAgent: verifier",
		"Agent Instructions:\nRun tests.",
		"Repository Instructions:",
		"Use focused edits.",
		"Project Context:\nProject context block",
		"Hyphae Project Knowledge:\n- Available: hypha://m31labs/buckley",
		"Working Directory: " + workDir,
		"Skills:\n- Example skill",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected prompt to contain %q\nfull prompt:\n%s", want, prompt)
		}
	}
}

func TestDefaultToolUseSystemPromptOutcomeFirst(t *testing.T) {
	t.Parallel()

	for _, want := range []string{
		"questions and read-only tasks",
		"observable scoped change",
		"cheapest relevant verification after the final change",
		"Never claim",
		"blocked or incomplete",
		"eusocia",
	} {
		if !strings.Contains(DefaultToolUseSystemPrompt, want) {
			t.Fatalf("default tool-use prompt missing %q:\n%s", want, DefaultToolUseSystemPrompt)
		}
	}
	for _, old := range []string{"Always take action with tools", "MUST use tools"} {
		if strings.Contains(DefaultToolUseSystemPrompt, old) {
			t.Fatalf("default tool-use prompt retained old pressure %q:\n%s", old, DefaultToolUseSystemPrompt)
		}
	}
}

func TestSwarmConductorSystemPrompt(t *testing.T) {
	t.Parallel()

	if strings.TrimSpace(SwarmConductorSystemPrompt) == "" {
		t.Fatal("swarm conductor prompt must not be empty")
	}
	for _, want := range []string{"eusocia", "promote_incremental"} {
		if !strings.Contains(SwarmConductorSystemPrompt, want) {
			t.Errorf("swarm conductor prompt missing %q:\n%s", want, SwarmConductorSystemPrompt)
		}
	}
}

func TestBuildRuntimeSystemPrompt_UsesSharedDefaultToolUsePrompt(t *testing.T) {
	t.Parallel()

	prompt := BuildRuntimeSystemPrompt(RuntimePromptInput{})
	if prompt != DefaultToolUseSystemPrompt {
		t.Fatalf("default runtime prompt = %q, want shared default %q", prompt, DefaultToolUseSystemPrompt)
	}
}

func TestBuildRuntimeSystemPrompt_DedupesProjectContextFromInstructionFile(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "nested")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	const shared = "Same context content"
	if err := os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte(shared), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	prompt := BuildRuntimeSystemPrompt(RuntimePromptInput{
		BasePrompt:     "Base prompt",
		ProjectContext: shared,
		WorkDir:        workDir,
		RootDir:        root,
	})

	if strings.Count(prompt, shared) != 1 {
		t.Fatalf("expected shared content to appear once, got %d occurrences\nfull prompt:\n%s", strings.Count(prompt, shared), prompt)
	}
	if strings.Contains(prompt, "Project Context:\n"+shared) {
		t.Fatalf("expected duplicate project context to be omitted\nfull prompt:\n%s", prompt)
	}
}

func TestBuildRuntimeSystemPrompt_DedupesAgentsMDByCanonicalSourcePath(t *testing.T) {
	root := t.TempDir()
	agentsPath := filepath.Join(root, "AGENTS.md")
	if err := os.WriteFile(agentsPath, []byte("## Project Summary\nOriginal AGENTS text."), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Simulate context.Loader passing a differently formatted summary derived
	// from the exact same AGENTS.md via symlink/relative path.
	symlinkPath := filepath.Join(root, "AGENTS-link.md")
	if err := os.Symlink(agentsPath, symlinkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	prompt := BuildRuntimeSystemPrompt(RuntimePromptInput{
		BasePrompt:           "Base prompt",
		ProjectContext:       "# Project Context\n\n**Summary:** Original AGENTS text.",
		ProjectContextSource: symlinkPath,
		WorkDir:              root,
		RootDir:              root,
		SkillsDescription:    "Skills:\n- review",
	})

	if strings.Contains(prompt, "Project Context:\n# Project Context") {
		t.Fatalf("expected AGENTS.md sourced project_context to be deduplicated by canonical path:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Original AGENTS text.") {
		t.Fatalf("expected AGENTS.md instructions to remain included:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Working Directory: "+root) || !strings.Contains(prompt, "Skills:\n- review") {
		t.Fatalf("expected working_directory and skills to be preserved:\n%s", prompt)
	}
}

func TestBuildRuntimeSystemPrompt_DedupesLargeTruncatedAgentsMD(t *testing.T) {
	root := t.TempDir()
	largeAgents := "UNIQUE_AGENTS_MARKER " + strings.Repeat("x", MaxInstructionFileChars+500)
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(largeAgents), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	prompt := BuildRuntimeSystemPrompt(RuntimePromptInput{
		BasePrompt:        "Base prompt",
		ProjectContext:    largeAgents,
		WorkDir:           root,
		RootDir:           root,
		SkillsDescription: "Skills:\n- test",
	})

	if got := strings.Count(prompt, "UNIQUE_AGENTS_MARKER"); got != 1 {
		t.Fatalf("expected large AGENTS.md to appear once even after per-file truncation, got %d", got)
	}
	if !strings.Contains(prompt, "Working Directory: "+root) || !strings.Contains(prompt, "Skills:\n- test") {
		t.Fatalf("expected working_directory and skills to survive large instructions")
	}
}
