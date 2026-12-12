package main

import (
	"testing"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/tool"
)

func TestRegisterHyphaeWorkerTools_Scenarios(t *testing.T) {
	tests := []struct {
		name       string
		recall     bool
		identity   string
		allowed    []string
		denied     []string
		wantRead   bool
		wantReport bool
	}{
		{
			name:       "enabled with identity registers both explicitly named tools",
			recall:     true,
			identity:   "worker-1",
			allowed:    []string{"hyphae_read", "hyphae_report"},
			wantRead:   true,
			wantReport: true,
		},
		{
			name:       "disabled registers nothing",
			recall:     false,
			identity:   "worker-1",
			allowed:    []string{"hyphae_read", "hyphae_report"},
			wantRead:   false,
			wantReport: false,
		},
		{
			name:       "only explicitly named tool is registered",
			recall:     true,
			identity:   "worker-1",
			allowed:    []string{"hyphae_report"},
			wantRead:   false,
			wantReport: true,
		},
		{
			name:       "empty allowed registers nothing",
			recall:     true,
			identity:   "worker-1",
			allowed:    nil,
			wantRead:   false,
			wantReport: false,
		},
		{
			name:       "absent identity allows read but not report",
			recall:     true,
			identity:   "",
			allowed:    []string{"hyphae_read", "hyphae_report"},
			wantRead:   true,
			wantReport: false,
		},
		{
			name:       "denied read is not registered",
			recall:     true,
			identity:   "worker-1",
			allowed:    []string{"hyphae_read", "hyphae_report"},
			denied:     []string{"hyphae_read"},
			wantRead:   false,
			wantReport: true,
		},
		{
			name:       "denied report is not registered",
			recall:     true,
			identity:   "worker-1",
			allowed:    []string{"hyphae_read", "hyphae_report"},
			denied:     []string{"hyphae_report"},
			wantRead:   true,
			wantReport: false,
		},
		{
			name:       "unknown tool names are ignored",
			recall:     true,
			identity:   "worker-1",
			allowed:    []string{"hyphae_unknown", "other"},
			wantRead:   false,
			wantReport: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BUCKLEY_HYPHAE_IDENTITY", tt.identity)
			registry := tool.NewRegistry()
			cfg := &config.Config{}
			cfg.Memory.HyphaeRecall = tt.recall
			cfg.Approval.DeniedTools = tt.denied
			registerHyphaeWorkerTools(registry, cfg, t.TempDir(), tt.allowed)
			_, gotRead := registry.Get("hyphae_read")
			if gotRead != tt.wantRead {
				t.Errorf("hyphae_read registered = %v, want %v", gotRead, tt.wantRead)
			}
			_, gotReport := registry.Get("hyphae_report")
			if gotReport != tt.wantReport {
				t.Errorf("hyphae_report registered = %v, want %v", gotReport, tt.wantReport)
			}
		})
	}
}
