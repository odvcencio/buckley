package config

import "os"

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
