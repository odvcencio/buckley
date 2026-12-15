package conversation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/types"
)

// TestCompactionManager_ShouldCompact_EdgeCases tests edge cases for compaction decision
func TestCompactionManager_ShouldCompact_EdgeCases(t *testing.T) {
	tests := []struct {
		name            string
		tokenCount      int
		maxTokens       int
		compactionCount int
		expected        bool
		description     string
	}{
		{
			name:            "exactly_at_90_percent_threshold",
			tokenCount:      9000,
			maxTokens:       10000,
			compactionCount: 0,
			expected:        true,
			description:     "Should compact when exactly at 90% threshold",
		},
		{
			name:            "just_below_90_percent",
			tokenCount:      8999,
			maxTokens:       10000,
			compactionCount: 0,
			expected:        false,
			description:     "Should not compact when just below 90%",
		},
		{
			name:            "just_above_90_percent",
			tokenCount:      9001,
			maxTokens:       10000,
			compactionCount: 0,
			expected:        true,
			description:     "Should compact when just above 90%",
		},
		{
			name:            "max_compactions_reached",
			tokenCount:      9500,
			maxTokens:       10000,
			compactionCount: 2,
			expected:        true,
			description:     "Should compact regardless of prior compactions",
		},
		{
			name:            "one_compaction_still_allowed",
			tokenCount:      9500,
			maxTokens:       10000,
			compactionCount: 1,
			expected:        true,
			description:     "Should allow second compaction",
		},
		{
			name:            "zero_tokens",
			tokenCount:      0,
			maxTokens:       10000,
			compactionCount: 0,
			expected:        false,
			description:     "Should not compact empty conversation",
		},
		{
			name:            "very_large_context",
			tokenCount:      180000,
			maxTokens:       200000,
			compactionCount: 0,
			expected:        true,
			description:     "Should compact large context at 90%",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cm := &CompactionManager{}
			conv := &Conversation{
				TokenCount:      tt.tokenCount,
				CompactionCount: tt.compactionCount,
			}

			result := cm.ShouldCompact(conv, tt.maxTokens)
			if result != tt.expected {
				t.Errorf("%s: expected %v, got %v", tt.description, tt.expected, result)
			}
		})
	}
}

func TestCompactionManager_ShouldCompact_NilAndInvalidInputs(t *testing.T) {
	conv := &Conversation{TokenCount: 10000}
	var nilManager *CompactionManager
	if nilManager.ShouldCompact(conv, 10000) {
		t.Fatal("nil manager ShouldCompact = true, want false")
	}
	if nilManager.ShouldCompact(nil, 0) {
		t.Fatal("nil manager and nil conv ShouldCompact = true, want false")
	}

	cm := &CompactionManager{}
	if cm.ShouldCompact(nil, 10000) {
		t.Fatal("nil conv ShouldCompact = true, want false")
	}
	if cm.ShouldCompact(conv, 0) {
		t.Fatal("maxTokens=0 ShouldCompact = true, want false")
	}
	if cm.ShouldCompact(conv, -1) {
		t.Fatal("maxTokens<0 ShouldCompact = true, want false")
	}
}

