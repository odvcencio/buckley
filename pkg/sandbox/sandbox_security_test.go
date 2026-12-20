package sandbox

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestSandbox_Validate_RejectsShellExpansionPaths(t *testing.T) {
	workspace := t.TempDir()
	cfg := testConfig()
	cfg.WorkspacePath = workspace
	cfg.AllowedPaths = []string{workspace}
	sb := New(cfg)

	for _, command := range []string{
		"cat $HOME/.profile",
		"cat ${HOME}/x",
		"cat $(id)",
		"cat `id`/secret",
	} {
		t.Run(command, func(t *testing.T) {
			if err := sb.Validate(command); err == nil || !strings.Contains(err.Error(), "shell expansion") {
				t.Fatalf("Validate(%q) error = %v, want shell expansion rejection", command, err)
			}
		})
	}

	validPath := filepath.Join(workspace, "safe.txt")
	if err := sb.Validate("cat " + validPath); err != nil {
		t.Fatalf("Validate safe workspace path: %v", err)
	}
}

func TestEgressGateway_RedirectRequiresAllowlistedHostAndScheme(t *testing.T) {
	gw, err := NewEgressGateway(GatewayConfig{Rules: []GatewayRule{
		{Host: "api.example.com", Scheme: "http"},
		{Host: "secure.example.com", Scheme: "https"},
	}})
	if err != nil {
		t.Fatalf("NewEgressGateway: %v", err)
	}

	origin, _ := url.Parse("http://api.example.com/start")
	via := []*http.Request{{URL: origin}}

	unallowlisted, _ := http.NewRequest(http.MethodGet, "http://other.example.com/path", nil)
	if err := gw.client.CheckRedirect(unallowlisted, via); err == nil || !strings.Contains(err.Error(), "unallowlisted") {
		t.Fatalf("unallowlisted redirect error = %v, want refusal", err)
	}

	wrongScheme, _ := http.NewRequest(http.MethodGet, "http://secure.example.com/path", nil)
	if err := gw.client.CheckRedirect(wrongScheme, via); err == nil || !strings.Contains(err.Error(), "disallowed scheme") {
		t.Fatalf("disallowed-scheme redirect error = %v, want refusal", err)
	}

	allowed, _ := http.NewRequest(http.MethodGet, "https://secure.example.com/path", nil)
	allowed.Header.Set("Authorization", "Bearer secret")
	if err := gw.client.CheckRedirect(allowed, via); err != nil {
		t.Fatalf("allowlisted redirect: %v", err)
	}
	if got := allowed.Header.Get("Authorization"); got != "" {
		t.Fatalf("cross-origin redirect retained Authorization header %q", got)
	}
}

