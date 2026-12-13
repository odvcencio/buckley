package agentloop

import (
	"context"
	"sync/atomic"

	"m31labs.dev/buckley/pkg/model"
)

// StreamDelta carries one incremental update emitted while a model round is
// streaming content, reasoning, or tool-call fragments.
type StreamDelta struct {
	Round     int
	StepKind  string
	Content   string
	Reasoning string
	ToolCalls []model.ToolCallDelta
}

// StreamSink receives incremental streaming deltas during Controller.Run.
// Implementations must not block indefinitely; Controller delivers deltas on
// the model round's goroutine in provider arrival order.
type StreamSink interface {
	OnDelta(delta StreamDelta)
}

// StreamingModelCaller is an additive extension to ModelCaller for model
// adapters that stream chunks into a StreamSink while assembling the complete
// ChatResponse for Controller's durability, cost, and loop-guard pipelines.
type StreamingModelCaller interface {
	ModelCaller
	CallStream(ctx context.Context, call ModelDispatchCall, sink StreamSink) (*model.ChatResponse, error)
}

type trackingStreamSink struct {
	inner   StreamSink
	emitted atomic.Bool
}

func (s *trackingStreamSink) OnDelta(delta StreamDelta) {
	if s == nil || s.inner == nil {
		return
	}
	s.emitted.Store(true)
	s.inner.OnDelta(delta)
}

func emitCompletedStreamDelta(sink StreamSink, call ModelDispatchCall, resp *model.ChatResponse) {
	if sink == nil || resp == nil {
		return
	}
	choice := firstResponseChoice(resp)
	if choice == nil {
		return
	}
	content, _ := model.ExtractTextContent(choice.Message.Content)
	reasoning := choice.Message.Reasoning
	if content == "" && reasoning == "" {
		return
	}
	sink.OnDelta(StreamDelta{
		Round:     call.Round,
		StepKind:  call.Kind,
		Content:   content,
		Reasoning: reasoning,
	})
}
