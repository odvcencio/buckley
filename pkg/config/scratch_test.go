package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func boolPtrScratchForTest(v bool) *bool { return &v }

func TestScratchConfig_IsEnabledDefaultsToTrue(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")

	if !(ScratchConfig{}).IsEnabled() {
		t.Fatal("zero ScratchConfig must be enabled by default")
	}
	if !(Config{}).Scratch.IsEnabled() {
		t.Fatal("zero Config.Scratch must be enabled by default")
	}
	if !DefaultConfig().Scratch.IsEnabled() {
		t.Fatal("DefaultConfig().Scratch must be enabled by default")
	}
}

func TestScratchConfig_IsEnabledFromYAML(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")

	tests := []struct {
		name string
		doc  string
		want bool
	}{
		{name: "enabled false", doc: "scratch:\n  enabled: false\n", want: false},
		{name: "enabled true", doc: "scratch:\n  enabled: true\n", want: true},
		{name: "enabled omitted", doc: "scratch:\n  path: /tmp/scratch\n  max_entries: 42\n", want: true},
		{name: "scratch omitted", doc: "models: {}\n", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg Config
			if err := yaml.Unmarshal([]byte(tt.doc), &cfg); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got := cfg.Scratch.IsEnabled(); got != tt.want {
				t.Errorf("IsEnabled() = %v, want %v", got, tt.want)
			}
		})
	}

	var cfg Config
	if err := yaml.Unmarshal([]byte("scratch:\n  path: /tmp/scratch\n  max_entries: 42\n"), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Scratch.Path != "/tmp/scratch" {
		t.Errorf("Path = %q, want %q", cfg.Scratch.Path, "/tmp/scratch")
	}
	if cfg.Scratch.MaxEntries != 42 {
		t.Errorf("MaxEntries = %d, want 42", cfg.Scratch.MaxEntries)
	}
}

func TestScratchConfig_IsEnabledEnvOverrides(t *testing.T) {
	tests := []struct {
		name     string
		enabled  *bool
		disabled string
		scratch  string
		want     bool
	}{
		{name: "disabled truthy 1", disabled: "1", want: false},
		{name: "disabled truthy true", disabled: "true", want: false},
		{name: "disabled truthy yes", disabled: "yes", want: false},
		{name: "disabled truthy on", disabled: "on", want: false},
		{name: "disabled truthy case-insensitive", disabled: "TRUE", want: false},
		{name: "disabled falsy does not disable", disabled: "0", want: true},
		{name: "disabled empty does not disable", disabled: "", want: true},
		{name: "scratch falsy 0", scratch: "0", want: false},
		{name: "scratch falsy false", scratch: "false", want: false},
		{name: "scratch falsy no", scratch: "no", want: false},
		{name: "scratch falsy off", scratch: "off", want: false},
		{name: "scratch falsy case-insensitive", scratch: "OFF", want: false},
		{name: "scratch truthy stays enabled", scratch: "1", want: true},
		{name: "scratch truthy true stays enabled", scratch: "true", want: true},
		{name: "scratch empty stays enabled", scratch: "", want: true},
		{name: "explicit true overridden by BUCKLEY_SCRATCH falsy", enabled: boolPtrScratchForTest(true), scratch: "false", want: false},
		{name: "explicit true overridden by BUCKLEY_SCRATCH_DISABLED", enabled: boolPtrScratchForTest(true), disabled: "yes", want: false},
		{name: "explicit false stays disabled", enabled: boolPtrScratchForTest(false), want: false},
		{name: "explicit false not re-enabled by BUCKLEY_SCRATCH truthy", enabled: boolPtrScratchForTest(false), scratch: "1", want: false},
		{name: "explicit true stays enabled", enabled: boolPtrScratchForTest(true), want: true},
		{name: "disabled takes precedence over scratch truthy", disabled: "1", scratch: "1", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BUCKLEY_SCRATCH_DISABLED", tt.disabled)
			t.Setenv("BUCKLEY_SCRATCH", tt.scratch)
			cfg := ScratchConfig{Enabled: tt.enabled}
			if got := cfg.IsEnabled(); got != tt.want {
				t.Errorf("IsEnabled(enabled=%v, BUCKLEY_SCRATCH_DISABLED=%q, BUCKLEY_SCRATCH=%q) = %v, want %v",
					tt.enabled, tt.disabled, tt.scratch, got, tt.want)
			}
		})
	}
}

