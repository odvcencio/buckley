package agentloop

import (
	"context"
	"errors"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestController_StreamSinkReceivesDeltasAcrossToolLoop(t *testing.T) {
	stopReason := "stop"
	toolReason := "tool_calls"

	roundIdx := 0
	caller := NewStreamingModelCaller(func(ctx context.Context, req model.ChatRequest) (<-chan model.StreamChunk, <-chan error) {
		roundIdx++
		chunks := make(chan model.StreamChunk, 8)
		errs := make(chan error, 1)
		switch roundIdx {
		case 1:
			chunks <- model.StreamChunk{
				ID:    "resp-1",
				Model: "test-model",
				Choices: []model.StreamChoice{{
					Index: 0,
					Delta: model.MessageDelta{
						Role:      "assistant",
						Reasoning: "checking file",
					},
				}},
			}
			chunks <- model.StreamChunk{
				ID:    "resp-1",
				Model: "test-model",
				Choices: []model.StreamChoice{{
					Index: 0,
					Delta: model.MessageDelta{
						ToolCalls: []model.ToolCallDelta{{
							Index: 0,
							ID:    "call-1",
							Type:  "function",
							Function: &model.FunctionCallDelta{
								Name:      "read_file",
								Arguments: `{"path":"a.go"}`,
							},
						}},
					},
					FinishReason: &toolReason,
				}},
				Usage: &model.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
			}
		default:
			chunks <- model.StreamChunk{
				ID:    "resp-2",
				Model: "test-model",
				Choices: []model.StreamChoice{{
					Index: 0,
					Delta: model.MessageDelta{
						Role:    "assistant",
						Content: "Hello, ",
					},
				}},
			}
			chunks <- model.StreamChunk{
				ID:    "resp-2",
				Model: "test-model",
				Choices: []model.StreamChoice{{
					Index: 0,
					Delta: model.MessageDelta{
						Content: "world!",
					},
					FinishReason: &stopReason,
				}},
				Usage: &model.Usage{PromptTokens: 20, CompletionTokens: 6, TotalTokens: 26},
			}
		}
		close(chunks)
		close(errs)
		return chunks, errs
	})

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
		StreamSink: StreamSinkFunc(func(delta StreamDelta) {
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

func TestConsumeModelStream_PreservesPartialResponseOnMidStreamError(t *testing.T) {
	chunks := make(chan model.StreamChunk, 2)
	errs := make(chan error, 1)
	chunks <- model.StreamChunk{
		ID:    "resp-partial",
		Model: "test-model",
		Choices: []model.StreamChoice{{
			Index: 0,
			Delta: model.MessageDelta{Role: "assistant", Content: "partial output"},
		}},
	}
	close(chunks)
	errs <- errors.New("connection reset")
	close(errs)

	var seen strings.Builder
	resp, err := ConsumeModelStream(context.Background(), ModelDispatchCall{Round: 1, Kind: "model"}, chunks, errs, StreamSinkFunc(func(d StreamDelta) {
		seen.WriteString(d.Content)
	}))
	if err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("err = %v, want connection reset", err)
	}
	if resp == nil || len(resp.Choices) != 1 || resp.Choices[0].Message.Content != "partial output" {
		t.Fatalf("partial response not preserved: %+v", resp)
	}
	if seen.String() != "partial output" {
		t.Fatalf("streamed text = %q, want partial output", seen.String())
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
		StreamSink: StreamSinkFunc(func(d StreamDelta) {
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
