package prompts

import (
	"bytes"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/types"
)

const (
	MaxInstructionFileChars  = 4000
	MaxTotalInstructionChars = 12000
)

// PromptContext provides facts for arbiter-governed prompt assembly.
type PromptContext struct {
	TaskType         string
	InstructionChars int
	GTSAvailable     bool
}

// PromptSection is a named section of the system prompt.
type PromptSection struct {
	Name    string
	Content string
	Dynamic bool
}

// InstructionFile is a discovered instruction file.
type InstructionFile struct {
	Path          string
	Content       string
	canonicalPath string
	rawContent    string
}

// PromptBuilder assembles prompts with arbiter-governed section inclusion.
type PromptBuilder struct {
	sections  []PromptSection
	evaluator types.RuleEvaluator
}

// NewPromptBuilder creates a prompt builder. evaluator may be nil (include all sections).
func NewPromptBuilder(evaluator types.RuleEvaluator) *PromptBuilder {
	return &PromptBuilder{evaluator: evaluator}
}

// AddSection adds a named section to the builder.
func (b *PromptBuilder) AddSection(name, content string, dynamic bool) {
	b.sections = append(b.sections, PromptSection{
		Name: name, Content: content, Dynamic: dynamic,
	})
}

// Build assembles the final prompt sections, governed by session/prompt_assembly.arb.
func (b *PromptBuilder) Build(ctx PromptContext) []string {
	if b.evaluator != nil {
		result, err := b.evaluator.EvalStrategy("session/prompt_assembly", "assembly_policy", map[string]any{
			"task_type":         ctx.TaskType,
			"instruction_chars": ctx.InstructionChars,
			"gts_available":     ctx.GTSAvailable,
		})
		if err == nil {
			return b.buildWithPolicy(result)
		}
	}
	return b.buildAll()
}

func (b *PromptBuilder) buildWithPolicy(result types.StrategyResult) []string {
	maxChars := result.Int("max_chars")
	if maxChars <= 0 {
		maxChars = MaxTotalInstructionChars
	}
	return b.buildSections(maxChars, func(name string) bool {
		return result.Bool("omit_" + name)
	})
}

func (b *PromptBuilder) buildAll() []string {
	return b.buildSections(MaxTotalInstructionChars, nil)
}

func (b *PromptBuilder) buildSections(maxInstructionChars int, omit func(string) bool) []string {
	var out []string
	instructionChars := 0

	for _, section := range b.sections {
		if omit != nil && omit(section.Name) {
			continue
		}
		content := section.Content
		if isInstructionBudgetSection(section.Name) {
			runeCount := utf8.RuneCountInString(content)
			if instructionChars+runeCount > maxInstructionChars {
				remaining := maxInstructionChars - instructionChars
				if remaining <= 0 {
					// Skip overflowing instruction sections without dropping
					// subsequent non-instruction sections (e.g. working_directory, skills).
					continue
				}
				truncated, _ := truncateRunes(content, remaining)
				content = truncated + "\n[truncated]"
				instructionChars = maxInstructionChars
			} else {
				instructionChars += runeCount
			}
		}
		out = append(out, content)
	}
	return out
}

func isInstructionBudgetSection(name string) bool {
	switch name {
	case "instructions", "project_context":
		return true
	default:
		return false
	}
}

// truncateRunes returns the prefix of s containing at most maxRunes UTF-8 runes,
// along with whether truncation occurred.
func truncateRunes(s string, maxRunes int) (string, bool) {
	if maxRunes <= 0 {
		return "", len(s) > 0
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i], true
		}
		count++
	}
	return s, false
}

func canonicalInstructionPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

// DiscoverInstructions walks from cwd to root, finding and deduplicating instruction files
// by canonical path and content while enforcing MaxInstructionFileChars per file.
func DiscoverInstructions(root, cwd string) []InstructionFile {
	var files []InstructionFile
	seenPaths := map[string]bool{}
	seenHashes := map[uint64]bool{}
	candidates := []string{"CLAUDE.md", "CLAUDE.local.md", ".claude/instructions.md", "AGENTS.md"}

	canonicalRoot := canonicalInstructionPath(root)
	for dir := cwd; ; dir = filepath.Dir(dir) {
		for _, name := range candidates {
			path := filepath.Join(dir, name)
			canon := canonicalInstructionPath(path)
			if canon != "" && seenPaths[canon] {
				continue
			}
			content, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			h := fnv.New64a()
			h.Write(bytes.TrimSpace(content))
			hash := h.Sum64()
			if seenHashes[hash] {
				continue
			}
			if canon != "" {
				seenPaths[canon] = true
			}
			seenHashes[hash] = true

			raw := string(content)
			rendered := raw
			if truncated, didTruncate := truncateRunes(raw, MaxInstructionFileChars); didTruncate {
				rendered = truncated + "\n[truncated]"
			}
			files = append(files, InstructionFile{
				Path:          path,
				Content:       rendered,
				canonicalPath: canon,
				rawContent:    raw,
			})
		}
		if dir == root || (canonicalRoot != "" && canonicalInstructionPath(dir) == canonicalRoot) || dir == filepath.Dir(dir) {
			break
		}
	}
	return files
}
