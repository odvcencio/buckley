package config

import (
	"os"
	"strings"
)

type EmbeddingsConfig struct {
	Enabled   *bool  `yaml:"enabled,omitempty"`
	Model     string `yaml:"model,omitempty"`
	Dim       int    `yaml:"dim,omitempty"`
	ModelsDir string `yaml:"models_dir,omitempty"`
}

func (c EmbeddingsConfig) IsEnabled() bool {
	if c.Enabled != nil && !*c.Enabled {
		return false
	}
	if scratchEnvIsTruthy(os.Getenv("BUCKLEY_EMBEDDINGS_DISABLED")) {
		return false
	}
	if scratchEnvIsFalsy(os.Getenv("BUCKLEY_EMBEDDINGS")) {
		return false
	}
	return true
}

// EffectiveModel returns BUCKLEY_EMBEDDINGS_MODEL when set, otherwise c.Model.
func (c EmbeddingsConfig) EffectiveModel() string {
	if v := strings.TrimSpace(os.Getenv("BUCKLEY_EMBEDDINGS_MODEL")); v != "" {
		return v
	}
	return strings.TrimSpace(c.Model)
}

// EffectiveModelsDir returns BUCKLEY_EMBEDDINGS_MODELS_DIR when set, otherwise c.ModelsDir.
func (c EmbeddingsConfig) EffectiveModelsDir() string {
	if v := strings.TrimSpace(os.Getenv("BUCKLEY_EMBEDDINGS_MODELS_DIR")); v != "" {
		return v
	}
	return strings.TrimSpace(c.ModelsDir)
}
