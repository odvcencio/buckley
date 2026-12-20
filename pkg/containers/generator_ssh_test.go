package containers

import (
	"slices"
	"testing"

	"m31labs.dev/buckley/pkg/envdetect"
)

func TestGenerateDevServiceSSHForwarding(t *testing.T) {
	lang := envdetect.Language{Name: "go", Version: "1.22"}
	sshVolumes := []string{"~/.ssh:/root/.ssh:ro", "${SSH_AUTH_SOCK}:/ssh-agent"}

	tests := []struct {
		name       string
		forwardSSH bool
		wantSSH    bool
	}{
		{name: "disabled by default"},
		{name: "enabled", forwardSSH: true, wantSSH: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			generator, err := NewGenerator()
			if err != nil {
				t.Fatalf("NewGenerator() error = %v", err)
			}
			generator.ForwardSSH = tt.forwardSSH
			service := generator.generateDevService(lang)

			for _, volume := range sshVolumes {
				if got := slices.Contains(service.Volumes, volume); got != tt.wantSSH {
					t.Errorf("SSH volume %q present = %t, want %t", volume, got, tt.wantSSH)
				}
			}
			gotAgentEnv := service.Environment["SSH_AUTH_SOCK"]
			if tt.wantSSH {
				if gotAgentEnv != "/ssh-agent" {
					t.Errorf("SSH_AUTH_SOCK = %q, want /ssh-agent", gotAgentEnv)
				}
			} else if _, exists := service.Environment["SSH_AUTH_SOCK"]; exists {
				t.Errorf("SSH_AUTH_SOCK should be omitted by default, got %q", gotAgentEnv)
			}

			if !slices.Contains(service.Volumes, ".:/workspace") || !slices.Contains(service.Volumes, "go-cache:/cache") {
				t.Errorf("non-SSH volumes were not preserved: %v", service.Volumes)
			}
		})
	}
}
