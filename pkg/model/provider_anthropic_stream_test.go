package model

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAnthropicStream_DeliversTextBeforeTerminalEvent(t *testing.T) {
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Stream       bool
			OutputConfig struct {
				Effort string `json:"effort"`
			} `json:"output_config"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !request.Stream || request.OutputConfig.Effort != "max" || r.Header.Get("Accept") != "text/event-stream" {
			http.Error(w, "expected native streaming request at max effort", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(data string) { fmt.Fprintf(w, "data: %s\n\n", data); w.(http.Flusher).Flush() }
		send(`{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":25,"output_tokens":1}}}`)
		send(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","future":true}}`)
		send(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"signed"}}`)
		send(`{"type":"content_block_stop","index":0}`)
		send(`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
		send(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"First line."}}`)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		send(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":" Last line."}}`)
		send(`{"type":"content_block_stop","index":1}`)
		send(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":12}}`)
		send(`{"type":"message_stop"}`)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := NewAnthropicProvider("test", server.URL, false)
	req := ChatRequest{Model: "anthropic/claude-opus-5-5", Reasoning: &ReasoningConfig{Effort: "max"}, Messages: []Message{{Role: "user", Content: "a pitch"}}}
	chunks, errs := p.ChatCompletionStream(ctx, req)
	acc := NewStreamAccumulator()
	finish := ""
	for c := range chunks {
		acc.Add(c)
		for _, choice := range c.Choices {
			if choice.Delta.Content == "First line." {
				close(release)
			}
			if choice.FinishReason != nil {
				finish = *choice.FinishReason
			}
		}
	}
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if acc.Content() != "First line. Last line." || finish != "end_turn" || acc.Usage() == nil || acc.Usage().TotalTokens != 37 {
		t.Fatalf("content=%q finish=%q usage=%+v", acc.Content(), finish, acc.Usage())
	}
	blocks, err := anthropicMessageContent(acc.Message())
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(blocks)
	if len(blocks) != 2 || !strings.Contains(string(data), `"signature":"signed"`) || !strings.Contains(string(data), `"future":true`) {
		t.Fatalf("signed content lost on replay: %s", data)
	}
}

func TestAnthropicStream_ToolArgumentsAndStops(t *testing.T) {
	lines := []string{
		`{"type":"message_start","message":{"id":"msg_tools","model":"claude-opus-5-5","usage":{"input_tokens":3,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Looking."}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tool_a","name":"lookup","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"page\":"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"2}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"tool_b","name":"list","input":{}}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":14}}`,
		`{"type":"message_stop"}`,
	}
	acc := NewStreamAccumulator()
	finish := ""
	stream := anthropicMessageStream{send: func(c StreamChunk) error {
		acc.Add(c)
		for _, choice := range c.Choices {
			if choice.FinishReason != nil {
				finish = *choice.FinishReason
			}
		}
		return nil
	}}
	if err := stream.read(strings.NewReader("data: " + strings.Join(lines, "\n\ndata: ") + "\n\n")); err != nil {
		t.Fatal(err)
	}
	calls := acc.ToolCalls()
	if finish != "tool_calls" || acc.Content() != "Looking." || len(calls) != 2 || calls[0].ID != "tool_a" || calls[0].Function.Name != "lookup" || calls[0].Function.Arguments != `{"page":2}` || calls[1].Function.Arguments != "{}" {
		t.Fatalf("finish=%q content=%q calls=%+v", finish, acc.Content(), calls)
	}
}

func TestAnthropicStream_InterruptedResponseKeepsPublicPrefix(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_x\",\"model\":\"claude-opus-5-5\"}}\n\n")
		io.WriteString(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		io.WriteString(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Saved prefix\"}}\n\n")
	}))
	defer server.Close()
	p := NewAnthropicProvider("test", server.URL, false)
	chunks, errs := p.ChatCompletionStream(context.Background(), ChatRequest{Model: "anthropic/claude-opus-5-5"})
	acc := NewStreamAccumulator()
	for c := range chunks {
		acc.Add(c)
		for _, x := range c.Choices {
			if x.FinishReason != nil {
				t.Fatal("broken stream marked complete")
			}
		}
	}
	if err := <-errs; err == nil || acc.Content() != "Saved prefix" {
		t.Fatalf("err=%v, draft=%q", err, acc.Content())
	}
}
