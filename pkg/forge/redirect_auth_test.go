package forge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAPITransport_RedirectAuthHandling(t *testing.T) {
	var seenAuth, seenPrivate string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPrivate = r.Header.Get("PRIVATE-TOKEN")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer target.Close()

	var origin *httptest.Server
	origin = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cross":
			http.Redirect(w, r, target.URL+"/final", http.StatusFound)
		case "/same":
			http.Redirect(w, r, origin.URL+"/ok", http.StatusFound)
		case "/ok":
			seenAuth = r.Header.Get("Authorization")
			seenPrivate = r.Header.Get("PRIVATE-TOKEN")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer origin.Close()

	callerClient := &http.Client{}
	tr, err := newAPITransport(KindGitLab, origin.URL, ClientConfig{HTTPClient: callerClient}, func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("PRIVATE-TOKEN", "glpat-secret")
	})
	if err != nil {
		t.Fatalf("newAPITransport: %v", err)
	}
	if callerClient.CheckRedirect != nil {
		t.Fatal("newAPITransport must not mutate caller http.Client")
	}

	// Cross-origin redirect strips credentials.
	var out map[string]any
	if err := tr.doJSON(context.Background(), http.MethodGet, "/cross", nil, &out); err != nil {
		t.Fatalf("cross redirect: %v", err)
	}
	if seenAuth != "" || seenPrivate != "" {
		t.Fatalf("expected credentials stripped on cross-origin redirect, got auth=%q private=%q", seenAuth, seenPrivate)
	}

	// Same-origin redirect preserves credentials.
	if err := tr.doJSON(context.Background(), http.MethodGet, "/same", nil, &out); err != nil {
		t.Fatalf("same redirect: %v", err)
	}
	if seenAuth != "Bearer secret" || seenPrivate != "glpat-secret" {
		t.Fatalf("expected credentials retained on same-origin redirect, got auth=%q private=%q", seenAuth, seenPrivate)
	}
}

func TestAPITransport_RejectsHTTPSDowngradeRedirect(t *testing.T) {
	httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer httpTarget.Close()

	tlsOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, httpTarget.URL, http.StatusFound)
	}))
	defer tlsOrigin.Close()

	tr, err := newAPITransport(KindGitLab, tlsOrigin.URL, ClientConfig{HTTPClient: tlsOrigin.Client()}, nil)
	if err != nil {
		t.Fatalf("newAPITransport: %v", err)
	}
	err = tr.doJSON(context.Background(), http.MethodGet, "/", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected HTTPS->HTTP downgrade error, got %v", err)
	}
}