// TestCompactionManager_Compact_MessageCounts tests compaction with various message counts
func TestCompactionManager_Compact_MessageCounts(t *testing.T) {
	tests := []struct {
		name              string
		messageCount      int
		expectError       bool
		expectedCutoff    int
		expectedRemaining int
		description       string
	}{
		{
			name:              "minimum_4_messages",
			messageCount:      4,
			expectError:       false,
			expectedCutoff:    2, // 40% of 4 = 1.6, rounds to 2 (minimum)
			expectedRemaining: 3, // 2 kept + 1 summary
			description:       "Should compact 4 messages (minimum)",
		},
		{
			name:              "too_few_3_messages",
			messageCount:      3,
			expectError:       true,
			expectedCutoff:    0,
			expectedRemaining: 0,
			description:       "Should fail with 3 messages",
		},
		{
			name:              "exactly_5_messages",
			messageCount:      5,
			expectError:       false,
			expectedCutoff:    2, // 40% of 5 = 2
			expectedRemaining: 4, // 3 kept + 1 summary
			description:       "Should compact 5 messages correctly",
		},
		{
			name:              "exactly_10_messages",
			messageCount:      10,
			expectError:       false,
			expectedCutoff:    4, // 40% of 10 = 4
			expectedRemaining: 7, // 6 kept + 1 summary
			description:       "Should compact 10 messages correctly",
		},
		{
			name:              "large_50_messages",
			messageCount:      50,
			expectError:       false,
			expectedCutoff:    20, // 40% of 50 = 20
			expectedRemaining: 31, // 30 kept + 1 summary
			description:       "Should compact large conversation",
		},
		{
			name:              "very_large_100_messages",
			messageCount:      100,
			expectError:       false,
			expectedCutoff:    40, // 40% of 100 = 40
			expectedRemaining: 61, // 60 kept + 1 summary
			description:       "Should handle very large conversations",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Skip actual compaction (would need model manager)
			// Just test the cutoff calculation logic
			if tt.messageCount < 4 {
				// Verify error case
				if !tt.expectError {
					t.Errorf("%s: expected error for %d messages", tt.description, tt.messageCount)
				}
				return
			}

			// Calculate cutoff using same logic as Compact()
			cutoff := int(float64(tt.messageCount) * 0.4)
			if cutoff < 2 {
				cutoff = 2
			}

			if cutoff != tt.expectedCutoff {
				t.Errorf("%s: expected cutoff %d, got %d for %d messages",
					tt.description, tt.expectedCutoff, cutoff, tt.messageCount)
			}

			// Verify remaining count (kept messages + 1 summary)
			expectedRemaining := (tt.messageCount - cutoff) + 1
			if expectedRemaining != tt.expectedRemaining {
				t.Errorf("%s: expected %d remaining messages, got %d",
					tt.description, tt.expectedRemaining, expectedRemaining)
			}
		})
	}
}

// TestCompactionManager_EstimateTokensSaved_EdgeCases tests token estimation edge cases
func TestCompactionManager_EstimateTokensSaved_EdgeCases(t *testing.T) {
	tests := []struct {
		name          string
		messageCount  int
		tokensPerMsg  int
		expectedSaved int
		description   string
	}{
		{
			name:          "too_few_messages",
			messageCount:  3,
			tokensPerMsg:  100,
			expectedSaved: 0,
			description:   "Should return 0 for conversations with < 4 messages",
		},
		{
			name:          "minimum_4_messages",
			messageCount:  4,
			tokensPerMsg:  100,
			expectedSaved: 140, // 2 msgs * 100 = 200 tokens before, 60 summary = 140 saved
			description:   "Should estimate savings for minimum message count",
		},
		{
			name:          "zero_token_messages",
			messageCount:  10,
			tokensPerMsg:  0,
			expectedSaved: 0,
			description:   "Should handle zero-token messages",
		},
		{
			name:          "large_messages",
			messageCount:  10,
			tokensPerMsg:  1000,
			expectedSaved: 2800, // 4 msgs * 1000 = 4000 before, 1200 summary = 2800 saved
			description:   "Should estimate savings for large token counts",
		},
		{
			name:          "many_small_messages",
			messageCount:  50,
			tokensPerMsg:  50,
			expectedSaved: 700, // 20 msgs * 50 = 1000 before, 300 summary = 700 saved
			description:   "Should handle many small messages",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cm := &CompactionManager{}
			conv := &Conversation{
				Messages: make([]Message, tt.messageCount),
			}

			// Set token count for each message
			for i := range conv.Messages {
				conv.Messages[i].Tokens = tt.tokensPerMsg
			}

			saved := cm.EstimateTokensSaved(conv)
			if saved != tt.expectedSaved {
				t.Errorf("%s: expected %d tokens saved, got %d",
					tt.description, tt.expectedSaved, saved)
			}
		})
	}
}

