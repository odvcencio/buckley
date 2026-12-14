package model

import (
	"fmt"
	"strings"
	"testing"
)

func TestStreamAccumulator_LargeToolCallAndReset(t *testing.T) {
	acc := NewStreamAccumulator()
	for i := 0; i < 2000; i++ {
		frag := fmt.Sprintf("chunk_%d,", i)
		if i == 0 {
			acc.Add(StreamChunk{Choices: []StreamChoice{{Delta: MessageDelta{
				Role: "assistant",
				ToolCalls: []ToolCallDelta{{
					Index:    0,
					ID:       "call_large_0",
					Type:     "function",
					Function: &FunctionCallDelta{Name: "write_file", Arguments: `{"items":[` + frag},
				}},
			}}}})
			continue
		}
		acc.Add(StreamChunk{Choices: []StreamChoice{{Delta: MessageDelta{
			ToolCalls: []ToolCallDelta{{
				Index:    0,
				Function: &FunctionCallDelta{Arguments: frag},
			}},
		}}}})
	}
	acc.Add(StreamChunk{Choices: []StreamChoice{{Delta: MessageDelta{
		ToolCalls: []ToolCallDelta{{
			Index:    0,
			Function: &FunctionCallDelta{Arguments: `"end"]}`},
		}},
	}}}})

	calls := acc.ToolCalls()
	if len(calls) != 1 || calls[0].ID != "call_large_0" || calls[0].Function.Name != "write_file" {
		t.Fatalf("ToolCalls() = %+v", calls)
	}
	if !strings.HasPrefix(calls[0].Function.Arguments, `{"items":[chunk_0,`) || !strings.HasSuffix(calls[0].Function.Arguments, `"end"]}`) {
		t.Fatalf("unexpected materialized arguments prefix/suffix: %q", calls[0].Function.Arguments)
	}
	msg := acc.Message()
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Function.Arguments != calls[0].Function.Arguments {
		t.Fatalf("Message().ToolCalls mismatch")
	}
	finalized := acc.FinalizeWithTokenParsing()
	if len(finalized.ToolCalls) != 1 || finalized.ToolCalls[0].Function.Arguments != calls[0].Function.Arguments {
		t.Fatalf("FinalizeWithTokenParsing().ToolCalls mismatch")
	}

	acc.Reset()
	acc.Add(StreamChunk{Choices: []StreamChoice{{Delta: MessageDelta{
		ToolCalls: []ToolCallDelta{{
			Index:    0,
			ID:       "call_after_reset",
			Function: &FunctionCallDelta{Name: "read_file", Arguments: `{"path":"a.go"}`},
		}},
	}}}})
	after := acc.ToolCalls()
	if len(after) != 1 || after[0].ID != "call_after_reset" || after[0].Function.Arguments != `{"path":"a.go"}` {
		t.Fatalf("post-reset ToolCalls() = %+v", after)
	}
}

func TestNormalizeReasoningText_StructuralEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "bullets and bold heading",
			raw:  "**\n Title\n**\n\n- \n first\n- \n second\n.\n\nNext\n.\n more\n text\n here\n.",
			want: "** Title**\n-  first\n-  second.\n\nNext. more text here.",
		},
		{
			name: "decimals stay attached",
			raw:  "val\n 1\n.\n2\n a\n b\n c\n d\n e\n f\n g\n.",
			want: "val 1.2 a b c d e f g.",
		},
		{
			name: "numbered list after colon",
			raw:  "Steps\n\n\n:\n\n1\n\n.\n\n do\n\n\n it\n\n\n now\n\n\n please\n\n\n here\n\n\n.",
			want: "Steps:\n\n1. do it now please here.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeReasoningText(tc.raw); got != tc.want {
				t.Fatalf("NormalizeReasoningText() = %q, want %q", got, tc.want)
			}
		})
	}
}

func BenchmarkStreamAccumulator_LargeToolCall(b *testing.B) {
	chunks := make([]StreamChunk, 512)
	chunks[0] = StreamChunk{Choices: []StreamChoice{{Delta: MessageDelta{
		Role: "assistant",
		ToolCalls: []ToolCallDelta{{
			Index:    0,
			ID:       "call_bench",
			Type:     "function",
			Function: &FunctionCallDelta{Name: "write_file", Arguments: `{"body":"`},
		}},
	}}}}
	for i := 1; i < len(chunks); i++ {
		chunks[i] = StreamChunk{Choices: []StreamChoice{{Delta: MessageDelta{
			ToolCalls: []ToolCallDelta{{
				Index:    0,
				Function: &FunctionCallDelta{Arguments: "line of code appended during streaming\\n"},
			}},
		}}}}
	}
	acc := NewStreamAccumulator()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		acc.Reset()
		for _, ch := range chunks {
			acc.Add(ch)
		}
		_ = acc.Message()
	}
}

func BenchmarkNormalizeReasoningText_SplitTokens(b *testing.B) {
	var sb strings.Builder
	for i := 0; i < 400; i++ {
		sb.WriteString("tok\n ")
	}
	raw := sb.String()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = NormalizeReasoningText(raw)
	}
}
