package sandbox

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEgressGateway_HardeningAndUnixSocket(t *testing.T) {
	var seenAuth, seenClientSecret string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenClientSecret = r.Header.Get("X-Client-Secret")
		w.Header().Add("Connection", "X-Upstream-Hop")
		w.Header().Set("X-Upstream-Hop", "drop")
		w.Header().Set("X-Safe", "keep")
		_, _ = io.WriteString(w, "ok:"+r.URL.Path)
	}))
	defer upstream.Close()
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := NewEgressGateway(GatewayConfig{
		Rules: []GatewayRule{{Host: u.Host, Scheme: "http", InjectHeaders: map[string]string{"Connection": "X-Evil"}}},
	}); err == nil {
		t.Fatal("expected hop-by-hop injected header to fail validation")
	}

	gw, err := NewEgressGateway(GatewayConfig{
		MaxBodyBytes: 12,
		Rules: []GatewayRule{{
			Host:          u.Host,
			Scheme:        "http",
			PathPrefixes:  []string{"/api"},
			AllowLoopback: true,
			InjectHeaders: map[string]string{"Authorization": "Bearer trusted"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "egress.sock")
	if err := gw.StartUnix(sock); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Close(context.Background()) })

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 5 * time.Second,
	}

	resp, err := client.Get("http://unix/proxy/" + u.Host + "/apievil")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for /apievil, got %d", resp.StatusCode)
	}

	resp, err = client.Post("http://unix/proxy/"+u.Host+"/api/v1", "text/plain", strings.NewReader("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized body, got %d", resp.StatusCode)
	}

	req, _ := http.NewRequest("GET", "http://unix/proxy/"+u.Host+"/api/v1", nil)
	req.Header.Set("Authorization", "Bearer spoof")
	req.Header.Add("Connection", "X-Client-Secret")
	req.Header.Set("X-Client-Secret", "leak")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "ok:/api/v1" {
		t.Fatalf("unexpected %d %q", resp.StatusCode, body)
	}
	if seenAuth != "Bearer trusted" || seenClientSecret != "" {
		t.Fatalf("auth=%q clientSecret=%q", seenAuth, seenClientSecret)
	}
	if resp.Header.Get("X-Upstream-Hop") != "" || resp.Header.Get("X-Safe") != "keep" {
		t.Fatalf("response headers=%+v", resp.Header)
	}
}
