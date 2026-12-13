package headless

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/storage"
)

func newContinuationTestConfig(baseURL string) *config.Config {
	cfg := config.DefaultConfig()
	cfg.Providers.OpenAI.Enabled = true
	cfg.Providers.OpenAI.APIKey = "test-key"
	cfg.Providers.OpenAI.BaseURL = baseURL
	cfg.Models.DefaultProvider = "openai"
	cfg.Models.ProviderContinuation = true
	return cfg
}

func openAIContinuationTestServer(t *testing.T, requests *[]map[string]any, text string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read request: %v", err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		*requests = append(*requests, decoded)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"id":"resp_1",
			"model":"gpt-6.2-sol",
			"status":"completed",
			"output":[{
				"id":"msg_1",
				"type":"message",
				"role":"assistant",
				"status":"completed",
				"content":[{"type":"output_text","text":"`+text+`"}]
			}]
		}`)
	}))
}

// continuationTestRequest mirrors the live controller wiring configured in
// newTurnControllerForCommand: buildRawChatRequestForRoute plus
// agentloop.ProjectForContinuation gated by continuationEligible and the
// session continuation coordinator. It lets callModel's continuation path
// be exercised directly without driving a full turn.
func continuationTestRequest(t *testing.T, runner *Runner) (model.ChatRequest, bool) {
	t.Helper()
	modelID := strings.TrimSpace(model.ResolvePhaseModel(runner.config, runner.modelManager, runner.rulesEngine, "execution", runner.modelOverride))
	route := model.ModelRoute{RequestedModel: modelID, SelectedModel: modelID}
	if runner.modelManager != nil {
		if resolved, err := runner.modelManager.ResolveModelRoute(modelID); err == nil {
			route = resolved
		}
	}
	useContinuation := runner.continuationEligible(modelID)
	var coordinator *model.ContinuationCoordinator
	if useContinuation {
		coordinator = runner.continuationCoordinator()
		useContinuation = coordinator != nil
	}
	req := runner.buildRawChatRequestForRoute(route)
	contextWindow := 0
	if runner.modelManager != nil {
		contextWindow, _ = runner.modelManager.GetContextLengthForRoute(route)
	}
	providerID := ""
	if useContinuation {
		providerID = route.ProviderID
	}
	req = agentloop.ProjectForContinuation(req, contextWindow, coordinator, providerID, useContinuation)
	return req, useContinuation
}

func TestRunner_ContinuationEligibleRequiresFlagAndProviderSupport(t *testing.T) {
	t.Parallel()
	cfg := newContinuationTestConfig("")
	cfg.Models.ProviderContinuation = false
	mgr, err := model.NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	runner := &Runner{config: cfg, modelManager: mgr}

	if runner.continuationEligible("gpt-6.2-sol") {
		t.Fatal("expected continuation to require the opt-in flag")
	}

	cfg.Models.ProviderContinuation = true
	if !runner.continuationEligible("gpt-6.2-sol") {
		t.Fatal("expected a continuation-capable model to be eligible once the flag is on")
	}
	if runner.continuationEligible("gpt-4o") {
		t.Fatal("expected a non-reasoning model to remain ineligible")
	}
}

func TestRunner_ContinuationHitsOnSecondTurnAndPersists(t *testing.T) {
	t.Parallel()
	var requests []map[string]any
	server := openAIContinuationTestServer(t, &requests, "ok")
	defer server.Close()

	cfg := newContinuationTestConfig(server.URL)
	mgr, err := model.NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	store, err := storage.New(t.TempDir() + "/continuation.db")
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.EnsureSession("session-1"); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}

	conv := conversation.New("session-1")
	conv.AddUserMessage("hello")

	runner := &Runner{
		sessionID:     "session-1",
		config:        cfg,
		modelManager:  mgr,
		conv:          conv,
		store:         store,
		modelOverride: "gpt-6.2-sol",
	}

	req, useContinuation := continuationTestRequest(t, runner)
	if !useContinuation {
		t.Fatal("expected continuation to be used for a reasoning-capable model")
	}

	resp, err := runner.callModel(context.Background(), req, useContinuation)
	if err != nil {
		t.Fatalf("callModel(first) error = %v", err)
	}
	if runner.continuation.Hit() {
		t.Fatal("first turn should not be a hit: no represented prefix yet")
	}
	if !runner.continuation.Active() {
		t.Fatal("expected an active continuation after the first turn")
	}
	if len(requests) != 1 {
		t.Fatalf("expected exactly one request so far, got %d", len(requests))
	}

	text, _ := model.ExtractTextContent(resp.Choices[0].Message.Content)
	conv.AddAssistantMessageWithReasoningDetails(text, resp.Choices[0].Message.Reasoning, resp.Choices[0].Message.ReasoningDetails)
	conv.AddUserMessage("continue")

	req2, useContinuation2 := continuationTestRequest(t, runner)
	if !useContinuation2 {
		t.Fatal("expected continuation to still be used on the second turn")
	}
	resp2, err := runner.callModel(context.Background(), req2, useContinuation2)
	if err != nil {
		t.Fatalf("callModel(second) error = %v", err)
	}
	if !runner.continuation.Hit() {
		t.Fatal("expected the second turn to reuse the represented prefix (hit)")
	}
	if len(requests) != 2 {
		t.Fatalf("expected two requests total, got %d", len(requests))
	}

	// Persistence: a fresh coordinator restored for the same session should
	// come back active without another round trip.
	finalTranscript := append(append([]model.Message(nil), req2.Messages...), resp2.Choices[0].Message)
	restored := model.NewContinuationCoordinator(mgr, store, "session-1")
	restored.Restore("openai", "openai/gpt-6.2-sol", finalTranscript)
	if !restored.Active() {
		t.Fatal("expected restored coordinator to be active from persisted state")
	}
}

func TestRunner_WorkingSetEvictionStartsNewContinuationEpoch(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "live"
		if restart {
			name = "restart"
		}
		t.Run(name, func(t *testing.T) {
			var requests []map[string]any
			server := openAIContinuationTestServer(t, &requests, "ok")
			t.Cleanup(server.Close)
			cfg := newContinuationTestConfig(server.URL)
			cfg.Resources.SessionMemoryBytes = 64 << 10
			mgr, err := model.NewManager(cfg)
			if err != nil {
				t.Fatal(err)
			}
			store, err := storage.New(t.TempDir() + "/continuation.db")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			if err := store.EnsureSession("session-1"); err != nil {
				t.Fatal(err)
			}
			conv := conversation.New("session-1")
			conv.AddUserMessage("original task")
			runner := &Runner{sessionID: "session-1", config: cfg, modelManager: mgr,
				conv: conv, store: store, modelOverride: "gpt-6.2-sol"}
			req, useContinuation := continuationTestRequest(t, runner)
			if _, err := runner.callModel(context.Background(), req, useContinuation); err != nil {
				t.Fatal(err)
			}
			for range 100 {
				conv.AddAssistantMessage(strings.Repeat("history ", 256))
			}
			if err := conv.SaveAllMessages(store); err != nil {
				t.Fatal(err)
			}
			if restart {
				runner.conv = conversation.New("session-1")
				if err := runner.conv.LoadWorkingSet(store, runnerWorkingMemoryBytes(cfg, false)); err != nil {
					t.Fatal(err)
				}
				runner.continuation = nil
			} else if err := runner.boundWorkingSet(); err != nil {
				t.Fatal(err)
			}
			if !runner.conv.HasPartialHistory() {
				t.Fatal("history did not exceed the working budget")
			}
			req, useContinuation = continuationTestRequest(t, runner)
			if _, err := runner.callModel(context.Background(), req, useContinuation); err != nil {
				t.Fatal(err)
			}
			if runner.continuation.Hit() || !runner.continuation.Active() || len(requests) != 2 {
				t.Fatal("trimmed history reused the previous epoch or repeated a provider call")
			}
			canonical, err := store.GetAllMessages("session-1")
			if err != nil || len(canonical) != 101 || canonical[0].Content != "original task" {
				t.Fatalf("canonical history changed: count=%d error=%v", len(canonical), err)
			}
		})
	}
}

// TestRunner_ProjectionAloneBoundsLargeTranscript proves the
// non-continuation path, now that it starts from the
// full transcript (conv.ToModelMessages) instead of running an independent
// ToEfficientModelMessages compaction pass first, still ends up bounded: the
// single ProjectModelMessagesForRequestPinned pass is enough on its own.
func TestRunner_ProjectionAloneBoundsLargeTranscript(t *testing.T) {
	t.Parallel()
	cfg := newContinuationTestConfig("")
	cfg.Models.ProviderContinuation = false
	mgr, err := model.NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	conv := conversation.New("session-1")
	for i := 0; i < 400; i++ {
		conv.AddUserMessage(strings.Repeat("large transcript evidence ", 200))
		conv.AddAssistantMessage(strings.Repeat("assistant response evidence ", 200))
	}

	runner := &Runner{
		sessionID:     "session-1",
		config:        cfg,
		modelManager:  mgr,
		conv:          conv,
		modelOverride: "gpt-4o",
	}

	req, useContinuation := continuationTestRequest(t, runner)
	if useContinuation {
		t.Fatal("expected the non-continuation path for this test")
	}

	full := conv.ToModelMessages()
	fullEstimate := model.EstimateRequestTokens(model.ChatRequest{Model: req.Model, Messages: full})
	projectedEstimate := model.EstimateRequestTokens(req)

	// Compaction shapes content in place rather than dropping messages, so
	// the bound to check is total estimated size, not message count.
	if projectedEstimate.Total >= fullEstimate.Total {
		t.Fatalf("projected request (%d tokens) is not smaller than the full transcript (%d tokens)", projectedEstimate.Total, fullEstimate.Total)
	}
	const boundedCeiling = 200_000 // generous upper bound for the default fallback budget
	if projectedEstimate.Total > boundedCeiling {
		t.Fatalf("projected request = %d tokens, want <= %d (projection alone should bound the request)", projectedEstimate.Total, boundedCeiling)
	}
}

func TestRunner_ContinuationErrorFallsBackToNormalChatCompletion(t *testing.T) {
	t.Parallel()
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/responses" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"boom"}}`)
			return
		}
		// Normal chat/completions fallback path.
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"id":"chatcmpl-1",
			"model":"gpt-6.2-sol",
			"choices":[{"index":0,"message":{"role":"assistant","content":"fallback ok"},"finish_reason":"stop"}]
		}`)
	}))
	defer server.Close()

	cfg := newContinuationTestConfig(server.URL)
	mgr, err := model.NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	conv := conversation.New("session-1")
	conv.AddUserMessage("hello")

	runner := &Runner{
		sessionID:     "session-1",
		config:        cfg,
		modelManager:  mgr,
		conv:          conv,
		modelOverride: "gpt-6.2-sol",
	}

	req, useContinuation := continuationTestRequest(t, runner)
	if !useContinuation {
		t.Fatal("expected continuation to be attempted")
	}

	resp, err := runner.callModel(context.Background(), req, useContinuation)
	if err != nil {
		t.Fatalf("expected the normal-path fallback to succeed, got error: %v", err)
	}
	if resp == nil || len(resp.Choices) == 0 || resp.Choices[0].Message.Content != "fallback ok" {
		t.Fatalf("expected fallback response content, got %#v", resp)
	}
	if runner.continuation.Active() {
		t.Fatal("expected the cursor to be reset after a continuation error")
	}
}
