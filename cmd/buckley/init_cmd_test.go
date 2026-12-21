package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitCommand_UserAndIdempotent(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	t.Setenv("OPENROUTER_API_KEY", "sk-test")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("BUCKLEY_OLLAMA_ENABLED", "")
	t.Setenv("BUCKLEY_OPENAI_COMPATIBLE_BASE_URL", "")
	t.Setenv("BUCKLEY_CODEX_ENABLED", "")

	var out, errBuf bytes.Buffer
	if err := runInitCommandWithIO(context.Background(), []string{"--non-interactive"}, work, home, &out, &errBuf); err != nil {
		t.Fatalf("first init: %v", err)
	}
	cfgPath := filepath.Join(home, ".buckley", "config.yaml")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !strings.Contains(string(data), "default_provider: openrouter") {
		t.Fatalf("config missing detected provider:\n%s", string(data))
	}
	if !strings.Contains(out.String(), "buckley doctor isolation") {
		t.Fatalf("stdout missing next steps:\n%s", out.String())
	}

	// Idempotent: second run without --force preserves existing content.
	sentinel := "# custom\n"
	if err := os.WriteFile(cfgPath, []byte(sentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runInitCommandWithIO(context.Background(), []string{"--non-interactive"}, work, home, &out, &errBuf); err != nil {
		t.Fatalf("second init: %v", err)
	}
	data, _ = os.ReadFile(cfgPath)
	if string(data) != sentinel {
		t.Fatalf("expected sentinel preserved, got %q", string(data))
	}
	if !strings.Contains(out.String(), "preserved") {
		t.Fatalf("expected preserved message, got %q", out.String())
	}

	// --force overwrites.
	out.Reset()
	if err := runInitCommandWithIO(context.Background(), []string{"--non-interactive", "--force"}, work, home, &out, &errBuf); err != nil {
		t.Fatalf("force init: %v", err)
	}
	data, _ = os.ReadFile(cfgPath)
	if string(data) == sentinel || !strings.Contains(string(data), "openrouter") {
		t.Fatalf("expected overwrite with openrouter, got %q", string(data))
	}
}

func TestInitCommand_ProjectJSON(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "sk-openai")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("BUCKLEY_OLLAMA_ENABLED", "")
	t.Setenv("BUCKLEY_OPENAI_COMPATIBLE_BASE_URL", "")
	t.Setenv("BUCKLEY_CODEX_ENABLED", "")

	var out, errBuf bytes.Buffer
	if err := runInitCommandWithIO(context.Background(), []string{"--project", "--non-interactive", "--json"}, work, home, &out, &errBuf); err != nil {
		t.Fatalf("project json init: %v", err)
	}
	var res initResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("decode json: %v\n%s", err, out.String())
	}
	wantPath := filepath.Join(work, ".buckley", "config.yaml")
	if res.ConfigPath != wantPath || res.Scope != "project" || !res.Created {
		t.Fatalf("unexpected init result: %+v", res)
	}
	if res.DefaultProvider != "openai" {
		t.Fatalf("DefaultProvider = %q, want openai", res.DefaultProvider)
	}
	if res.Isolation.Error == "" && res.Isolation.Backend == "" {
		t.Fatalf("expected isolation backend or error in %+v", res.Isolation)
	}
}