func TestScratchConfig_EmbedderFieldsFromYAML(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	t.Setenv("BUCKLEY_EMBEDDINGS_DISABLED", "")
	t.Setenv("BUCKLEY_EMBEDDINGS", "")

	doc := "scratch:\n  embedder: eos-embed-omni-pro-12l-q8@256\n  embedder_dim: 256\n  models_dir: /tmp/models\nembeddings:\n  enabled: true\n  model: eos-embed-omni-pro-12l-q8\n  dim: 256\n  models_dir: /tmp/embeddings-models\n"
	var cfg Config
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Scratch.Embedder != "eos-embed-omni-pro-12l-q8@256" {
		t.Errorf("Scratch.Embedder = %q, want %q", cfg.Scratch.Embedder, "eos-embed-omni-pro-12l-q8@256")
	}
	if cfg.Scratch.EmbedderDim != 256 {
		t.Errorf("Scratch.EmbedderDim = %d, want 256", cfg.Scratch.EmbedderDim)
	}
	if cfg.Scratch.ModelsDir != "/tmp/models" {
		t.Errorf("Scratch.ModelsDir = %q, want %q", cfg.Scratch.ModelsDir, "/tmp/models")
	}
	if cfg.Embeddings.Model != "eos-embed-omni-pro-12l-q8" {
		t.Errorf("Embeddings.Model = %q, want %q", cfg.Embeddings.Model, "eos-embed-omni-pro-12l-q8")
	}
	if cfg.Embeddings.Dim != 256 {
		t.Errorf("Embeddings.Dim = %d, want 256", cfg.Embeddings.Dim)
	}
	if cfg.Embeddings.ModelsDir != "/tmp/embeddings-models" {
		t.Errorf("Embeddings.ModelsDir = %q, want %q", cfg.Embeddings.ModelsDir, "/tmp/embeddings-models")
	}
	if cfg.Embeddings.Enabled == nil || !*cfg.Embeddings.Enabled {
		t.Errorf("Embeddings.Enabled = %v, want true", cfg.Embeddings.Enabled)
	}
	if !cfg.Embeddings.IsEnabled() {
		t.Error("Embeddings.IsEnabled() = false, want true")
	}

	var empty Config
	if err := yaml.Unmarshal([]byte("models: {}\n"), &empty); err != nil {
		t.Fatalf("unmarshal empty: %v", err)
	}
	if empty.Scratch.Embedder != "" || empty.Scratch.EmbedderDim != 0 || empty.Scratch.ModelsDir != "" {
		t.Errorf("omitted scratch embedder fields = %+v, want zero values", empty.Scratch)
	}
	if empty.Embeddings.Model != "" || empty.Embeddings.Dim != 0 || empty.Embeddings.ModelsDir != "" || empty.Embeddings.Enabled != nil {
		t.Errorf("omitted embeddings fields = %+v, want zero values", empty.Embeddings)
	}
}

func TestEmbeddingsConfig_DefaultsToTrue(t *testing.T) {
	t.Setenv("BUCKLEY_EMBEDDINGS_DISABLED", "")
	t.Setenv("BUCKLEY_EMBEDDINGS", "")

	if !(EmbeddingsConfig{}).IsEnabled() {
		t.Fatal("zero EmbeddingsConfig must be enabled by default")
	}
	if !(Config{}).Embeddings.IsEnabled() {
		t.Fatal("zero Config.Embeddings must be enabled by default")
	}
	if !DefaultConfig().Embeddings.IsEnabled() {
		t.Fatal("DefaultConfig().Embeddings must be enabled by default")
	}
}

