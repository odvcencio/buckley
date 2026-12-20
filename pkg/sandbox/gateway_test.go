package sandbox

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestEgressGateway_InjectsHeadersAndStripsCallerSecrets(t *testing.T) {
	var mu sync.Mutex
	var gotAuth, gotPrivate, gotAPIKey, gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotPrivate = r.Header.Get("PRIVATE-TOKEN")
		gotAPIKey = r.Header.Get("X-Api-Key")
		gotPath = r.URL.Path
		mu.Unlock()
		_, _ = io.WriteString(w, "upstream-ok")
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)

	gw, err := NewEgressGateway(GatewayConfig{
		Rules: []GatewayRule{{
			Host:         u.Host,
			Scheme:       "http",
			PathPrefixes: []string{"/v1/"},
			InjectHeaders: map[string]string{
				"Authorization": "Bearer real-token",
				"PRIVATE-TOKEN": "glpat-real",
			},
			AllowLoopback: true,
		}},
	})
	if err != nil {
		t.Fatalf("NewEgressGateway: %v", err)
	}
	if err := gw.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = gw.Close(context.Background()) }()

	env := gw.Env(map[string]string{"OPENAI_BASE_URL": u.Host}, []string{"OPENAI_API_KEY"})
	if env["OPENAI_API_KEY"] != gatewayPlaceholderSecret {
		t.Fatalf("unexpected placeholder secret: %q", env["OPENAI_API_KEY"])
	}
	if env["OPENAI_BASE_URL"] != gw.ProxyURL(u.Host) {
		t.Fatalf("unexpected proxy base URL: %q", env["OPENAI_BASE_URL"])
	}

	req, _ := http.NewRequest(http.MethodGet, gw.ProxyURL(u.Host)+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer fake-caller-token")
	req.Header.Set("X-Api-Key", "caller-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK || string(body) != "upstream-ok" {
		t.Fatalf("unexpected response: status=%d body=%q", resp.StatusCode, string(body))
	}
	if gotAuth != "Bearer real-token" || gotPrivate != "glpat-real" || gotAPIKey != "" || gotPath != "/v1/models" {
		t.Fatalf("unexpected upstream request: auth=%q priv=%q apikey=%q path=%q", gotAuth, gotPrivate, gotAPIKey, gotPath)
	}

	// Disallowed path prefix returns 403.
	resp, err = http.Get(gw.ProxyURL(u.Host) + "/admin/secret")
	if err != nil {
		t.Fatalf("disallowed path request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed path prefix, got %d", resp.StatusCode)
	}

	// Disallowed host returns 403.
	resp, err = http.Get(gw.URL() + "/proxy/evil.example/v1/models")
	if err != nil {
		t.Fatalf("disallowed host request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed host, got %d", resp.StatusCode)
	}

	// Concurrent requests stay race-free.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := http.Get(gw.ProxyURL(u.Host) + "/v1/ping")
			if e != nil {
				t.Errorf("concurrent GET: %v", e)
				return
			}
			_ = r.Body.Close()
		}()
	}
	wg.Wait()
}

func TestEgressGateway_BlocksLoopbackAndMetadataSSRF(t *testing.T) {
	gw, err := NewEgressGateway(GatewayConfig{
		Rules: []GatewayRule{
			{Host: "127.0.0.1:80", Scheme: "http", AllowLoopback: false},
			{Host: "169.254.169.254:80", Scheme: "http", AllowLoopback: true},
		},
	})
	if err != nil {
		t.Fatalf("NewEgressGateway: %v", err)
	}
	if err := gw.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = gw.Close(context.Background()) }()

	for _, host := range []string{"127.0.0.1:80", "169.254.169.254:80"} {
		resp, err := http.Get(gw.ProxyURL(host) + "/")
		if err != nil {
			t.Fatalf("GET %s: %v", host, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 SSRF block for %s, got %d", host, resp.StatusCode)
		}
	}
}

func TestEgressGateway_RedirectStripsCredsAndBlocksDowngrade(t *testing.T) {
	var seenAuth, seenPrivate string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPrivate = r.Header.Get("PRIVATE-TOKEN")
		_, _ = io.WriteString(w, "redir-ok")
	}))
	defer target.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/final", http.StatusFound)
	}))
	defer origin.Close()
	ou, _ := url.Parse(origin.URL)

	gw, err := NewEgressGateway(GatewayConfig{
		Rules: []GatewayRule{{
			Host:   ou.Host,
			Scheme: "http",
			InjectHeaders: map[string]string{
				"Authorization": "Bearer secret",
				"PRIVATE-TOKEN": "glpat-secret",
			},
			AllowLoopback: true,
		}},
	})
	if err != nil {
		t.Fatalf("NewEgressGateway: %v", err)
	}
	if err := gw.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = gw.Close(context.Background()) }()

	resp, err := http.Get(gw.ProxyURL(ou.Host) + "/go")
	if err != nil {
		t.Fatalf("redirect request: %v", err)
	}
	_ = resp.Body.Close()
	if seenAuth != "" || seenPrivate != "" {
		t.Fatalf("expected creds stripped on cross-origin redirect, got auth=%q priv=%q", seenAuth, seenPrivate)
	}

	// Verify CheckRedirect rejects HTTPS -> HTTP downgrade directly.
	origURL, _ := url.Parse("https://api.example.com/v1")
	downgradeReq, _ := http.NewRequest(http.MethodGet, "http://api.example.com/v1", nil)
	if err := gw.client.CheckRedirect(downgradeReq, []*http.Request{{URL: origURL}}); err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected downgrade error, got %v", err)
	}
}
