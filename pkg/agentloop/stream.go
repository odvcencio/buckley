package agentloop

import (
	"context"
	"fmt"
	"strings"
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

// StreamSinkFunc adapts a function to StreamSink.
type StreamSinkFunc func(delta StreamDelta)

// OnDelta implements StreamSink.
func (f StreamSinkFunc) OnDelta(delta StreamDelta) { f(delta) }

// StreamingModelCaller is an additive extension to ModelCaller for model
// adapters that stream chunks into a StreamSink while assembling the complete
// ChatResponse for Controller's durability, cost, and loop-guard pipelines.
type StreamingModelCaller interface {
	ModelCaller
	CallStream(ctx context.Context, call ModelDispatchCall, sink StreamSink) (*model.ChatResponse, error)
}

// StreamingModelCallerFunc adapts a streaming function while retaining
// ModelCaller compatibility for non-streaming callers.
type StreamingModelCallerFunc func(ctx context.Context, call ModelDispatchCall, sink StreamSink) (*model.ChatResponse, error)

// Call implements ModelCaller without a stream sink.
func (f StreamingModelCallerFunc) Call(ctx context.Context, req model.ChatRequest, useContinuation bool) (*model.ChatResponse, error) {
	return f(ctx, ModelDispatchCall{Request: req, UseContinuation: useContinuation}, nil)
}

// CallStream implements StreamingModelCaller.
func (f StreamingModelCallerFunc) CallStream(ctx context.Context, call ModelDispatchCall, sink StreamSink) (*model.ChatResponse, error) {
	return f(ctx, call, sink)
}

// StreamStarter opens a provider stream for a single request, matching
// (*model.Manager).ChatCompletionStream.
type StreamStarter func(ctx context.Context, req model.ChatRequest) (<-chan model.StreamChunk, <-chan error)

// NewStreamingModelCaller wraps a StreamStarter so callers can stream directly
// through Controller without re-implementing stream accumulation or outer loops.
func NewStreamingModelCaller(start StreamStarter) StreamingModelCaller {
	return StreamingModelCallerFunc(func(ctx context.Context, call ModelDispatchCall, sink StreamSink) (*model.ChatResponse, error) {
		if start == nil {
			return nil, fmt.Errorf("agentloop: stream starter is required")
		}
		chunks, errs := start(ctx, call.Request)
		return ConsumeModelStream(ctx, call, chunks, errs, sink)
	})
}

// ConsumeModelStream drains a StreamChunk channel, forwards content, reasoning,
// and tool-call deltas to sink (when non-nil), and returns the assembled
// ChatResponse. If the stream fails after delivering usable material or usage,
// ConsumeModelStream returns the partial ChatResponse alongside the error so
// Controller can preserve partial output and account for billable fragments.
func ConsumeModelStream(ctx context.Context, call ModelDispatchCall, chunks <-chan model.StreamChunk, errs <-chan error, sink StreamSink) (*model.ChatResponse, error) {
	acc := model.AcquireStreamAccumulator()
	defer model.ReleaseStreamAccumulator(acc)

	var (
		responseID    string
		responseModel string
		finishReason  string
		streamErr     error
		hasMaterial   bool
	)

	handleChunk := func(chunk model.StreamChunk) {
		if chunk.ID != "" {
			responseID = chunk.ID
		}
		if chunk.Model != "" {
			responseModel = chunk.Model
		}
		if chunk.Error != nil && streamErr == nil {
			msg := strings.TrimSpace(chunk.Error.Message)
			if msg == "" {
				msg = "stream error"
			}
			streamErr = fmt.Errorf("stream error: %s", msg)
		}
		acc.Add(chunk)
		if chunk.Usage != nil {
			hasMaterial = true
		}
		if len(chunk.Choices) > 0 {
			choice := chunk.Choices[0]
			if choice.FinishReason != nil && strings.TrimSpace(*choice.FinishReason) != "" {
				finishReason = strings.TrimSpace(*choice.FinishReason)
			}
			delta := choice.Delta
			if delta.Content != "" || delta.Reasoning != "" || len(delta.ToolCalls) > 0 {
				hasMaterial = true
				if sink != nil {
					sink.OnDelta(StreamDelta{
						Round:     call.Round,
						StepKind:  call.Kind,
						Content:   delta.Content,
						Reasoning: delta.Reasoning,
						ToolCalls: cloneToolCallDeltas(delta.ToolCalls),
					})
				}
			}
		}
	}

	drainBuffered := func() {
		if chunks == nil {
			return
		}
		for n := len(chunks); n > 0; n-- {
			select {
			case chunk, ok := <-chunks:
				if !ok {
					return
				}
				handleChunk(chunk)
			default:
				return
			}
		}
	}

	for chunks != nil || errs != nil {
		select {
		case <-ctx.Done():
			if streamErr == nil {
				streamErr = ctx.Err()
			}
			drainBuffered()
			chunks = nil
			errs = nil
		case chunk, ok := <-chunks:
			if !ok {
				chunks = nil
				continue
			}
			handleChunk(chunk)
			if streamErr != nil {
				drainBuffered()
				chunks = nil
				errs = nil
			}
		case err, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			if err != nil {
				if streamErr == nil {
					streamErr = err
				}
				drainBuffered()
				chunks = nil
				errs = nil
			}
		}
	}

	msg := acc.FinalizeWithTokenParsing()
	if strings.TrimSpace(msg.Role) == "" {
		msg.Role = "assistant"
	}
	if len(msg.ToolCalls) > 0 || len(msg.ReasoningDetails) > 0 {
		hasMaterial = true
	}

	resp := &model.ChatResponse{
		ID:                responseID,
		Model:             responseModel,
		ExecutionIdentity: acc.ExecutionIdentity(),
	}
	if usage := acc.Usage(); usage != nil {
		resp.Usage = *usage
		resp.UsagePresent = true
	}
	if hasMaterial || finishReason != "" || streamErr == nil {
		resp.Choices = []model.Choice{{
			Index:        0,
			Message:      msg,
			FinishReason: finishReason,
		}}
	}

	if streamErr != nil {
		if hasMaterial {
			return resp, streamErr
		}
		return nil, streamErr
	}
	return resp, nil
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

func cloneToolCallDeltas(deltas []model.ToolCallDelta) []model.ToolCallDelta {
	if len(deltas) == 0 {
		return nil
	}
	out := make([]model.ToolCallDelta, len(deltas))
	for i, d := range deltas {
		out[i] = d
		if d.Function != nil {
			fnCopy := *d.Function
			out[i].Function = &fnCopy
		}
	}
	return out
}
