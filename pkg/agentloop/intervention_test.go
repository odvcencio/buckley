package agentloop

import (
	"context"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/rules"
)

type guardedStreamCaller struct {
	calls  int
	repeat bool
}

func (f *guardedStreamCaller) Call(context.Context, model.ChatRequest, bool) (*model.ChatResponse, error) {
	panic("expected a streaming dispatch")
}
func (f *guardedStreamCaller) CallStream(_ context.Context, _ ModelDispatchCall, s StreamSink) (*model.ChatResponse, error) {
	f.calls++
	usage := model.Usage{TotalTokens: 4}
	if f.calls > 1 && !f.repeat {
		return textResponse("corrected", usage), nil
	}
	s.OnDelta(StreamDelta{ToolCalls: []model.ToolCallDelta{{Index: 0, Function: &model.FunctionCallDelta{Name: "edit_", Arguments: `{"old_`}}}})
	s.OnDelta(StreamDelta{ToolCalls: []model.ToolCallDelta{{Index: 0, Function: &model.FunctionCallDelta{Name: "file", Arguments: `string":"x"}`}}}})
	return toolCallResponse("call", "edit_file", `{"old_string":"x"}`, usage), nil
}

func TestController_InterventionStopsBeforeToolDispatch(t *testing.T) {
	engine, err := rules.NewEngine()
	if err != nil {
		t.Fatal(err)
	}
	for _, repeat := range []bool{false, true} {
		caller := &guardedStreamCaller{repeat: repeat}
		h := &recordingHistory{}
		ctrl, err := NewController(ControllerConfig{
			Intervention: &ToolIntervention{Rules: rules.NewEngineAdapter(engine)}, History: h, CallModel: caller,
			BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
				return testToolRequest(model.ChatRequest{Model: "test-model"}, "edit_file"), nil
			},
			DispatchTools: ToolDispatcherFunc(func(context.Context, []model.ToolCall) ([]ToolOutcome, error) {
				t.Fatal("tool dispatched")
				return nil, nil
			}),
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := ctrl.Run(context.Background())
		if repeat && err == nil || !repeat && err != nil || got == nil || got.ToolCalls != 0 || caller.calls != 2 || got.Usage.TotalTokens != 8 {
			t.Fatalf("repeat=%v got=%+v err=%v calls=%d", repeat, got, err, caller.calls)
		}
		if len(h.messages) == 0 || !strings.Contains(model.ExtractTextContentOrEmpty(h.messages[0].Content), "workspace-relative path") {
			t.Fatalf("missing guidance: %v", h.messages)
		}
	}
}

func TestController_AdvisorBoundedAndOnce(t *testing.T) {
	h := &recordingHistory{}
	count := 0
	c := &Controller{cfg: ControllerConfig{History: h, Advisor: func(ctx context.Context, failed []string) (string, error) {
		if _, ok := ctx.Deadline(); !ok || len(failed) != 1 || failed[0] != "read_file" {
			t.Fatalf("unexpected request %v", failed)
		}
		count++
		return strings.Repeat("a", 4000), nil
	}}}
	calls := []model.ToolCall{{Function: model.FunctionCall{Name: "read_file", Arguments: "omitted"}}}
	for i := range 5 {
		c.adviseAfterFailure(context.Background(), calls, []ToolOutcome{{Success: i == 1}})
		if i < 3 && count > 0 {
			t.Fatal("advised before two consecutive failures")
		}
	}
	if count != 1 || len(h.messages) != 1 || len(h.messages[0].Content.(string)) > 2200 {
		t.Fatalf("advice count=%d, messages=%d", count, len(h.messages))
	}
}
