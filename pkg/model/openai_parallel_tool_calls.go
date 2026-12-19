package model

import (
	"encoding/json"
	"strconv"
	"strings"
)

func expandOpenAIParallelToolCalls(calls []ToolCall) []ToolCall {
	if len(calls) == 0 {
		return calls
	}

	expanded := make([]ToolCall, 0, len(calls))
	for _, call := range calls {
		if call.Function.Name != "parallel" && call.Function.Name != "multi_tool_use.parallel" {
			expanded = append(expanded, call)
			continue
		}

		var wrapper struct {
			ToolUses []struct {
				RecipientName string                     `json:"recipient_name"`
				Parameters    map[string]json.RawMessage `json:"parameters"`
			} `json:"tool_uses"`
		}
		if err := json.Unmarshal([]byte(call.Function.Arguments), &wrapper); err != nil || len(wrapper.ToolUses) == 0 {
			expanded = append(expanded, call)
			continue
		}

		toolCalls := make([]ToolCall, 0, len(wrapper.ToolUses))
		for index, toolUse := range wrapper.ToolUses {
			name := strings.TrimPrefix(toolUse.RecipientName, "functions.")
			if strings.TrimSpace(name) == "" || toolUse.Parameters == nil {
				toolCalls = nil
				break
			}

			arguments, err := json.Marshal(toolUse.Parameters)
			if err != nil {
				toolCalls = nil
				break
			}
			toolCalls = append(toolCalls, ToolCall{
				ID:   call.ID + "_" + strconv.Itoa(index),
				Type: "function",
				Function: FunctionCall{
					Name:      name,
					Arguments: string(arguments),
				},
			})
		}
		if len(toolCalls) == 0 {
			expanded = append(expanded, call)
			continue
		}
		expanded = append(expanded, toolCalls...)
	}
	return expanded
}
