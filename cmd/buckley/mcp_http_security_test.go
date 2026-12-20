package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/mcp"
)

func TestServeMCPHTTP_RefusesNonLoopbackWithoutToken(t *testing.T) {
	t.Setenv("BUCKLEY_MCP_HTTP_TOKEN", "")
	srv := mcp.NewServer()
	err := serveMCPHTTP(context.Background(), "0.0.0.0:0", srv, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "BUCKLEY_MCP_HTTP_TOKEN") {
		t.Fatalf("expected non-loopback refusal without token, got %v", err)
	}
	err = serveMCPHTTP(context.Background(), ":0", srv, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "BUCKLEY_MCP_HTTP_TOKEN") {
		t.Fatalf("expected empty-host refusal without token, got %v", err)
	}
}

func TestServeMCPHTTP_LoopbackAndBearerAuth(t *testing.T) {
	if !isLoopbackBindHost("127.0.0.1:8080") || !isLoopbackBindHost("localhost:8080") || !isLoopbackBindHost("[::1]:8080") {
		t.Fatal("expected loopback hosts to be recognized")
	}
	if isLoopbackBindHost("0.0.0.0:8080") || isLoopbackBindHost(":8080") || isLoopbackBindHost("[::]:8080") {
		t.Fatal("expected wildcard/empty hosts to be rejected as non-loopback")
	}

	called := false
	handler := requireMCPBearerToken("secret-token", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || called {
		t.Fatalf("expected 401 without token, got code=%d called=%v", rec.Code, called)
	}

	req = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !called {
		t.Fatalf("expected 200 with valid bearer token, got code=%d called=%v", rec.Code, called)
	}
}