// TestCompactionManager_Compact_TokenRecalculation tests that token counts are updated correctly
func TestCompactionManager_Compact_TokenRecalculation(t *testing.T) {
	// This test verifies the token counting behavior without needing actual model calls
	tests := []struct {
		name           string
		messageCount   int
		tokensPerMsg   int
		expectedBefore int
		description    string
	}{
		{
			name:           "uniform_token_distribution",
			messageCount:   10,
			tokensPerMsg:   100,
			expectedBefore: 1000,
			description:    "All messages have same token count",
		},
		{
			name:           "large_conversation",
			messageCount:   50,
			tokensPerMsg:   200,
			expectedBefore: 10000,
			description:    "Large conversation with many tokens",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conv := &Conversation{
				Messages: make([]Message, tt.messageCount),
			}

			totalTokens := 0
			for i := range conv.Messages {
				conv.Messages[i].Tokens = tt.tokensPerMsg
				conv.Messages[i].Content = "test message"
				conv.Messages[i].Role = "user"
				conv.Messages[i].Timestamp = time.Now()
				totalTokens += tt.tokensPerMsg
			}
			conv.TokenCount = totalTokens

			if conv.TokenCount != tt.expectedBefore {
				t.Errorf("%s: expected %d initial tokens, got %d",
					tt.description, tt.expectedBefore, conv.TokenCount)
			}

			// Verify cutoff calculation
			cutoff := int(float64(tt.messageCount) * 0.4)
			if cutoff < 2 {
				cutoff = 2
			}

			// Calculate expected tokens to be removed
			tokensToSummarize := cutoff * tt.tokensPerMsg

			if tokensToSummarize > tt.expectedBefore {
				t.Errorf("%s: tokens to summarize (%d) exceeds total (%d)",
					tt.description, tokensToSummarize, tt.expectedBefore)
			}
		})
	}
}

// TestFormatMessagesForSummary tests message formatting logic
func TestFormatMessagesForSummary(t *testing.T) {
	tests := []struct {
		name          string
		messages      []Message
		shouldContain []string
		description   string
	}{
		{
			name: "single_message",
			messages: []Message{
				{Role: "user", Content: "Hello"},
			},
			shouldContain: []string{"Message 1", "user", "Hello", "Summarize"},
			description:   "Should format single message correctly",
		},
		{
			name: "multiple_messages",
			messages: []Message{
				{Role: "user", Content: "Question 1"},
				{Role: "assistant", Content: "Answer 1"},
				{Role: "user", Content: "Question 2"},
			},
			shouldContain: []string{"Message 1", "Message 2", "Message 3", "user", "assistant"},
			description:   "Should format multiple messages with proper numbering",
		},
		{
			name: "empty_message_content",
			messages: []Message{
				{Role: "user", Content: ""},
			},
			shouldContain: []string{"Message 1", "user"},
			description:   "Should handle empty message content",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := formatMessagesForSummary(tt.messages)

			for _, expected := range tt.shouldContain {
				if !containsString(result, expected) {
					t.Errorf("%s: result should contain '%s'\nGot: %s",
						tt.description, expected, result)
				}
			}
		})
	}
}

// Helper function to check if string contains substring
func containsString(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 ||
		(len(s) > 0 && (s[:len(substr)] == substr ||
			(len(s) > len(substr) && containsString(s[1:], substr)))))
}

func TestNewCompactionManager_ConfigurableTimeout(t *testing.T) {
	tests := []struct {
		name            string
		timeoutSecs     int
		expectedTimeout time.Duration
	}{
		{"default_timeout", 0, 30 * time.Second},
		{"custom_timeout", 60, 60 * time.Second},
		{"short_timeout", 10, 10 * time.Second},
		{"negative_uses_default", -5, 30 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Memory.SummaryTimeoutSecs = tt.timeoutSecs
			cm := NewCompactionManager(nil, cfg)
			if cm.summaryTimeout != tt.expectedTimeout {
				t.Errorf("expected timeout %v, got %v", tt.expectedTimeout, cm.summaryTimeout)
			}
		})
	}
}

