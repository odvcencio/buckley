package agentloop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/runledger"
)

func TestController_PartialRetryKeepsCompletedWorkAndReplays(t *testing.T) {
	withoutTransportBackoff(t)
	ledger, ev, runID := newDurableControllerStores(t)
	history := &recordingHistory{}
	providerCalls, writes, notices := 0, 0, 0
	config := ControllerConfig{
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return testToolRequest(model.ChatRequest{Model: "test-model", Messages: append([]model.Message{{Role: "user", Content: "write once then report"}}, history.messages...)}, "write_file"), nil
		},
		CallModel: ModelCallerFunc(func(_ context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
			providerCalls++
			switch providerCalls {
			case 1:
				return toolCallResponse("completed-write", "write_file", `{"path":"done.txt"}`, model.Usage{TotalTokens: 1}), nil
			case 2:
				return toolCallResponse("incomplete-write", "write_file", `{"path":"unsafe`, model.Usage{TotalTokens: 2}), io.ErrUnexpectedEOF
			case 3:
				if !strings.Contains(fmt.Sprint(req.Messages), "write completed") || strings.Contains(fmt.Sprint(req.Messages), "incomplete-write") {
					t.Fatalf("retry history=%+v", req.Messages)
				}
				return textResponse("completed safely", model.Usage{TotalTokens: 3}), nil
			default:
				t.Fatalf("unexpected provider replay %d", providerCalls)
				return nil, nil
			}
		}),
		DispatchTools: ToolDispatcherFunc(func(_ context.Context, calls []model.ToolCall) ([]ToolOutcome, error) {
			writes++
			if len(calls) != 1 || calls[0].ID != "completed-write" {
				t.Fatalf("dispatched partial calls: %+v", calls)
			}
			return []ToolOutcome{{Content: "write completed", Success: true}}, nil
		}),
		OnModelRetry: func(notice string) {
			notices++
			if !strings.Contains(notice, "unexpected EOF") || !strings.Contains(notice, "1 incomplete tool calls were not executed") {
				t.Fatal(notice)
			}
		},
		RunLedger: ledger, Evidence: ev, StepJournal: ledger, RunID: runID, SessionID: "durable-test", TaskID: "partial-retry", TurnID: "partial-retry-turn",
	}
	for _, replay := range []bool{false, true} {
		history = &recordingHistory{}
		config.History = history
		controller, err := NewController(config)
		if err != nil {
			t.Fatal(err)
		}
		result, err := controller.Run(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if result.Partial || result.CompletionStatus != CompletionConclusive || result.Content != "completed safely" || result.Usage.TotalTokens != 6 {
			t.Fatalf("replay=%v result=%+v", replay, result)
		}
		if providerCalls != 3 || writes != 1 || len(history.messages) != 3 {
			t.Fatalf("replay=%v calls=%d writes=%d history=%+v", replay, providerCalls, writes, history.messages)
		}
	}
	if notices != 2 {
		t.Fatalf("recovery notices=%d", notices)
	}
}

func TestController_PartialRetryIsBoundedAndRedacted(t *testing.T) {
	withoutTransportBackoff(t)
	secret := "sk-or-v1-" + strings.Repeat("a", 64)
	err := &model.APIError{StatusCode: 503, Message: "upstream overloaded; credential=" + secret, Retryable: true}
	calls, notices, dispatches := 0, 0, 0
	controller, buildErr := NewController(ControllerConfig{
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return testToolRequest(model.ChatRequest{Model: "test-model"}, "write_file"), nil
		},
		CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
			calls++
			return toolCallResponse("never-run", "write_file", `{}`, model.Usage{TotalTokens: 1}), err
		}),
		DispatchTools: ToolDispatcherFunc(func(context.Context, []model.ToolCall) ([]ToolOutcome, error) { dispatches++; return nil, nil }),
		OnModelRetry: func(notice string) {
			notices++
			if strings.Contains(notice, secret) || !strings.Contains(notice, "overloaded") {
				t.Fatal(notice)
			}
		},
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	result, runErr := controller.Run(t.Context())
	if runErr == nil || !result.Partial || calls != maxTransportRetries+1 || notices != maxTransportRetries || dispatches != 0 {
		t.Fatalf("result=%+v error=%v calls=%d notices=%d dispatches=%d", result, runErr, calls, notices, dispatches)
	}
	notice := PresentIncompleteResult(runErr)
	if strings.Contains(notice.Message, "upstream overloaded") || strings.Contains(notice.Message, secret) {
		t.Fatal("provider details leaked into the public incomplete notice")
	}
	if !strings.Contains(result.Termination.ProviderError, "HTTP 503") || strings.Contains(result.Termination.ProviderError, secret) {
		t.Fatal("local provider cause lost or unredacted")
	}
}

func TestController_PartialCancellationDoesNotRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	controller, err := NewController(ControllerConfig{
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return model.ChatRequest{Model: "test-model"}, nil
		},
		CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
			calls++
			cancel()
			return textResponse("partial", model.Usage{}), context.Canceled
		}),
		OnModelRetry: func(string) { t.Error("cancelled turn retried") },
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := controller.Run(ctx)
	if !errors.Is(err, context.Canceled) || calls != 1 || !result.Partial {
		t.Fatalf("result=%+v error=%v calls=%d", result, err, calls)
	}
}

func TestController_PartialNativeOrAdapterRecoveryDoesNotRetry(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		model    string
		provider func(string) string
		response *model.ChatResponse
	}{
		{name: "native model", model: "codex", response: textResponse("native draft", model.Usage{})},
		{name: "native model alias", model: "codex/gpt-6", response: textResponse("native draft", model.Usage{})},
		{name: "routed native provider", model: "alias", provider: func(string) string { return "codex" }, response: textResponse("native draft", model.Usage{})},
		{name: "observed native provider", model: "alias", response: &model.ChatResponse{ExecutionIdentity: &model.ExecutionIdentity{ProviderID: "codex"}}},
		{name: "native agy model", model: "agy", response: textResponse("native draft", model.Usage{})},
		{name: "native agy model alias", model: "agy/gemini-4-neon-high", response: textResponse("native draft", model.Usage{})},
		{name: "routed native agy provider", model: "alias", provider: func(string) string { return "agy" }, response: textResponse("native draft", model.Usage{})},
		{name: "observed native agy provider", model: "alias", response: &model.ChatResponse{ExecutionIdentity: &model.ExecutionIdentity{ProviderID: "agy"}}},
		{name: "provider execution evidence", model: "test-model", response: &model.ChatResponse{ExecutionEvidence: []model.CommandExecutionEvidence{{Command: "write completed", Status: "completed"}}}},
		{name: "adapter attempt evidence", model: "test-model", response: &model.ChatResponse{AttemptEvidence: []model.ModelAttemptEvidence{{}}}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			calls := 0
			controller, err := NewController(ControllerConfig{
				BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
					return model.ChatRequest{Model: scenario.model}, nil
				},
				ProviderID: scenario.provider,
				CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
					calls++
					return scenario.response, io.ErrUnexpectedEOF
				}),
				OnModelRetry: func(string) { t.Error("native execution retried") },
			})
			if err != nil {
				t.Fatal(err)
			}
			result, err := controller.Run(t.Context())
			if !errors.Is(err, io.ErrUnexpectedEOF) || calls != 1 || !result.Partial {
				t.Fatalf("result=%+v error=%v calls=%d", result, err, calls)
			}
		})
	}
}

func TestController_PartialTurnDeadlineStaysTerminalOnReplay(t *testing.T) {
	ledger, ev, runID := newDurableControllerStores(t)
	calls := 0
	config := ControllerConfig{
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return model.ChatRequest{Model: "test-model"}, nil
		},
		CallModel: ModelCallerFunc(func(ctx context.Context, _ model.ChatRequest, _ bool) (*model.ChatResponse, error) {
			calls++
			<-ctx.Done()
			return textResponse("preserved draft", model.Usage{TotalTokens: 1}), ctx.Err()
		}),
		OnModelRetry: func(string) { t.Error("expired turn retried") },
		RunLedger:    ledger, Evidence: ev, StepJournal: ledger, RunID: runID,
		SessionID: "deadline-session", TaskID: "deadline-task", TurnID: "deadline-turn",
	}
	deadline, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)
	for attempt, ctx := range []context.Context{deadline, t.Context()} {
		controller, err := NewController(config)
		if err != nil {
			t.Fatal(err)
		}
		result, err := controller.Run(ctx)
		if err == nil || result.CompletionStatus != CompletionIncomplete || calls != 1 {
			t.Fatalf("expired response was lost or retried: result=%+v error=%v calls=%d", result, err, calls)
		}
		if attempt == 0 && (!result.Partial || result.Content != "preserved draft") {
			t.Fatalf("provider draft was lost: %+v", result)
		}
	}
	config.RunLedger, config.Evidence, config.StepJournal = nil, nil, nil
	controller, err := NewController(config)
	if err != nil {
		t.Fatal(err)
	}
	deadline, cancel = context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)
	round, _, err := controller.executeModelRound(deadline, &Result{}, 1)
	if !errors.Is(err, context.DeadlineExceeded) || round == nil || !round.partial || round.partialRetryable {
		t.Fatalf("expired response was classified as retryable: round=%+v error=%v", round, err)
	}
}

