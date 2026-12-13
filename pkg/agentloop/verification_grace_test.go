package agentloop

import (
	"context"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestController_Run_GraceVerificationAtRequestLimit(t *testing.T) {
	tests := []struct {
		name         string
		contract     *CompletionContract
		callModel    func(t *testing.T, num int, req model.ChatRequest) *model.ChatResponse
		wantRequests int
	}{
		{
			name: "unverified_mutation_gets_grace_round",
			contract: &CompletionContract{
				TaskIntent:                    MutationIntent,
				RequireObservableChange:       true,
				RequirePostChangeVerification: true,
				AllowGraceVerification:        true,
			},
			callModel: func(t *testing.T, num int, req model.ChatRequest) *model.ChatResponse {
				switch num {
				case 1:
					return toolCallResponse("call1", "edit_file", `{}`, model.Usage{})
				case 2:
					if req.ToolChoice == "none" {
						t.Errorf("request 2: ToolChoice = %q, want verification tool offered", req.ToolChoice)
					}
					names := requestToolNames(req)
					if len(names) != 1 {
						t.Errorf("request 2: offered tools = %v, want only run_verification", names)
					}
					if _, ok := names["run_verification"]; !ok {
						t.Errorf("request 2: offered tools %v do not include run_verification", names)
					}
					if _, ok := names["edit_file"]; ok {
						t.Errorf("request 2: offered tools %v must not include edit_file", names)
					}
					return toolCallResponse("call2", "run_verification", `{"command":"go test ./pkg/agentloop"}`, model.Usage{})
				case 3:
					if req.ToolChoice != "none" {
						t.Errorf("request 3: ToolChoice = %q, want %q", req.ToolChoice, "none")
					}
					return textResponse("done", model.Usage{})
				default:
					t.Fatalf("unexpected model request %d", num)
					return nil
				}
			},
			wantRequests: 3,
		},
		{
			name: "read_only_does_not_get_grace_round",
			contract: &CompletionContract{
				TaskIntent:                    ReadOnlyIntent,
				RequirePostChangeVerification: true,
				AllowGraceVerification:        true,
			},
			callModel: func(t *testing.T, num int, req model.ChatRequest) *model.ChatResponse {
				switch num {
				case 1:
					return toolCallResponse("call1", "search_text", `{"query":"grace"}`, model.Usage{})
				case 2:
					if req.ToolChoice != "none" {
						t.Errorf("request 2: ToolChoice = %q, want %q", req.ToolChoice, "none")
					}
					return textResponse("done", model.Usage{})
				default:
					t.Fatalf("unexpected model request %d", num)
					return nil
				}
			},
			wantRequests: 2,
		},
		{
			name: "already_verified_mutation_does_not_get_grace_round",
			contract: &CompletionContract{
				TaskIntent:                    MutationIntent,
				RequireObservableChange:       true,
				RequirePostChangeVerification: true,
				AllowGraceVerification:        true,
			},
			callModel: func(t *testing.T, num int, req model.ChatRequest) *model.ChatResponse {
				switch num {
				case 1:
					resp := toolCallResponse("call1", "edit_file", `{}`, model.Usage{})
					verifyResp := toolCallResponse("call2", "run_verification", `{"command":"go test ./pkg/agentloop"}`, model.Usage{})
					resp.Choices[0].Message.ToolCalls = append(resp.Choices[0].Message.ToolCalls, verifyResp.Choices[0].Message.ToolCalls...)
					return resp
				case 2:
					if req.ToolChoice != "none" {
						t.Errorf("request 2: ToolChoice = %q, want %q", req.ToolChoice, "none")
					}
					return textResponse("done", model.Usage{})
				default:
					t.Fatalf("unexpected model request %d", num)
					return nil
				}
			},
			wantRequests: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requestNum := 0
			history := &recordingHistory{}
			cfg := ControllerConfig{
				Governor:           New(Config{ExactRepeatLimit: 100, OutcomeRepeatLimit: 100, MaxRounds: 50, MaxToolCalls: 50}),
				FinalizeOnStop:     true,
				MaxModelRequests:   2,
				CompletionContract: tc.contract,
				History:            history,
				BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
					return testToolRequest(model.ChatRequest{
						Model:    "test-model",
						Messages: append([]model.Message(nil), history.messages...),
					}, "edit_file", "run_verification", "search_text"), nil
				},
				CallModel: ModelCallerFunc(func(_ context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
					requestNum++
					return tc.callModel(t, requestNum, req), nil
				}),
				DispatchTools: ToolDispatcherFunc(func(_ context.Context, calls []model.ToolCall) ([]ToolOutcome, error) {
					outcomes := make([]ToolOutcome, 0, len(calls))
					for _, call := range calls {
						switch call.Function.Name {
						case "edit_file":
							outcomes = append(outcomes, ToolOutcome{Content: "edited", Success: true, StateObserved: true, StateChanged: true})
						case "run_verification":
							outcomes = append(outcomes, ToolOutcome{Content: "verified", Success: true, VerificationObserved: true, VerificationPassed: true})
						case "search_text":
							outcomes = append(outcomes, ToolOutcome{Content: "found", Success: true})
						default:
							outcomes = append(outcomes, ToolOutcome{Content: "ok", Success: true})
						}
					}
					return outcomes, nil
				}),
			}

			ctrl, err := NewController(cfg)
			if err != nil {
				t.Fatal(err)
			}
			result, err := ctrl.Run(context.Background())
			if err != nil {
				t.Fatalf("Run() error = %v, want nil", err)
			}
			if result.CompletionStatus != CompletionConclusive {
				t.Errorf("CompletionStatus = %v, want %v", result.CompletionStatus, CompletionConclusive)
			}
			if result.ModelRequests != tc.wantRequests {
				t.Errorf("ModelRequests = %d, want %d", result.ModelRequests, tc.wantRequests)
			}
		})
	}
}