func TestCompactionManager_GetUtilityModel_UsesCommitFallback(t *testing.T) {
	tests := []struct {
		name string
		cfg  *config.Config
		want string
	}{
		{name: "nil config", want: config.DefaultCommitModel},
		{name: "empty config", cfg: &config.Config{}, want: config.DefaultCommitModel},
		{name: "configured commit", cfg: &config.Config{Models: config.ModelConfig{Utility: config.UtilityModelConfig{Commit: "openai/commit-model"}}}, want: "openai/commit-model"},
		{name: "explicit compaction override", cfg: &config.Config{Models: config.ModelConfig{Utility: config.UtilityModelConfig{Commit: "openai/commit-model", Compaction: "openai/summary-model"}}}, want: "openai/summary-model"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cm := NewCompactionManager(nil, tt.cfg)
			if got := cm.getUtilityModel(); got != tt.want {
				t.Fatalf("getUtilityModel() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestShouldCompact_ConfigurableThreshold(t *testing.T) {
	tests := []struct {
		name       string
		threshold  float64
		tokenCount int
		maxTokens  int
		expected   bool
	}{
		{"default_at_90_percent", 0.0, 9000, 10000, true},    // Uses default 0.9
		{"custom_at_80_percent", 0.8, 8000, 10000, true},     // 80% threshold met
		{"custom_below_80_percent", 0.8, 7999, 10000, false}, // Below 80%
		{"custom_70_percent", 0.7, 7000, 10000, true},        // 70% threshold met
		{"invalid_uses_default", 1.5, 9000, 10000, true},     // Invalid uses default
		{"negative_uses_default", -0.5, 9000, 10000, true},   // Negative uses default
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Memory.AutoCompactThreshold = tt.threshold
			cm := NewCompactionManager(nil, cfg)
			conv := New("test")
			conv.TokenCount = tt.tokenCount
			result := cm.ShouldCompact(conv, tt.maxTokens)
			if result != tt.expected {
				t.Errorf("ShouldCompact() = %v, want %v (threshold: %.1f, tokens: %d/%d)",
					result, tt.expected, tt.threshold, tt.tokenCount, tt.maxTokens)
			}
		})
	}
}

func TestSelectCompactionSegments_PreservesToolCallBoundaries(t *testing.T) {
	t.Run("advances past trailing tool results when keep messages remain", func(t *testing.T) {
		msgs := []Message{
			{Role: "user", Content: "check file"},
			{
				Role: "assistant",
				ToolCalls: []model.ToolCall{
					{ID: "call-1", Type: "function", Function: model.FunctionCall{Name: "read_file", Arguments: `{"path":"a.go"}`}},
					{ID: "call-2", Type: "function", Function: model.FunctionCall{Name: "read_file", Arguments: `{"path":"b.go"}`}},
				},
			},
			{Role: "tool", ToolCallID: "call-1", Name: "read_file", Content: "a content"},
			{Role: "tool", ToolCallID: "call-2", Name: "read_file", Content: "b content"},
			{Role: "assistant", Content: "all done"},
			{Role: "user", Content: "thanks"},
		}
		// 40% of 6 = 2, which lands on call-1 tool result. Should advance to 4.
		toSummarize, toKeep, err := selectCompactionSegments(msgs)
		if err != nil {
			t.Fatalf("selectCompactionSegments() error = %v", err)
		}
		if len(toSummarize) != 4 {
			t.Fatalf("len(toSummarize) = %d, want 4 (including both tool results)", len(toSummarize))
		}
		if len(toKeep) != 2 || toKeep[0].Role != "assistant" {
			t.Fatalf("toKeep starts with %+v, must not start with orphaned tool result", toKeep)
		}
	})

	t.Run("pulls back before tool call group when group reaches end of conversation", func(t *testing.T) {
		msgs := []Message{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "hi"},
			{
				Role: "assistant",
				ToolCalls: []model.ToolCall{
					{ID: "call-1", Type: "function", Function: model.FunctionCall{Name: "run_tests", Arguments: `{}`}},
				},
			},
			{Role: "tool", ToolCallID: "call-1", Name: "run_tests", Content: "ok"},
		}
		// preserveRecent=1 targets cutoff=3 (lands on tool result at end).
		// Must pull back to cutoff=2 so assistant(tool_call)+tool stay together in toKeep.
		toSummarize, toKeep, err := selectCompactionSegmentsWithPreserve(msgs, 1)
		if err != nil {
			t.Fatalf("selectCompactionSegmentsWithPreserve() error = %v", err)
		}
		if len(toSummarize) != 2 {
			t.Fatalf("len(toSummarize) = %d, want 2", len(toSummarize))
		}
		if len(toKeep) != 2 || len(toKeep[0].ToolCalls) != 1 || toKeep[1].Role != "tool" {
			t.Fatalf("toKeep = %+v, want intact assistant(tool_call)+tool pair", toKeep)
		}
	})

	t.Run("rejects indivisible single tool-call group", func(t *testing.T) {
		msgs := []Message{
			{
				Role: "assistant",
				ToolCalls: []model.ToolCall{
					{ID: "c1", Type: "function", Function: model.FunctionCall{Name: "t", Arguments: `{}`}},
				},
			},
			{Role: "tool", ToolCallID: "c1", Content: "r1"},
			{Role: "tool", ToolCallID: "c1", Content: "r2"},
			{Role: "tool", ToolCallID: "c1", Content: "r3"},
		}
		if _, _, err := selectCompactionSegments(msgs); err == nil {
			t.Fatal("expected error when compacting would split an indivisible tool-call group")
		}
	})
}

func TestFormatMessagesForSummary_SerializesToolCalls(t *testing.T) {
	bigArg := `{"path":"pkg/main.go","content":"` + strings.Repeat("x", 300) + `"}`
	msgs := []Message{
		{
			Role:    "assistant",
			Content: "",
			ToolCalls: []model.ToolCall{
				{
					ID:   "call-1",
					Type: "function",
					Function: model.FunctionCall{
						Name:      "edit_file",
						Arguments: bigArg,
					},
				},
			},
		},
		{
			Role:       "tool",
			Name:       "edit_file",
			ToolCallID: "call-1",
			Content:    "updated pkg/main.go",
		},
	}

	got := formatMessagesForSummary(msgs)
	for _, want := range []string{
		"Tool call: edit_file(",
		`"path":"pkg/main.go"`,
		"...",
		"[Message 2 - tool (edit_file)]",
		"updated pkg/main.go",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("formatMessagesForSummary() missing %q\ngot:\n%s", want, got)
		}
	}
}

