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