func TestController_PartialFinalizationRetriesAndReplays(t *testing.T) {
	withoutTransportBackoff(t)
	ledger, ev, runID := newDurableControllerStores(t)
	calls, dispatches := 0, 0
	for _, replay := range []bool{false, true} {
		controller := newFinalizationOrdinalController(t, ledger, ev, runID, "partial-finalization", "turn", &recordingHistory{},
			func(_ context.Context, call ModelDispatchCall) (*model.ChatResponse, error) {
				calls++
				switch calls {
				case 1:
					return toolCallResponse("completed-write", "write_file", `{}`, model.Usage{TotalTokens: 1}), nil
				case 2:
					if len(call.Request.Tools) != 0 {
						t.Fatal("finalization enabled tools")
					}
					return textResponse("incomplete final", model.Usage{TotalTokens: 2}), io.ErrUnexpectedEOF
				case 3:
					if call.StepID != StableStepID(runID, "partial-finalization", "turn", 1, "finalize", 1) || len(call.Request.Tools) != 0 {
						t.Fatalf("retry did not advance durable ordinal safely: %+v", call)
					}
					return textResponse("verified final answer", model.Usage{TotalTokens: 3}), nil
				default:
					t.Fatal("replay called provider")
					return nil, nil
				}
			}, func(context.Context, []model.ToolCall) ([]ToolOutcome, error) {
				dispatches++
				return []ToolOutcome{{Content: "write completed", Success: true}}, nil
			})
		result, err := controller.Run(t.Context())
		if err != nil || result.CompletionStatus != CompletionConclusive || result.Partial || result.Content != "verified final answer" || result.Usage.TotalTokens != 6 || calls != 3 || dispatches != 1 {
			t.Fatalf("replay=%v result=%+v error=%v calls=%d dispatches=%d", replay, result, err, calls, dispatches)
		}
	}
	for _, ordinal := range []int{0, 1} {
		step, err := ledger.GetStep(t.Context(), runID, StableStepID(runID, "partial-finalization", "turn", 1, "finalize", ordinal))
		if err != nil || step.Status != runledger.StepCompleted {
			t.Fatalf("partial finalization step not replayable: %+v %v", step, err)
		}
	}
}

func TestController_PartialRequestLimitKeepsDraftWithoutRetry(t *testing.T) {
	withoutTransportBackoff(t)
	for _, finalization := range []bool{false, true} {
		t.Run(fmt.Sprintf("finalization=%v", finalization), func(t *testing.T) {
			calls := 0
			config := ControllerConfig{
				MaxModelRequests: 1,
				BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
					return model.ChatRequest{Model: "test-model"}, nil
				},
				CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
					calls++
					return textResponse("last partial draft", model.Usage{TotalTokens: 1}), io.ErrUnexpectedEOF
				}),
				OnModelRetry: func(string) { t.Error("retry announced after the request budget was exhausted") },
			}
			controller, err := NewController(config)
			if err != nil {
				t.Fatal(err)
			}
			var result *Result
			if finalization {
				controller.cfg.FinalizeOnStop = true
				result, err = controller.finalizeStoppedTurn(t.Context(), &Result{CompletionStatus: CompletionIncomplete, Termination: Termination{Kind: "round_limit"}}, 1)
			} else {
				result, err = controller.Run(t.Context())
			}
			if err == nil || !result.Partial || result.Content != "last partial draft" || calls != 1 || result.ModelRequests != 1 {
				t.Fatalf("partial request budget lost evidence: result=%+v error=%v calls=%d", result, err, calls)
			}
		})
	}
}