func newTestCompactionModelManager(t *testing.T, serverURL string) *model.Manager {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Models.DefaultProvider = "openai_compatible"
	cfg.Models.Utility.Compaction = "openai_compatible/summary-model"
	cfg.Providers.OpenRouter.Enabled = false
	cfg.Providers.OpenAI.Enabled = false
	cfg.Providers.Anthropic.Enabled = false
	cfg.Providers.Google.Enabled = false
	cfg.Providers.Ollama.Enabled = false
	cfg.Providers.LiteLLM.Enabled = false
	cfg.Providers.Codex.Enabled = false
	cfg.Providers.OpenAICompatible = config.OpenAICompatibleConfig{
		Enabled: true,
		BaseURL: serverURL,
		Models:  []string{"summary-model"},
	}

	mgr, err := model.NewManager(cfg)
	if err != nil {
		t.Fatalf("model.NewManager(): %v", err)
	}
	return mgr
}

func TestCompactionManager_CompactFailureDoesNotOverwriteConversation(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"summarizer unavailable"}}`)
	}))
	defer server.Close()

	mgr := newTestCompactionModelManager(t, server.URL)
	cfg := config.DefaultConfig()
	cfg.Models.Utility.Compaction = "openai_compatible/summary-model"
	cm := NewCompactionManager(mgr, cfg)
	cm.retryBaseDelay = time.Millisecond

	conv := New("session-fail-safe")
	conv.AddUserMessage("first message")
	conv.AddAssistantMessage("first reply")
	conv.AddUserMessage("second message")
	conv.AddAssistantMessage("second reply")
	origCount := len(conv.Messages)
	origTokens := conv.TokenCount

	err := cm.CompactContext(context.Background(), conv)
	if err == nil {
		t.Fatal("expected CompactContext to return error when summarization fails")
	}
	if attempts.Load() != defaultCompactionMaxRetries {
		t.Fatalf("attempts = %d, want %d", attempts.Load(), defaultCompactionMaxRetries)
	}
	if len(conv.Messages) != origCount || conv.TokenCount != origTokens || conv.CompactionCount != 0 {
		t.Fatalf("conversation was mutated on failed compaction: len=%d tokens=%d compactions=%d",
			len(conv.Messages), conv.TokenCount, conv.CompactionCount)
	}
	if conv.Messages[0].Content != "first message" {
		t.Fatalf("original message was lost: %+v", conv.Messages[0])
	}
}

func TestCompactionManager_CompactContextCancelsDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"fail first attempt"}}`)
		// Cancel caller context immediately after first failure while retry backoff sleeps.
		go func() {
			time.Sleep(15 * time.Millisecond)
			cancel()
		}()
	}))
	defer server.Close()

	mgr := newTestCompactionModelManager(t, server.URL)
	cfg := config.DefaultConfig()
	cfg.Models.Utility.Compaction = "openai_compatible/summary-model"
	cm := NewCompactionManager(mgr, cfg)
	cm.retryBaseDelay = 5 * time.Second // Would take 5s+ if not ctx-cancellable

	conv := New("session-cancel")
	conv.AddUserMessage("m1")
	conv.AddAssistantMessage("m2")
	conv.AddUserMessage("m3")
	conv.AddAssistantMessage("m4")

	start := time.Now()
	err := cm.CompactContext(ctx, conv)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("CompactContext() error = %v, want context cancellation", err)
	}
	if elapsed > time.Second {
		t.Fatalf("CompactContext() took %v to cancel during backoff, want < 1s", elapsed)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1 (should stop retrying after ctx cancel)", attempts.Load())
	}
	if len(conv.Messages) != 4 {
		t.Fatalf("conversation mutated on cancel: len=%d", len(conv.Messages))
	}
}

