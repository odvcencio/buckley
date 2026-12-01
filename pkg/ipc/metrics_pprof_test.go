package ipc

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/ipc/command"
	"m31labs.dev/buckley/pkg/orchestrator"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/telemetry"
)

func TestHandleMetricsExportsRuntimeTelemetry(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := storage.New(filepath.Join(tmpDir, "buckley.db"))
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	hub := telemetry.NewHub()
	t.Cleanup(hub.Close)

	server := NewServer(Config{
		ProjectRoot:  tmpDir,
		RequireToken: true,
		AuthToken:    "unit-token",
	}, store, hub, command.NewGateway(), orchestrator.NewFilePlanStore(filepath.Join(tmpDir, "plans")), &config.Config{}, nil, nil)

	now := time.Now()
	hub.Publish(telemetry.Event{
		Type:      telemetry.EventAgentModelRequest,
		Timestamp: now,
		SessionID: "ipc-metrics-sess",
		Data: map[string]any{
			"turn_id":  "t1",
			"step_id":  "s1",
			"provider": "openai",
			"model":    "gpt-5-mini",
		},
	})
	hub.Publish(telemetry.Event{
		Type:      telemetry.EventAgentModelResponse,
		Timestamp: now.Add(150 * time.Millisecond),
		SessionID: "ipc-metrics-sess",
		Data: map[string]any{
			"turn_id":           "t1",
			"step_id":           "s1",
			"provider":          "openai",
			"model":             "gpt-5-mini",
			"prompt_tokens":     50,
			"completion_tokens": 25,
			"cost_usd":          0.004,
		},
	})
	hub.Publish(telemetry.Event{
		Type:      telemetry.EventToolStarted,
		Timestamp: now,
		SessionID: "ipc-metrics-sess",
		TaskID:    "ipc-tool-1",
		Data:      map[string]any{"toolName": "ipc_test_tool"},
	})
	hub.Publish(telemetry.Event{
		Type:      telemetry.EventToolCompleted,
		Timestamp: now.Add(20 * time.Millisecond),
		SessionID: "ipc-metrics-sess",
		TaskID:    "ipc-tool-1",
		Data:      map[string]any{"toolName": "ipc_test_tool", "success": true},
	})

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer unit-token")
	rr := httptest.NewRecorder()
	server.handleMetrics(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	body := rr.Body.String()
	for _, want := range []string{
		"buckley_web_sessions_total",
		"buckley_model_requests_total",
		"buckley_model_latency_seconds",
		"buckley_model_tokens_total",
		"buckley_model_cost_usd_total",
		"buckley_tool_executions_total",
		"buckley_tool_latency_seconds",
		"buckley_telemetry_dropped_events_total",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/metrics output missing %q", want)
		}
	}
}

func newPprofTestRouter(t *testing.T, cfg Config) (*chi.Mux, *storage.Store) {
	t.Helper()
	tmpDir := t.TempDir()
	store, err := storage.New(filepath.Join(tmpDir, "buckley.db"))
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg.ProjectRoot = tmpDir
	server := NewServer(cfg, store, nil, command.NewGateway(), orchestrator.NewFilePlanStore(filepath.Join(tmpDir, "plans")), &config.Config{}, nil, nil)

	router := chi.NewRouter()
	router.Use(server.corsMiddleware)
	router.Use(server.securityHeadersMiddleware)
	router.Use(server.sessionMiddleware)
	router.Use(server.basicAuthMiddleware)
	server.mountPprofRoutes(router)
	return router, store
}

func TestPprofRoutes_DisabledByDefault(t *testing.T) {
	router, _ := newPprofTestRouter(t, Config{
		RequireToken: true,
		AuthToken:    "operator-token",
	})

	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil)
	req.Header.Set("Authorization", "Bearer operator-token")
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("GET /debug/pprof/ when disabled = %d, want 404", rr.Code)
	}
}

func TestPprofRoutes_RequiresOperatorAuthWhenEnabled(t *testing.T) {
	router, store := newPprofTestRouter(t, Config{
		EnablePprof:  true,
		RequireToken: true,
		AuthToken:    "operator-token",
	})

	if _, err := store.CreateAPIToken("viewer-tok", "alice", storage.TokenScopeViewer, "viewer-secret"); err != nil {
		t.Fatalf("create viewer token: %v", err)
	}
	if _, err := store.CreateAPIToken("member-tok", "bob", storage.TokenScopeMember, "member-secret"); err != nil {
		t.Fatalf("create member token: %v", err)
	}

	tests := []struct {
		name       string
		path       string
		authHeader string
		wantStatus int
	}{
		{
			name:       "unauthenticated rejected with 401",
			path:       "/debug/pprof/",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "viewer token rejected with 403",
			path:       "/debug/pprof/",
			authHeader: "Bearer viewer-secret",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "member token rejected with 403",
			path:       "/debug/pprof/cmdline",
			authHeader: "Bearer member-secret",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "operator token accesses index",
			path:       "/debug/pprof/",
			authHeader: "Bearer operator-token",
			wantStatus: http.StatusOK,
		},
		{
			name:       "operator token accesses cmdline",
			path:       "/debug/pprof/cmdline",
			authHeader: "Bearer operator-token",
			wantStatus: http.StatusOK,
		},
		{
			name:       "operator token accesses goroutine profile",
			path:       "/debug/pprof/goroutine?debug=1",
			authHeader: "Bearer operator-token",
			wantStatus: http.StatusOK,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			if rr.Code != tc.wantStatus {
				t.Fatalf("GET %s status = %d, want %d (body=%q)", tc.path, rr.Code, tc.wantStatus, rr.Body.String())
			}
		})
	}
}

func TestPprofRoutes_RejectsAnonymousViewerWhenRequireTokenFalse(t *testing.T) {
	router, _ := newPprofTestRouter(t, Config{
		EnablePprof:  true,
		RequireToken: false,
	})

	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("GET /debug/pprof/ anonymous status = %d, want 403", rr.Code)
	}
}
