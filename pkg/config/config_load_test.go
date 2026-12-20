package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
)

func TestLoadFromPathOpenAICompatibleStreamTimeouts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BUCKLEY_OPENAI_COMPATIBLE_ENABLED", "")
	t.Setenv("BUCKLEY_OPENAI_COMPATIBLE_BASE_URL", "")
	t.Setenv("BUCKLEY_OPENAI_COMPATIBLE_API_KEY", "")

	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte(`
providers:
  openai_compatible:
    enabled: true
    base_url: https://llm.example.test/v1
    models:
      - glm-5.3-flash
    stream_idle_timeout: 45s
    stream_first_content_timeout: 60s
    stream_first_content_max_reasoning_chunks: 256
`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := config.LoadFromPath(path)
	if err != nil {
		t.Fatalf("LoadFromPath() error = %v", err)
	}
	provider := cfg.Providers.OpenAICompatible
	if !provider.Enabled {
		t.Fatal("OpenAI-compatible provider is not enabled")
	}
	if provider.StreamIdleTimeout != 45*time.Second {
		t.Fatalf("stream idle timeout = %s, want 45s", provider.StreamIdleTimeout)
	}
	if provider.StreamFirstContentTimeout != time.Minute {
		t.Fatalf("stream first content timeout = %s, want 60s", provider.StreamFirstContentTimeout)
	}
	if provider.StreamFirstContentMaxReasoningChunks != 256 {
		t.Fatalf("stream first content reasoning chunk limit = %d, want 256", provider.StreamFirstContentMaxReasoningChunks)
	}
}

func TestLoadFromPath_OpenAICompatibleSamplingDefaultsValidation(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantErr bool
	}{
		{
			name: "valid",
			yaml: "providers:\n  openai_compatible:\n    base_url: http://localhost:8421/v1\n    sampling_defaults:\n      qwen4-35b-a3b:\n        temperature: 0.2\n        top_p: 0.9\n        presence_penalty: 0.1\n        frequency_penalty: -0.1\n        repetition_penalty: 1.05\n",
		},
		{
			name:    "temperature too high",
			yaml:    "providers:\n  openai_compatible:\n    sampling_defaults:\n      m:\n        temperature: 2.5\n",
			wantErr: true,
		},
		{
			name:    "top_p zero",
			yaml:    "providers:\n  openai_compatible:\n    sampling_defaults:\n      m:\n        top_p: 0\n",
			wantErr: true,
		},
		{
			name:    "presence_penalty out of range",
			yaml:    "providers:\n  openai_compatible:\n    sampling_defaults:\n      m:\n        presence_penalty: 2.1\n",
			wantErr: true,
		},
		{
			name:    "repetition_penalty non-positive",
			yaml:    "providers:\n  litellm:\n    sampling_defaults:\n      m:\n        repetition_penalty: 0\n",
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}
			_, err := config.LoadFromPath(path)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
		})
	}
}
