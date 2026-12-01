package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/types"
)

func TestDiscoverInstructions_Dedup(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "subdir")
	os.MkdirAll(sub, 0o755)

	content := []byte("# Instructions\nDo the thing.\n")
	os.WriteFile(filepath.Join(root, "CLAUDE.md"), content, 0o644)
	os.WriteFile(filepath.Join(sub, "CLAUDE.md"), content, 0o644)

	files := DiscoverInstructions(root, sub)
	if len(files) != 1 {
		t.Errorf("expected 1 unique file (deduped), got %d", len(files))
	}
}

func TestDiscoverInstructions_MultipleFiles(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte("global"), 0o644)
	os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("agents"), 0o644)

	files := DiscoverInstructions(root, root)
	if len(files) != 2 {
		t.Errorf("expected 2 files, got %d", len(files))
	}
}

func TestDiscoverInstructions_WalksUp(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "a", "b")
	os.MkdirAll(sub, 0o755)

	os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte("root instructions"), 0o644)
	os.WriteFile(filepath.Join(sub, "CLAUDE.md"), []byte("sub instructions"), 0o644)

	files := DiscoverInstructions(root, sub)
	if len(files) != 2 {
		t.Errorf("expected 2 files (different content), got %d", len(files))
	}
}

func TestPromptBuilder_BudgetEnforcement(t *testing.T) {
	builder := NewPromptBuilder(nil)
	bigContent := strings.Repeat("x", 15000)
	builder.AddSection("instructions", bigContent, true)

	sections := builder.Build(PromptContext{InstructionChars: 15000})
	total := 0
	for _, s := range sections {
		total += len(s)
	}
	if total > MaxTotalInstructionChars+20 { // +20 for "[truncated]" + newline
		t.Errorf("total chars = %d, exceeds max %d", total, MaxTotalInstructionChars)
	}
}

func TestPromptBuilder_BudgetScopesToInstructionsAndPreservesWorkingDirAndSkills(t *testing.T) {
	builder := NewPromptBuilder(nil)
	builder.AddSection("system", "Core system contract", false)
	builder.AddSection("instructions", strings.Repeat("a", MaxTotalInstructionChars+500), true)
	builder.AddSection("project_context", "Overflow project context", true)
	builder.AddSection("working_directory", "Working Directory: /workspace/repo", true)
	builder.AddSection("skills", "Skills:\n- deploy\n- audit", true)

	sections := builder.Build(PromptContext{InstructionChars: MaxTotalInstructionChars + 500})
	joined := strings.Join(sections, "\n\n")

	if !strings.Contains(joined, "Working Directory: /workspace/repo") {
		t.Fatalf("working_directory was dropped when instructions exceeded budget")
	}
	if !strings.Contains(joined, "Skills:\n- deploy\n- audit") {
		t.Fatalf("skills section was dropped when instructions exceeded budget")
	}
	if strings.Contains(joined, "Overflow project context") {
		t.Fatalf("overflowing project_context should have been skipped once instruction budget was exhausted")
	}
}

func TestPromptBuilder_RuneSafeTruncation(t *testing.T) {
	// Multi-byte UTF-8 characters (3 bytes each) must never be split mid-rune.
	multiByte := strings.Repeat("界", MaxTotalInstructionChars+50)
	builder := NewPromptBuilder(nil)
	builder.AddSection("instructions", multiByte, true)

	sections := builder.Build(PromptContext{InstructionChars: utf8.RuneCountInString(multiByte)})
	if len(sections) != 1 {
		t.Fatalf("sections len = %d, want 1", len(sections))
	}
	if !utf8.ValidString(sections[0]) {
		t.Fatalf("truncated section is not valid UTF-8")
	}
	if !strings.HasSuffix(sections[0], "\n[truncated]") {
		t.Fatalf("expected truncation marker")
	}
	trimmed := strings.TrimSuffix(sections[0], "\n[truncated]")
	if got := utf8.RuneCountInString(trimmed); got != MaxTotalInstructionChars {
		t.Fatalf("truncated rune count = %d, want %d", got, MaxTotalInstructionChars)
	}
}

func TestDiscoverInstructions_EnforcesPerFileLimitRuneSafely(t *testing.T) {
	root := t.TempDir()
	// 4-byte emoji repeated past MaxInstructionFileChars.
	content := strings.Repeat("🚀", MaxInstructionFileChars+100)
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	files := DiscoverInstructions(root, root)
	if len(files) != 1 {
		t.Fatalf("files len = %d, want 1", len(files))
	}
	if !utf8.ValidString(files[0].Content) {
		t.Fatalf("discovered instruction content is not valid UTF-8")
	}
	if !strings.HasSuffix(files[0].Content, "\n[truncated]") {
		t.Fatalf("expected per-file truncation marker")
	}
	trimmed := strings.TrimSuffix(files[0].Content, "\n[truncated]")
	if got := utf8.RuneCountInString(trimmed); got != MaxInstructionFileChars {
		t.Fatalf("per-file rune count = %d, want %d", got, MaxInstructionFileChars)
	}
}

func TestPromptBuilder_WithEvaluator(t *testing.T) {
	eval := &mockAssemblyEvaluator{omitInstructions: true}
	builder := NewPromptBuilder(eval)
	builder.AddSection("system", "system prompt", false)
	builder.AddSection("instructions", "user instructions", true)
	builder.AddSection("working_directory", "Working Directory: /tmp/project", true)

	sections := builder.Build(PromptContext{})
	for _, s := range sections {
		if strings.Contains(s, "user instructions") {
			t.Error("expected instructions section to be omitted")
		}
	}
	if len(sections) != 2 {
		t.Errorf("expected 2 sections (system + working directory), got %d", len(sections))
	}
}

type mockAssemblyEvaluator struct {
	omitInstructions bool
}

func (m *mockAssemblyEvaluator) EvalStrategy(domain, name string, facts map[string]any) (types.StrategyResult, error) {
	return types.StrategyResult{Params: map[string]any{
		"omit_instructions":   m.omitInstructions,
		"include_gts_context": false,
		"max_chars":           float64(MaxTotalInstructionChars),
	}}, nil
}
