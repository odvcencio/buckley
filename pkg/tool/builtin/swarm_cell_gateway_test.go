package builtin

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/sandbox"
)

func TestParseSwarmGatewayConfig(t *testing.T) {
	params := map[string]any{
		"egress":            "gateway",
		"network_allowlist": []any{"api.openai.com"},
		"gateway_rules": []any{
			map[string]any{
				"host":           "api.github.com",
				"scheme":         "https",
				"path_prefixes":  []any{"/repos"},
				"inject_headers": map[string]any{"Authorization": "Bearer test"},
			},
		},
	}
	rawWorkers := []any{
		map[string]any{
			"network_allowlist": []any{"openrouter.ai", "api.openai.com"},
		},
	}

	mode, allowlist, rules, err := parseSwarmGatewayConfig(params, rawWorkers)
	if err != nil {
		t.Fatalf("parseSwarmGatewayConfig: %v", err)
	}
	if mode != "gateway" {
		t.Fatalf("mode = %q, want gateway", mode)
	}
	if got := strings.Join(allowlist, ","); got != "api.github.com,api.openai.com,openrouter.ai" {
		t.Fatalf("allowlist = %v", allowlist)
	}
	if len(rules) != 3 {
		t.Fatalf("got %d rules, want 3: %+v", len(rules), rules)
	}
	if _, _, _, err := parseSwarmGatewayConfig(map[string]any{"egress": "bogus"}, nil); err == nil {
		t.Fatal("expected error for invalid egress mode")
	}
}

func TestSwarmCellSession_LiveUnixEgressGateway(t *testing.T) {
	var seenHeader string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeader = r.Header.Get("X-Injected")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("upstream-ok"))
	}))
	defer upstream.Close()

	upstreamHost := strings.TrimPrefix(upstream.URL, "http://")
	gwDir, err := os.MkdirTemp("/tmp", "bky-gw-t-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(gwDir)

	gw, err := sandbox.NewEgressGateway(sandbox.GatewayConfig{
		Rules: []sandbox.GatewayRule{
			{
				Host:          upstreamHost,
				Scheme:        "http",
				InjectHeaders: map[string]string{"X-Injected": "gw-ok"},
				AllowLoopback: true,
			},
		},
	})
	if err != nil {
		t.Fatalf("NewEgressGateway: %v", err)
	}
	sockPath := filepath.Join(gwDir, "egress.sock")
	if err := gw.StartUnix(sockPath); err != nil {
		t.Fatalf("StartUnix: %v", err)
	}
	defer func() { _ = gw.Close(context.Background()) }()

	// Exercise the live Unix-socket EgressGateway: allowed upstream injects header; disallowed host is blocked.
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
	resp, err := client.Get("http://unix/proxy/" + upstreamHost + "/ping")
	if err != nil {
		t.Fatalf("allowed gateway request failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || seenHeader != "gw-ok" {
		t.Fatalf("allowed gateway resp=%d header=%q, want 200 gw-ok", resp.StatusCode, seenHeader)
	}
	blockedResp, err := client.Get("http://unix/proxy/evil.example.com/secret")
	if err != nil {
		t.Fatalf("blocked gateway request failed: %v", err)
	}
	blockedResp.Body.Close()
	if blockedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("blocked host status=%d, want 403", blockedResp.StatusCode)
	}

	// Verify PrepareCellSessionWithOptions accepts GatewaySocket + Allowlist cleanly.
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "hello.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess, err := overlay.PrepareCellSessionWithOptions(ws, []string{"hello.txt"}, nil, overlay.CellSessionOptions{
		GatewaySocket: sockPath,
		Allowlist:     []string{upstreamHost},
	})
	if err != nil {
		t.Fatalf("PrepareCellSessionWithOptions: %v", err)
	}
	defer sess.Close()
	if sess.Backend() != overlay.BackendCells {
		t.Fatalf("backend = %q, want %q", sess.Backend(), overlay.BackendCells)
	}
}

func TestParseSwarmGatewayConfig_EmptyAllowlistStaysDenyAll(t *testing.T) {
	mode, allowlist, rules, err := parseSwarmGatewayConfig(map[string]any{
		"egress":            "gateway",
		"network_allowlist": []string{},
	}, nil)
	if err != nil {
		t.Fatalf("parseSwarmGatewayConfig(empty allowlist): %v", err)
	}
	if mode != "gateway" || len(allowlist) != 0 || len(rules) != 0 {
		t.Fatalf("got mode=%q allowlist=%v rules=%v, want gateway with empty rules", mode, allowlist, rules)
	}
	if shouldStartSwarmGateway(mode, allowlist, rules) {
		t.Fatal("empty allowlist gateway must not start proxy socket; cell enforces NetworkPolicy none")
	}

	mode, allowlist, rules, err = parseSwarmGatewayConfig(map[string]any{
		"egress":            "gateway",
		"network_allowlist": []string{"api.example.com"},
	}, nil)
	if err != nil {
		t.Fatalf("parseSwarmGatewayConfig(allowlist): %v", err)
	}
	if !shouldStartSwarmGateway(mode, allowlist, rules) {
		t.Fatal("non-empty allowlist gateway must start proxy socket")
	}
}
