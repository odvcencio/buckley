package context

import (
	"os"
	"path/filepath"
	"strings"
)

// ProjectContext holds parsed AGENTS.md content
type ProjectContext struct {
	Summary    string
	Rules      []string
	Guidelines []string
	SubAgents  map[string]*SubAgentSpec
	TechStack  map[string]string
	Loaded     bool
	RawContent string // Full content for fallback when parsing yields empty
	SourcePath string // Canonical path to the loaded AGENTS.md file
}

// SubAgentSpec defines a sub-agent from AGENTS.md
type SubAgentSpec struct {
	Name         string
	Description  string
	Model        string
	Tools        []string
	MaxCost      float64
	Instructions string
}

// Loader handles AGENTS.md loading and parsing
type Loader struct {
	rootPath string
}

// NewLoader creates a new context loader
func NewLoader(rootPath string) *Loader {
	return &Loader{rootPath: rootPath}
}

// Load attempts to load AGENTS.md from project root
func (l *Loader) Load() (*ProjectContext, error) {
	agentsPath := filepath.Join(l.rootPath, "AGENTS.md")

	// Check if file exists
	if _, err := os.Stat(agentsPath); os.IsNotExist(err) {
		return &ProjectContext{Loaded: false}, nil
	}

	content, err := os.ReadFile(agentsPath)
	if err != nil {
		return nil, err
	}

	// Parse markdown content
	ctx := &ProjectContext{
		Loaded:     true,
		SubAgents:  make(map[string]*SubAgentSpec),
		TechStack:  make(map[string]string),
		RawContent: string(content), // Store raw content for fallback
		SourcePath: canonicalContextPath(agentsPath),
	}

	return l.parseContent(string(content), ctx)
}

func canonicalContextPath(path string) string {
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

// parseContent extracts structured information from markdown
func (l *Loader) parseContent(content string, ctx *ProjectContext) (*ProjectContext, error) {
	parser := newAgentsParser(ctx)
	for _, line := range strings.Split(content, "\n") {
		parser.processLine(strings.TrimSpace(line))
	}
	ctx.Summary = strings.TrimSpace(ctx.Summary)
	return ctx, nil
}

// parseSubAgentField parses a sub-agent field like "- **Model:** gpt-4"
// extractValue extracts the value after a markdown bold label
func extractValue(line, label string) string {
	parts := strings.SplitN(line, label, 2)
	if len(parts) < 2 {
		return ""
	}
	return strings.TrimSpace(parts[1])
}
