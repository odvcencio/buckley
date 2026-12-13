package agentloop

import (
	"context"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

type streamSinkFunc func(delta StreamDelta)

func (f streamSinkFunc) OnDelta(delta StreamDelta) { f(delta) }

// fakeStreamingCaller emits scripted deltas directly to the sink, so
// TestController_StreamSinkReceivesDeltasAcrossToolLoop continues to cover
// Controller's live StreamingModelCaller dispatch without the removed
// production streaming helpers.
type fakeStreamingCaller struct {
	rounds int
}

func (f *fakeStreamingCaller) Call(ctx context.Context, req model.ChatRequest, useContinuation bool) (*model.ChatResponse, error) {
	return f.CallStream(ctx, ModelDispatchCall{Request: req, UseContinuation: useContinuation}, nil)
}

func (f *fakeStreamingCaller) CallStream(ctx context.Context, call ModelDispatchCall, sink StreamSink) (*model.ChatResponse, error) {
	f.rounds++
	switch f.rounds {
	case 1:
		if sink != nil {
			sink.OnDelta(StreamDelta{
				Round:     call.Round,
				StepKind:  call.Kind,
				Reasoning: "checking file",
			})
			sink.OnDelta(StreamDelta{
				Round:    call.Round,
				StepKind: call.Kind,
				ToolCalls: []model.ToolCallDelta{{
					Index: 0,
					ID:    "call-1",
					Type:  "function",
					Function: &model.FunctionCallDelta{
						Name:      "read_file",
						Arguments: `{"path":"a.go"}`,
					},
				}},
			})
		}
		resp := toolCallResponse("call-1", "read_file", `{"path":"a.go"}`, model.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15})
		resp.ID = "resp-1"
		resp.Model = "test-model"
		resp.UsagePresent = true
		resp.Choices[0].FinishReason = "tool_calls"
		return resp, nil
	default:
		if sink != nil {
			sink.OnDelta(StreamDelta{
				Round:    call.Round,
				StepKind: call.Kind,
				Content:  "Hello, ",
			})
			sink.OnDelta(StreamDelta{
				Round:    call.Round,
				StepKind: call.Kind,
				Content:  "world!",
			})
		}
		resp := textResponse("Hello, world!", model.Usage{PromptTokens: 20, CompletionTokens: 6, TotalTokens: 26})
		resp.ID = "resp-2"
		resp.Model = "test-model"
		resp.UsagePresent = true
		resp.Choices[0].FinishReason = "stop"
		return resp, nil
	}
}

func TestController_StreamSinkReceivesDeltasAcrossToolLoop(t *testing.T) {
	caller := &fakeStreamingCaller{}

	messages := []model.Message{{Role: "user", Content: "greet"}}
	var deltas []StreamDelta

	ctrl, err := NewController(ControllerConfig{
		BuildRequest: func(ctx context.Context, round int) (model.ChatRequest, error) {
			return model.ChatRequest{
				Model:    "test-model",
				Messages: append([]model.Message(nil), messages...),
				Tools: []map[string]any{{
					"type":     "function",
					"function": map[string]any{"name": "read_file"},
				}},
			}, nil
		},
		CallModel: caller,
		DispatchTools: ToolDispatcherFunc(func(ctx context.Context, calls []model.ToolCall) ([]ToolOutcome, error) {
			return []ToolOutcome{{Content: "package a", Success: true}}, nil
		}),
		History: HistorySinkFunc(func(msg model.Message) {
			messages = append(messages, msg)
		}),
		StreamSink: streamSinkFunc(func(delta StreamDelta) {
			deltas = append(deltas, delta)
		}),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	res, err := ctrl.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.CompletionStatus != CompletionConclusive {
		t.Fatalf("CompletionStatus = %q, want conclusive", res.CompletionStatus)
	}
	if res.Message.Content != "Hello, world!" {
		t.Fatalf("Message.Content = %q, want Hello, world!", res.Message.Content)
	}
	if len(deltas) != 4 {
		t.Fatalf("deltas = %d, want 4 (%+v)", len(deltas), deltas)
	}
	if deltas[0].Reasoning != "checking file" || deltas[0].Round != 1 {
		t.Fatalf("delta[0] = %+v", deltas[0])
	}
	if len(deltas[1].ToolCalls) != 1 || deltas[1].ToolCalls[0].Function.Name != "read_file" {
		t.Fatalf("delta[1] = %+v", deltas[1])
	}
	if deltas[2].Content+deltas[3].Content != "Hello, world!" || deltas[2].Round != 2 {
		t.Fatalf("content deltas = %+v, %+v", deltas[2], deltas[3])
	}
}

func TestController_StreamSinkNonStreamingFallback(t *testing.T) {
	var deltas []StreamDelta
	ctrl, err := NewController(ControllerConfig{
		BuildRequest: func(ctx context.Context, round int) (model.ChatRequest, error) {
			return model.ChatRequest{
				Model:    "test-model",
				Messages: []model.Message{{Role: "user", Content: "hi"}},
			}, nil
		},
		CallModel: ModelCallerFunc(func(ctx context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
			return &model.ChatResponse{
				ID:    "non-stream",
				Model: "test-model",
				Choices: []model.Choice{{
					Message:      model.Message{Role: "assistant", Content: "plain answer", Reasoning: "thought"},
					FinishReason: "stop",
				}},
			}, nil
		}),
		StreamSink: streamSinkFunc(func(d StreamDelta) {
			deltas = append(deltas, d)
		}),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	res, err := ctrl.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Message.Content != "plain answer" {
		t.Fatalf("Content = %q, want plain answer", res.Message.Content)
	}
	if len(deltas) != 1 || deltas[0].Content != "plain answer" || deltas[0].Reasoning != "thought" {
		t.Fatalf("unexpected fallback deltas: %+v", deltas)
	}
}