func TestController_PartialSharedBudgetKeepsDraftWithoutRetryOrSleep(t *testing.T) {
	orig := transportRetrySleep
	sleeps := 0
	transportRetrySleep = func(ctx context.Context, attempt int, err error) error { sleeps++; return nil }
	t.Cleanup(func() { transportRetrySleep = orig })
	for _, finalization := range []bool{false, true} {
		t.Run(fmt.Sprintf("finalization=%v", finalization), func(t *testing.T) {
			calls := 0
			config := ControllerConfig{
				RequestBudget: NewRequestBudget(1),
				BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
					return model.ChatRequest{Model: "test-model"}, nil
				},
				CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
					calls++
					return textResponse("shared partial draft", model.Usage{TotalTokens: 1}), io.ErrUnexpectedEOF
				}),
				OnModelRetry: func(string) { t.Error("retry announced after shared budget exhausted") },
			}
			controller, err := NewController(config)
			if err != nil {
				t.Fatal(err)
			}
			var result *Result
			if finalization {
				controller.cfg.FinalizeOnStop = true
				result, err = controller.finalizeStoppedTurn(t.Context(), &Result{CompletionStatus: CompletionIncomplete, Termination: Termination{Kind: "round_limit"}}, 1)
			} else {
				result, err = controller.Run(t.Context())
			}
			if err == nil || !errors.Is(err, io.ErrUnexpectedEOF) || !result.Partial || result.Content != "shared partial draft" || calls != 1 || sleeps != 0 {
				t.Fatalf("shared budget partial lost evidence: result=%+v error=%v calls=%d sleeps=%d", result, err, calls, sleeps)
			}
		})
	}
}

func TestController_SingleSharedPool429DoesNotRetryOrSleep(t *testing.T) {
	orig := transportRetrySleep
	t.Cleanup(func() { transportRetrySleep = orig })
	for _, scenario := range []struct {
		name         string
		finalization bool
	}{
		{"normal", false},
		{"final", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			sleeps := 0
			transportRetrySleep = func(ctx context.Context, attempt int, err error) error { sleeps++; return nil }
			wantErr := &model.APIError{StatusCode: 429, LimitSource: model.SharedPoolLimitSource}
			calls := 0
			config := ControllerConfig{
				RequestBudget: NewRequestBudget(1),
				BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
					return model.ChatRequest{Model: "test-model"}, nil
				},
				CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
					calls++
					return nil, wantErr
				}),
				OnModelRetry: func(string) { t.Error("retry announced for single shared-pool 429") },
			}
			controller, err := NewController(config)
			if err != nil {
				t.Fatal(err)
			}
			var result *Result
			if scenario.finalization {
				controller.cfg.FinalizeOnStop = true
				result, err = controller.finalizeStoppedTurn(t.Context(), &Result{CompletionStatus: CompletionIncomplete, Termination: Termination{Kind: "round_limit"}}, 1)
			} else {
				result, err = controller.Run(t.Context())
			}
			if err == nil || !errors.Is(err, wantErr) {
				t.Fatalf("shared-pool 429 cause lost: result=%+v error=%v want cause %v", result, err, wantErr)
			}
			if calls != 1 || sleeps != 0 {
				t.Fatalf("single shared-pool 429 retried or slept: result=%+v error=%v calls=%d sleeps=%d", result, err, calls, sleeps)
			}
		})
	}
}

func TestTransientPartialResponseError_Classification(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"stream EOF", io.ErrUnexpectedEOF, true},
		{"wrapped EOF", fmt.Errorf("read stream: %w", io.EOF), true},
		{"request timeout", context.DeadlineExceeded, true},
		{"cancellation", context.Canceled, false},
		{"unauthorized", &model.APIError{StatusCode: 401}, false},
		{"transient upstream", &model.APIError{StatusCode: 503, Retryable: true}, true},
		{"response cap", model.ErrProviderStreamTooLarge, false},
		{"unknown permanent error", errors.New("invalid provider data"), false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if got := transientPartialResponseError(scenario.err); got != scenario.retry {
				t.Fatalf("retry=%v want %v", got, scenario.retry)
			}
		})
	}
}
