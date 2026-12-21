package builtin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInProcPolyglotVerifyCacheEnvPopulatesUnsetValues(t *testing.T) {
	t.Setenv("TMPDIR", "")
	t.Setenv("RUFF_CACHE_DIR", "")
	t.Setenv("MYPY_CACHE_DIR", "")

	slotTmpDir := filepath.Join(t.TempDir(), "slot")
	env := applyPolyglotVerifyCacheEnv(nil, slotTmpDir)

	want := map[string]string{
		"TMPDIR":         slotTmpDir,
		"RUFF_CACHE_DIR": filepath.Join(slotTmpDir, "ruff-cache"),
		"MYPY_CACHE_DIR": filepath.Join(slotTmpDir, "mypy-cache"),
	}
	for key, value := range want {
		if got := env[key]; got != value {
			t.Errorf("%s = %q, want %q", key, got, value)
		}
	}
}

func TestInProcPolyglotVerifyCacheEnvPreservesOverrides(t *testing.T) {
	t.Setenv("TMPDIR", "")
	t.Setenv("RUFF_CACHE_DIR", "host-ruff-cache")
	t.Setenv("MYPY_CACHE_DIR", "")

	slotTmpDir := t.TempDir()
	env := map[string]string{
		"TMPDIR":         "env-tmpdir",
		"MYPY_CACHE_DIR": "env-mypy-cache",
	}
	got := applyPolyglotVerifyCacheEnv(env, slotTmpDir)

	want := map[string]string{
		"TMPDIR":         "env-tmpdir",
		"MYPY_CACHE_DIR": "env-mypy-cache",
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %q, want preserved value %q", key, got[key], value)
		}
	}
	if _, exists := got["RUFF_CACHE_DIR"]; exists {
		t.Errorf("RUFF_CACHE_DIR = %q, should defer to host override", got["RUFF_CACHE_DIR"])
	}
	if got := os.Getenv("RUFF_CACHE_DIR"); got != "host-ruff-cache" {
		t.Errorf("host RUFF_CACHE_DIR = %q, want preserved host override", got)
	}
}

func TestInProcPolyglotVerifyCacheEnvBlankSlotDirIsNoOp(t *testing.T) {
	env := map[string]string{"TMPDIR": "existing"}
	got := applyPolyglotVerifyCacheEnv(env, " \t")
	if len(got) != 1 || got["TMPDIR"] != "existing" {
		t.Fatalf("blank slot directory changed environment: %#v", got)
	}
	if got := applyPolyglotVerifyCacheEnv(nil, ""); got != nil {
		t.Fatalf("blank slot directory should leave nil environment nil, got %#v", got)
	}
}

// Test explicit per-worker cache overrides independently of host overrides.
func TestInProcPolyglotVerifyCacheEnvPreservesEnvironmentOverride(t *testing.T) {
	t.Setenv("TMPDIR", "")
	t.Setenv("RUFF_CACHE_DIR", "")
	t.Setenv("MYPY_CACHE_DIR", "")

	env := map[string]string{"RUFF_CACHE_DIR": "worker-ruff-cache"}
	got := applyPolyglotVerifyCacheEnv(env, t.TempDir())
	if got["RUFF_CACHE_DIR"] != "worker-ruff-cache" {
		t.Fatalf("RUFF_CACHE_DIR = %q, want worker override", got["RUFF_CACHE_DIR"])
	}
}