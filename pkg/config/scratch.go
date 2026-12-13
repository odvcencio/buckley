package config

import (
	"os"
	"strings"
)

type ScratchConfig struct {
	Enabled     *bool  `yaml:"enabled,omitempty"`
	Path        string `yaml:"path,omitempty"`
	MaxEntries  int    `yaml:"max_entries,omitempty"`
	Embedder    string `yaml:"embedder,omitempty"`
	EmbedderDim int    `yaml:"embedder_dim,omitempty"`
	ModelsDir   string `yaml:"models_dir,omitempty"`
}

func (c ScratchConfig) IsEnabled() bool {
	if c.Enabled != nil && !*c.Enabled {
		return false
	}
	if scratchEnvIsTruthy(os.Getenv("BUCKLEY_SCRATCH_DISABLED")) {
		return false
	}
	if scratchEnvIsFalsy(os.Getenv("BUCKLEY_SCRATCH")) {
		return false
	}
	return true
}

// EffectiveEmbedder returns BUCKLEY_SCRATCH_EMBEDDER when set, otherwise c.Embedder.
func (c ScratchConfig) EffectiveEmbedder() string {
	if v := strings.TrimSpace(os.Getenv("BUCKLEY_SCRATCH_EMBEDDER")); v != "" {
		return v
	}
	return strings.TrimSpace(c.Embedder)
}

// EffectiveModelsDir returns BUCKLEY_SCRATCH_MODELS_DIR when set, otherwise c.ModelsDir.
func (c ScratchConfig) EffectiveModelsDir() string {
	if v := strings.TrimSpace(os.Getenv("BUCKLEY_SCRATCH_MODELS_DIR")); v != "" {
		return v
	}
	return strings.TrimSpace(c.ModelsDir)
}

func scratchEnvIsTruthy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func scratchEnvIsFalsy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "0", "false", "no", "off":
		return true
	default:
		return false
	}
}