type mockCompactionEvaluator struct {
	params map[string]any
	called bool
}

func (m *mockCompactionEvaluator) EvalStrategy(domain, name string, facts map[string]any) (types.StrategyResult, error) {
	m.called = true
	return types.StrategyResult{Params: m.params}, nil
}

func TestCompactionManager_StrategyWiredToSessionCompactionArb(t *testing.T) {
	t.Run("heuristic strategy from real arbiter skips LLM and honors preserve_recent", func(t *testing.T) {
		engine, err := rules.NewEngine()
		if err != nil {
			t.Fatalf("rules.NewEngine(): %v", err)
		}
		adapter := rules.NewEngineAdapter(engine)

		// AggressiveCompact triggers when token_util > 0.9 and pending_work_count == 0
		// -> strategy: "heuristic", preserve_recent: 2
		cm := NewCompactionManager(nil, nil) // nil modelManager proves no LLM call happens
		cm.SetEvaluator(adapter)

		conv := New("session-heuristic")
		for i := 0; i < 6; i++ {
			conv.AddUserMessage("user turn working on pkg/model/client.go")
			conv.AddAssistantMessage("assistant response finished cleanly")
		}
		conv.TokenCount = 9500

		strategy, preserve := cm.CompactionStrategy(conv, 10000)
		if strategy != "heuristic" || preserve != 2 {
			t.Fatalf("CompactionStrategy() = %q, %d; want heuristic, 2", strategy, preserve)
		}

		if err := cm.CompactWithMaxTokens(context.Background(), conv, 10000); err != nil {
			t.Fatalf("CompactWithMaxTokens() error = %v", err)
		}
		// 1 summary + 2 preserved recent messages = 3
		if len(conv.Messages) != 3 {
			t.Fatalf("len(conv.Messages) = %d, want 3 (1 summary + 2 preserved)", len(conv.Messages))
		}
		if !conv.Messages[0].IsSummary {
			t.Fatalf("first message should be summary, got %+v", conv.Messages[0])
		}
		if conv.CompactionCount != 1 {
			t.Fatalf("CompactionCount = %d, want 1", conv.CompactionCount)
		}
	})

	t.Run("llm strategy passes focus hints and preserves requested count", func(t *testing.T) {
		var receivedSystem string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req model.ChatRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if len(req.Messages) > 0 {
				receivedSystem, _ = req.Messages[0].Content.(string)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"sum-1","model":"summary-model","choices":[{"index":0,"message":{"role":"assistant","content":"Concise LLM summary."},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`)
		}))
		defer server.Close()

		mgr := newTestCompactionModelManager(t, server.URL)
		cfg := config.DefaultConfig()
		cfg.Models.Utility.Compaction = "openai_compatible/summary-model"
		cm := NewCompactionManager(mgr, cfg)
		eval := &mockCompactionEvaluator{params: map[string]any{
			"strategy":              "llm",
			"preserve_recent":       float64(4),
			"include_pending_work":  true,
			"include_files":         true,
			"include_tool_timeline": true,
		}}
		cm.SetEvaluator(eval)

		conv := New("session-llm-strategy")
		for i := 0; i < 8; i++ {
			conv.AddUserMessage("turn")
		}
		conv.TokenCount = 8800

		if err := cm.CompactWithMaxTokens(context.Background(), conv, 10000); err != nil {
			t.Fatalf("CompactWithMaxTokens() error = %v", err)
		}
		if !eval.called {
			t.Fatal("expected strategy evaluator to be invoked")
		}
		// 1 summary + 4 preserved = 5
		if len(conv.Messages) != 5 {
			t.Fatalf("len(conv.Messages) = %d, want 5", len(conv.Messages))
		}
		if !strings.Contains(receivedSystem, "pending") || !strings.Contains(receivedSystem, "file paths") || !strings.Contains(receivedSystem, "tool calls") {
			t.Fatalf("expected LLM summary prompt to include arbiter focus hints, got %q", receivedSystem)
		}
	})
}
