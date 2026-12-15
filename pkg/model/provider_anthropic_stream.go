package model

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// streamMessages uses the native Messages event stream. The HTTP request lives
// for as long as the caller's context; a provider ping never ends a turn.
func (p *AnthropicProvider) streamMessages(ctx context.Context, req ChatRequest, out chan<- StreamChunk) error {
	ctx = withRequestRetryMode(ctx, req.RetryMode)
	wire, err := p.toAnthropicRequest(req, true)
	if err != nil {
		return err
	}
	open := func() (io.ReadCloser, error) {
		wire.bindThinking()
		return p.transport.DoStream(ctx, p.httpClient, http.MethodPost, p.baseURL+"/v1/messages", wire, func(r *http.Request) {
			p.setAuthHeaders(r)
			if wire.Thinking != nil && wire.Thinking.BlockBinding != nil {
				r.Header.Set("anthropic-beta", anthropicThinkingBindingBeta)
			}
		})
	}
	body, err := open()
	if isStaleThinkingError(err) {
		dropThinkingBlocks(wire.Messages)
		body, err = open()
	}
	if err != nil {
		return err
	}
	defer body.Close()

	stream := anthropicMessageStream{send: func(c StreamChunk) error {
		select {
		case out <- c:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	return stream.read(body)
}

type anthropicMessageStream struct {
	message   anthropicResponse
	block     *anthropicStreamingBlock
	toolCount int
	wroteText bool
	send      func(StreamChunk) error
}

type anthropicStreamingBlock struct {
	fields      map[string]json.RawMessage
	kind        string
	value       strings.Builder
	signature   strings.Builder
	citations   []json.RawMessage
	textStarted bool
}

type anthropicStreamEvent struct {
	Type    string          `json:"type"`
	Message json.RawMessage `json:"message"`
	Index   *int            `json:"index"`
	Block   json.RawMessage `json:"content_block"`
	Delta   struct {
		Type        string          `json:"type"`
		Text        string          `json:"text"`
		Thinking    string          `json:"thinking"`
		Signature   string          `json:"signature"`
		PartialJSON string          `json:"partial_json"`
		Citation    json.RawMessage `json:"citation"`
		StopReason  string          `json:"stop_reason"`
	} `json:"delta"`
	Usage json.RawMessage `json:"usage"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (s *anthropicMessageStream) read(body io.Reader) error {
	reader := bufio.NewReader(body)
	// Some Messages-compatible endpoints return an ordinary completed
	// message even when streaming was requested. Consume that same response.
	for {
		first, err := reader.Peek(1)
		if err != nil {
			if err == io.EOF {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if first[0] == '{' {
			if err := json.NewDecoder(reader).Decode(&s.message); err != nil {
				return err
			}
			if s.message.ID == "" || s.message.StopReason == "" {
				return fmt.Errorf("incomplete Anthropic JSON response")
			}
			resp, err := s.message.toChatResponse()
			if err != nil {
				return err
			}
			choice := resp.Choices[0]
			return s.emit(toStreamDelta(choice.Message), &resp.Usage, &choice.FinishReason)
		}
		if !strings.ContainsRune(" \t\r\n", rune(first[0])) {
			break
		}
		_, _ = reader.ReadByte()
	}
	scan := bufio.NewScanner(reader)
	const maxEventBytes = 1 << 20
	scan.Buffer(make([]byte, 64*1024), maxEventBytes)
	var data strings.Builder
	for scan.Scan() {
		line := strings.TrimSuffix(scan.Text(), "\r")
		if line == "" {
			if data.Len() == 0 {
				continue
			}
			var event anthropicStreamEvent
			if err := json.Unmarshal([]byte(data.String()), &event); err != nil {
				return fmt.Errorf("decode Anthropic stream event: %w", err)
			}
			data.Reset()
			if err := s.handle(event); err != nil {
				return err
			}
			if event.Type == "message_stop" {
				return nil
			}
			continue
		}
		if field, ok := strings.CutPrefix(line, "data:"); ok {
			if data.Len()+len(field)+1 > maxEventBytes {
				return fmt.Errorf("Anthropic SSE event exceeds %d bytes", maxEventBytes)
			}
			data.WriteString(strings.TrimPrefix(field, " "))
			data.WriteByte('\n')
		}
	}
	if err := scan.Err(); err != nil {
		return fmt.Errorf("read Anthropic stream: %w", err)
	}
	return io.ErrUnexpectedEOF
}

func (s *anthropicMessageStream) emit(delta MessageDelta, usage *Usage, finish *string) error {
	return s.send(StreamChunk{ID: s.message.ID, Model: "anthropic/" + s.message.Model,
		ExecutionIdentity: observedExecutionIdentity(s.message.ID, s.message.Model, nil),
		Choices:           []StreamChoice{{Delta: delta, FinishReason: finish}}, Usage: usage})
}

func (s *anthropicMessageStream) handle(e anthropicStreamEvent) error {
	if e.Index != nil && *e.Index != len(s.message.Content) {
		return fmt.Errorf("unexpected Anthropic content block index %d", *e.Index)
	}
	switch e.Type {
	case "error":
		err := &APIError{Type: e.Error.Type, Code: e.Error.Type, Message: e.Error.Message, Provider: "anthropic"}
		switch e.Error.Type {
		case "rate_limit_error":
			err.StatusCode = http.StatusTooManyRequests
			err.Retryable = true
		case "overloaded_error":
			err.StatusCode = 529
			err.Retryable = true
		}
		return err
	case "message_start":
		if s.message.ID != "" {
			return fmt.Errorf("duplicate Anthropic message_start")
		}
		if err := json.Unmarshal(e.Message, &s.message); err != nil {
			return err
		}
		if s.message.ID == "" || s.message.Model == "" {
			return fmt.Errorf("missing Anthropic message identity")
		}
		resp, err := s.message.toChatResponse()
		if err != nil {
			return err
		}
		return s.emit(MessageDelta{Role: "assistant"}, &resp.Usage, nil)
	case "content_block_start":
		if s.block != nil || s.message.ID == "" || e.Index == nil {
			return fmt.Errorf("unexpected Anthropic content_block_start")
		}
		var native anthropicContent
		if err := json.Unmarshal(e.Block, &native); err != nil {
			return err
		}
		b := &anthropicStreamingBlock{kind: native.Type}
		if err := json.Unmarshal(e.Block, &b.fields); err != nil {
			return err
		}
		s.block = b
		if b.kind == "text" {
			return s.text(native.Text)
		}
		if b.kind == "tool_use" {
			s.toolCount++
			return s.emit(MessageDelta{ToolCalls: []ToolCallDelta{{Index: s.toolCount - 1, ID: native.ID, Type: "function", Function: &FunctionCallDelta{Name: native.Name}}}}, nil, nil)
		}
	case "content_block_delta":
		if s.block == nil || e.Index == nil {
			return fmt.Errorf("Anthropic delta outside content block")
		}
		switch e.Delta.Type {
		case "text_delta":
			if s.block.kind != "text" {
				return fmt.Errorf("Anthropic text delta in %s block", s.block.kind)
			}
			return s.text(e.Delta.Text)
		case "thinking_delta":
			if s.block.kind != "thinking" {
				return fmt.Errorf("Anthropic thinking delta in %s block", s.block.kind)
			}
			s.block.value.WriteString(e.Delta.Thinking)
		case "signature_delta":
			if s.block.kind != "thinking" {
				return fmt.Errorf("Anthropic signature delta in %s block", s.block.kind)
			}
			s.block.signature.WriteString(e.Delta.Signature)
		case "input_json_delta":
			if s.block.kind != "tool_use" && s.block.kind != "server_tool_use" {
				return fmt.Errorf("Anthropic tool input in %s block", s.block.kind)
			}
			s.block.value.WriteString(e.Delta.PartialJSON)
		case "citations_delta":
			s.block.citations = append(s.block.citations, e.Delta.Citation)
		}
	case "content_block_stop":
		if s.block == nil || e.Index == nil {
			return fmt.Errorf("Anthropic stop outside content block")
		}
		return s.finishBlock()
	case "message_delta":
		if s.message.ID == "" || s.block != nil {
			return fmt.Errorf("unexpected Anthropic message_delta")
		}
		if e.Delta.StopReason != "" {
			s.message.StopReason = e.Delta.StopReason
		}
		if len(e.Usage) > 0 {
			return json.Unmarshal(e.Usage, &s.message.Usage)
		}
	case "message_stop":
		if s.message.ID == "" || s.block != nil || s.message.StopReason == "" {
			return fmt.Errorf("incomplete Anthropic message_stop: %w", io.ErrUnexpectedEOF)
		}
		resp, err := s.message.toChatResponse()
		if err != nil {
			return err
		}
		choice := resp.Choices[0]
		// Public text and tools have already been delivered. Native signed
		// blocks are retained exactly once for the next request.
		return s.emit(MessageDelta{ReasoningDetails: choice.Message.ReasoningDetails}, &resp.Usage, &choice.FinishReason)
	case "ping":
		if s.message.ID != "" {
			return s.send(StreamChunk{ID: s.message.ID, Model: "anthropic/" + s.message.Model})
		}
	}
	return nil
}

func (s *anthropicMessageStream) text(value string) error {
	if value == "" {
		return nil
	}
	s.block.value.WriteString(value)
	if s.wroteText && !s.block.textStarted {
		value = "\n" + value
	}
	s.block.textStarted = true
	s.wroteText = true
	return s.emit(MessageDelta{Content: value}, nil, nil)
}

func (s *anthropicMessageStream) finishBlock() error {
	b := s.block
	s.block = nil
	if b.value.Len() > 0 {
		switch b.kind {
		case "text":
			b.fields["text"], _ = json.Marshal(b.value.String())
		case "thinking":
			var initial string
			if v := b.fields["thinking"]; len(v) > 0 {
				if err := json.Unmarshal(v, &initial); err != nil {
					return err
				}
			}
			b.fields["thinking"], _ = json.Marshal(initial + b.value.String())
		case "tool_use", "server_tool_use":
			b.fields["input"] = json.RawMessage(b.value.String())
		}
	}
	if b.signature.Len() > 0 {
		b.fields["signature"], _ = json.Marshal(b.signature.String())
	}
	if len(b.citations) > 0 {
		var initial []json.RawMessage
		if v := b.fields["citations"]; len(v) > 0 {
			if err := json.Unmarshal(v, &initial); err != nil {
				return err
			}
		}
		citations, err := json.Marshal(append(initial, b.citations...))
		if err != nil {
			return err
		}
		b.fields["citations"] = citations
	}
	data, err := json.Marshal(b.fields)
	if err != nil {
		return fmt.Errorf("invalid Anthropic %s block: %w", b.kind, err)
	}
	var native anthropicContent
	if err := json.Unmarshal(data, &native); err != nil {
		return err
	}
	s.message.Content = append(s.message.Content, native)
	if b.kind == "tool_use" {
		args := b.fields["input"]
		if len(args) == 0 {
			return fmt.Errorf("missing Anthropic tool input")
		}
		return s.emit(MessageDelta{ToolCalls: []ToolCallDelta{{Index: s.toolCount - 1, Function: &FunctionCallDelta{Arguments: string(args)}}}}, nil, nil)
	}
	return nil
}