func TestController_Run_AutoVerificationBeforeFinalSynthesis(t *testing.T) {
	requestNum := 0
	var dispatched []string
	history := &recordingHistory{}
	cfg := ControllerConfig{
		Governor:         New(Config{ExactRepeatLimit: 100, OutcomeRepeatLimit: 100, MaxRounds: 50, MaxToolCalls: 50}),
		FinalizeOnStop:   true,
		MaxModelRequests: 2,
		CompletionContract: &CompletionContract{
			TaskIntent:                    MutationIntent,
			RequireObservableChange:       true,
			RequirePostChangeVerification: true,
			AutoVerificationCall: &model.ToolCall{
				Function: model.FunctionCall{Name: "run_verification", Arguments: `{"command":"go test ./..."}`},
			},
		},
		History: history,
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return testToolRequest(model.ChatRequest{
				Model:    "test-model",
				Messages: append([]model.Message(nil), history.messages...),
			}, "edit_file", "run_verification", "search_text"), nil
		},
		CallModel: ModelCallerFunc(func(_ context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
			requestNum++
			switch requestNum {
			case 1:
				return toolCallResponse("call1", "edit_file", `{}`, model.Usage{}), nil
			case 2:
				if req.ToolChoice != "none" {
					t.Errorf("request 2: ToolChoice = %q, want %q", req.ToolChoice, "none")
				}
				return textResponse("done", model.Usage{}), nil
			default:
				t.Fatalf("unexpected model request %d", requestNum)
				return nil, nil
			}
		}),
		DispatchTools: ToolDispatcherFunc(func(_ context.Context, calls []model.ToolCall) ([]ToolOutcome, error) {
			outcomes := make([]ToolOutcome, 0, len(calls))
			for _, call := range calls {
				dispatched = append(dispatched, call.Function.Name)
				switch call.Function.Name {
				case "edit_file":
					outcomes = append(outcomes, ToolOutcome{Content: "edited", Success: true, StateObserved: true, StateChanged: true})
				case "run_verification":
					outcomes = append(outcomes, ToolOutcome{Content: "verified", Success: true, VerificationObserved: true, VerificationPassed: true})
				default:
					outcomes = append(outcomes, ToolOutcome{Content: "ok", Success: true})
				}
			}
			return outcomes, nil
		}),
	}

	ctrl, err := NewController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ctrl.Run(context.Background())
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.CompletionStatus != CompletionConclusive {
		t.Errorf("CompletionStatus = %v, want %v", result.CompletionStatus, CompletionConclusive)
	}
	if result.ModelRequests != 2 {
		t.Errorf("ModelRequests = %d, want 2", result.ModelRequests)
	}
	if result.ToolCalls != 2 {
		t.Errorf("ToolCalls = %d, want 2", result.ToolCalls)
	}
	wantDispatched := []string{"edit_file", "run_verification"}
	if len(dispatched) != len(wantDispatched) {
		t.Fatalf("dispatched = %v, want %v", dispatched, wantDispatched)
	}
	for i := range wantDispatched {
		if dispatched[i] != wantDispatched[i] {
			t.Errorf("dispatched[%d] = %q, want %q (all dispatched: %v)", i, dispatched[i], wantDispatched[i], dispatched)
		}
	}
}
