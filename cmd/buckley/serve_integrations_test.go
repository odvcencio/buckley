package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/forge"
	"m31labs.dev/buckley/pkg/ipc"
	"m31labs.dev/buckley/pkg/reviewstate"
	"m31labs.dev/buckley/pkg/storage"
)

type stubServeIntegrationServer struct {
	reviews ipc.ReviewHistoryProvider
	mcp     http.Handler
}

func (s *stubServeIntegrationServer) SetReviewHistoryProvider(p ipc.ReviewHistoryProvider) {
	s.reviews = p
}

func (s *stubServeIntegrationServer) SetMCPHandler(h http.Handler) {
	s.mcp = h
}

func TestAttachServeIntegrations_WiresReviewHistoryAndMCP(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "buckley.db")
	store, err := storage.New(dbPath)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	reviewStore, err := reviewstate.NewStore(store.DB())
	if err != nil {
		t.Fatalf("reviewstate.NewStore: %v", err)
	}
	if err := reviewStore.SaveReview(context.Background(), reviewstate.ReviewRecord{
		ID:                 "rev-1",
		Repository:         "m31labs/buckley",
		Forge:              "github",
		PRNumber:           42,
		BaseSHA:            "base111",
		HeadSHA:            "head222",
		Incremental:        true,
		Depth:              "balanced",
		Model:              "agy/gemini-4-neon-high",
		Verdict:            "APPROVE",
		ConfidenceScore:    0.94,
		Summary:            "clean",
		VerificationStatus: "passed",
		TokensUsed:         1200,
		CostUSD:            0.03,
		DurationMS:         4500,
		CreatedAt:          time.Now().UTC(),
	}, []reviewstate.Finding{
		{
			ID:         "f-1",
			ReviewID:   "rev-1",
			Repository: "m31labs/buckley",
			PRNumber:   42,
			Path:       "pkg/forge/forge.go",
			Line:       10,
			Severity:   "low",
			Category:   "style",
			Title:      "nit",
			Status:     reviewstate.FindingStatusOpen,
		},
	}); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	target := &stubServeIntegrationServer{}
	cfg := config.DefaultConfig()
	cfg.Decisions.LogPath = filepath.Join(t.TempDir(), "decisions.jsonl")
	cleanup, err := attachServeIntegrations(target, store, cfg)
	if err != nil {
		t.Fatalf("attachServeIntegrations: %v", err)
	}
	t.Cleanup(cleanup)

	if target.reviews == nil {
		t.Fatal("expected ReviewHistoryProvider to be wired")
	}
	views, err := target.reviews.ListRecentReviews(context.Background(), 10)
	if err != nil {
		t.Fatalf("ListRecentReviews: %v", err)
	}
	if len(views) != 1 || views[0].ID != "rev-1" || views[0].OpenFindings != 1 || !views[0].Incremental {
		t.Fatalf("unexpected review views: %+v", views)
	}
	stats, err := target.reviews.ReviewStats(context.Background())
	if err != nil {
		t.Fatalf("ReviewStats: %v", err)
	}
	if stats.TotalReviews != 1 || stats.OpenFindings != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if target.mcp == nil {
		t.Fatal("expected read-only MCP HTTP handler to be wired")
	}
	// Verify read-only HTTP method enforcement on mounted MCP handler.
	req := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
	rec := httptest.NewRecorder()
	target.mcp.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /mcp status = %d, want 405", rec.Code)
	}
}

func TestForgeWebhookVerifier_GitHubAndGitLab(t *testing.T) {
	secret := "top-secret-key"

	t.Run("github valid", func(t *testing.T) {
		payload := []byte(`{"action":"synchronize","number":7,"pull_request":{"number":7,"head":{"sha":"abc123"},"base":{"sha":"base000"}},"repository":{"full_name":"m31labs/buckley"}}`)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(payload)
		sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

		h := http.Header{}
		h.Set("X-GitHub-Event", "pull_request")
		h.Set("X-GitHub-Delivery", "deliv-1")
		h.Set("X-Hub-Signature-256", sig)

		ev, err := newForgeWebhookVerifier(forge.KindGitHub, secret).VerifyAndParse(h, payload)
		if err != nil {
			t.Fatalf("VerifyAndParse: %v", err)
		}
		if ev == nil || ev.EventType != WebhookEventPRSync || ev.Repository != "m31labs/buckley" || ev.PRNumber != 7 || ev.DeliveryID != "deliv-1" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	})

	t.Run("gitlab invalid token fails closed", func(t *testing.T) {
		h := http.Header{}
		h.Set("X-Gitlab-Event", "Note Hook")
		h.Set("X-Gitlab-Token", "wrong")

		_, err := newForgeWebhookVerifier(forge.KindGitLab, secret).VerifyAndParse(h, []byte(`{}`))
		if err == nil || !strings.Contains(err.Error(), ErrWebhookSignatureInvalid.Error()) {
			t.Fatalf("got err=%v, want signature invalid", err)
		}
	})
}