func TestEmbeddingsConfig_IsEnabledFromYAML(t *testing.T) {
	t.Setenv("BUCKLEY_EMBEDDINGS_DISABLED", "")
	t.Setenv("BUCKLEY_EMBEDDINGS", "")

	tests := []struct {
		name string
		doc  string
		want bool
	}{
		{name: "enabled false", doc: "embeddings:\n  enabled: false\n", want: false},
		{name: "enabled true", doc: "embeddings:\n  enabled: true\n", want: true},
		{name: "enabled omitted", doc: "embeddings:\n  model: omni-563k\n  dim: 512\n  models_dir: /tmp/models\n", want: true},
		{name: "embeddings omitted", doc: "models: {}\n", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg Config
			if err := yaml.Unmarshal([]byte(tt.doc), &cfg); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got := cfg.Embeddings.IsEnabled(); got != tt.want {
				t.Errorf("IsEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEmbeddingsConfig_IsEnabledEnvOverrides(t *testing.T) {
	tests := []struct {
		name       string
		enabled    *bool
		disabled   string
		embeddings string
		want       bool
	}{
		{name: "disabled truthy 1", disabled: "1", want: false},
		{name: "disabled truthy true", disabled: "true", want: false},
		{name: "disabled truthy yes", disabled: "yes", want: false},
		{name: "disabled truthy on", disabled: "on", want: false},
		{name: "disabled falsy does not disable", disabled: "0", want: true},
		{name: "disabled empty does not disable", disabled: "", want: true},
		{name: "embeddings falsy 0", embeddings: "0", want: false},
		{name: "embeddings falsy false", embeddings: "false", want: false},
		{name: "embeddings falsy no", embeddings: "no", want: false},
		{name: "embeddings falsy off", embeddings: "off", want: false},
		{name: "embeddings truthy stays enabled", embeddings: "1", want: true},
		{name: "embeddings empty stays enabled", embeddings: "", want: true},
		{name: "explicit true overridden by BUCKLEY_EMBEDDINGS falsy", enabled: boolPtrScratchForTest(true), embeddings: "false", want: false},
		{name: "explicit true overridden by BUCKLEY_EMBEDDINGS_DISABLED", enabled: boolPtrScratchForTest(true), disabled: "yes", want: false},
		{name: "explicit false stays disabled", enabled: boolPtrScratchForTest(false), want: false},
		{name: "explicit false not re-enabled by BUCKLEY_EMBEDDINGS truthy", enabled: boolPtrScratchForTest(false), embeddings: "1", want: false},
		{name: "explicit true stays enabled", enabled: boolPtrScratchForTest(true), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BUCKLEY_EMBEDDINGS_DISABLED", tt.disabled)
			t.Setenv("BUCKLEY_EMBEDDINGS", tt.embeddings)
			cfg := EmbeddingsConfig{Enabled: tt.enabled}
			if got := cfg.IsEnabled(); got != tt.want {
				t.Errorf("IsEnabled(enabled=%v, BUCKLEY_EMBEDDINGS_DISABLED=%q, BUCKLEY_EMBEDDINGS=%q) = %v, want %v",
					tt.enabled, tt.disabled, tt.embeddings, got, tt.want)
			}
		})
	}
}

func TestConfig_EffectiveEmbedderAndModelsDirEnvOverrides(t *testing.T) {
	sc := ScratchConfig{Embedder: "mini-3l", ModelsDir: "/yaml/scratch"}
	em := EmbeddingsConfig{Model: "pro-12l-q8@256", ModelsDir: "/yaml/emb"}

	if got := sc.EffectiveEmbedder(); got != "mini-3l" {
		t.Fatalf("Scratch.EffectiveEmbedder() = %q, want mini-3l", got)
	}
	if got := sc.EffectiveModelsDir(); got != "/yaml/scratch" {
		t.Fatalf("Scratch.EffectiveModelsDir() = %q, want /yaml/scratch", got)
	}
	if got := em.EffectiveModel(); got != "pro-12l-q8@256" {
		t.Fatalf("Embeddings.EffectiveModel() = %q, want pro-12l-q8@256", got)
	}
	if got := em.EffectiveModelsDir(); got != "/yaml/emb" {
		t.Fatalf("Embeddings.EffectiveModelsDir() = %q, want /yaml/emb", got)
	}

	t.Setenv("BUCKLEY_SCRATCH_EMBEDDER", "  auto@256 ")
	t.Setenv("BUCKLEY_SCRATCH_MODELS_DIR", " /env/scratch ")
	t.Setenv("BUCKLEY_EMBEDDINGS_MODEL", " default ")
	t.Setenv("BUCKLEY_EMBEDDINGS_MODELS_DIR", " /env/emb ")

	if got := sc.EffectiveEmbedder(); got != "auto@256" {
		t.Fatalf("Scratch.EffectiveEmbedder() env = %q, want auto@256", got)
	}
	if got := sc.EffectiveModelsDir(); got != "/env/scratch" {
		t.Fatalf("Scratch.EffectiveModelsDir() env = %q, want /env/scratch", got)
	}
	if got := em.EffectiveModel(); got != "default" {
		t.Fatalf("Embeddings.EffectiveModel() env = %q, want default", got)
	}
	if got := em.EffectiveModelsDir(); got != "/env/emb" {
		t.Fatalf("Embeddings.EffectiveModelsDir() env = %q, want /env/emb", got)
	}
}
