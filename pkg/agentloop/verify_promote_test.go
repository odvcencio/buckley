package agentloop

import (
	"context"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestController_VerifyPromoteToolCallLimit(t *testing.T) {
	for _, tc := range []struct {
		name            string
		promote         bool
		verificationPass bool
		wantConclusive  bool
	}{
		{name: "verified stop promotes", promote: true, verificationPass: true, wantConclusive: true},
		{name: "failed verification stays stopped", promote: true, verificationPass: false},
		{name: "legacy stop stays guarded", promote: false, verificationPass: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl, err := NewController(ControllerConfig{
				Governor: New(Config{MaxRounds: 4, MaxToolCalls: 1}),
				CompletionContract: &CompletionContract{
					RequirePostChangeVerification: true,
					PromoteVerifiedStop:           tc.promote,
					AutoVerificationCall: &model.ToolCall{
						ID:   "auto-verify",
						Type: "function",
						Function: model.FunctionCall{
							Name:      "run_tests",
							Arguments: `{}`,
						},
					},
				},
				BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
					return testToolRequest(model.ChatRequest{Model: "test-model"}, "edit_file", "run_tests"), nil
				},
				CallModel: ModelCallerFunc(func(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
					return toolCallResponse("edit-call", "edit_file", `{}`, model.Usage{}), nil
				}),
				DispatchTools: ToolDispatcherFunc(func(_ context.Context, calls []model.ToolCall) ([]ToolOutcome, error) {
					if len(calls) != 1 {
						return nil, nil
					}
					switch calls[0].Function.Name {
					case "edit_file":
						return []ToolOutcome{{Content: "changed", Success: true, EffectClass: "modifying", StateObserved: true, StateChanged: true}}, nil
					case "run_tests":
						return []ToolOutcome{{Content: "verification result", Success: true, EffectClass: "readonly", VerificationObserved: true, VerificationPassed: tc.verificationPass}}, nil
					default:
						t.Fatalf("unexpected tool call %q", calls[0].Function.Name)
						return nil, nil
					}
				}),
			})
			if err != nil {
				t.Fatalf("NewController: %v", err)
			}

			result, err := ctrl.Run(context.Background())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if tc.wantConclusive {
				if result.CompletionStatus != CompletionConclusive || result.FinishReason != FinishReasonStop {
					t.Fatalf("promoted result status=%q finish=%q", result.CompletionStatus, result.FinishReason)
				}
				if result.GuardDecision != (Decision{}) || result.Termination != (Termination{}) {
					t.Fatalf("promoted result retained stop metadata: decision=%+v termination=%+v", result.GuardDecision, result.Termination)
				}
				if strings.TrimSpace(result.Content) == "" {
					t.Fatal("promoted result has no summary")
				}
				return
			}
			if result.FinishReason != FinishReasonLoopGuard || result.GuardDecision.Kind != "tool_call_limit" || result.Termination.Kind != "tool_call_limit" {
				t.Fatalf("result did not retain tool-call-limit stop: %+v", result)
			}
			if result.CompletionStatus != CompletionIncomplete {
				t.Fatalf("completion status=%q, want incomplete", result.CompletionStatus)
			}
		})
	}
}
