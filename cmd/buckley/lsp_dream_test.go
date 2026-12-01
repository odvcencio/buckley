package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildLSPBridgeConfig_DoesNotAdvertiseUnimplementedCapabilitiesAndParsesTLS(t *testing.T) {
	cfg, timeout, err := buildLSPBridgeConfig([]string{
		"--coordinator", "acp.example.com:9090",
		"--agent-id", "editor-1",
		"--timeout", "15s",
		"--tls",
		"--tls-ca-file", "/etc/buckley/ca.pem",
		"--tls-client-cert", "/etc/buckley/client.pem",
		"--tls-client-key", "/etc/buckley/client.key",
		"--tls-server-name", "acp.example.com",
	})
	if err != nil {
		t.Fatalf("buildLSPBridgeConfig: %v", err)
	}
	if timeout.Seconds() != 15 {
		t.Fatalf("timeout = %v, want 15s", timeout)
	}
	for _, capName := range cfg.Capabilities {
		if capName == "textDocument/completion" || capName == "textDocument/inlineCompletion" {
			t.Fatalf("LSP bridge must not falsely advertise unimplemented capability %q", capName)
		}
	}
	if !cfg.TLSEnabled || cfg.TLSCAFile != "/etc/buckley/ca.pem" || cfg.TLSClientCertFile != "/etc/buckley/client.pem" || cfg.TLSClientKeyFile != "/etc/buckley/client.key" || cfg.TLSServerName != "acp.example.com" {
		t.Fatalf("unexpected TLS config: %+v", cfg)
	}
}

func TestRunDreamCommandTo_PlanFlagProducesActionablePlan(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/demo\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	var out bytes.Buffer
	if err := runDreamCommandTo([]string{"--dir", dir, "--plan"}, &out); err != nil {
		t.Fatalf("runDreamCommandTo(--plan): %v", err)
	}

	got := out.String()
	for _, want := range []string{
		"Codebase Analysis",
		"Actionable Improvement Plan",
		"buckley plan",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("dream --plan output missing %q:\n%s", want, got)
		}
	}
}
