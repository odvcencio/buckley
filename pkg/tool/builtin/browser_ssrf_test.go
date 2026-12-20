package builtin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHeadlessBrowseBlocksSchemesAndPrivateIPs(t *testing.T) {
	tool := &HeadlessBrowseTool{}
	for _, raw := range []string{
		"file:///etc/passwd",
		"ftp://example.com/data",
		"http://127.0.0.1:8080/secret",
		"http://169.254.169.254/latest/meta-data",
		"http://10.0.0.1/internal",
		"http://192.168.1.1/admin",
		"http://[::1]/loopback",
	} {
		res, err := tool.ExecuteWithContext(context.Background(), map[string]any{"url": raw})
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", raw, err)
		}
		if res == nil || res.Success {
			t.Fatalf("expected %q to be blocked, got %+v", raw, res)
		}
	}
}

func TestSafeBrowseClientIgnoresEnvironmentProxies(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:8123")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:8123")
	t.Setenv("http_proxy", "http://127.0.0.1:8123")
	t.Setenv("https_proxy", "http://127.0.0.1:8123")

	client := newSafeBrowseClient()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected HTTP transport, got %T", client.Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("safe browse transport must not use environment-configured proxies")
	}
}

func TestHeadlessBrowseBlocksRedirectToLoopback(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	defer target.Close()

	client := newSafeBrowseClient()
	req, err := http.NewRequest(http.MethodGet, target.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(req); err == nil || !strings.Contains(err.Error(), "blocked destination IP") {
		t.Fatalf("expected blocked loopback dial, got %v", err)
	}

	redirReq, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:1/secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CheckRedirect(redirReq, []*http.Request{req}); err == nil || !strings.Contains(err.Error(), "blocked destination IP") {
		t.Fatalf("expected CheckRedirect to block loopback target, got %v", err)
	}
}
