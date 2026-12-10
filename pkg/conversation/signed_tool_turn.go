package conversation

import (
	"strings"

	"m31labs.dev/buckley/pkg/model"
)

// signedToolTurnStart finds the user turn that owns provider replay state.
// A tool result answers a call without closing the user turn.
func signedToolTurnStart(count int, inspect func(int) (role string, content any, calls []model.ToolCall, reasoning []model.ReasoningDetail)) int {
	signed := false
	for i := count - 1; i >= 0; i-- {
		role, content, calls, reasoning := inspect(i)
		if role == "user" && strings.TrimSpace(GetContentAsString(content)) != "" {
			if signed {
				return i
			}
			return count
		}
		if role != "assistant" || len(calls) == 0 {
			continue
		}
		for _, detail := range reasoning {
			if (detail.Signature != nil && *detail.Signature != "") ||
				(detail.Type == "reasoning.encrypted" && detail.Data != "") {
				signed = true
				break
			}
		}
	}
	if signed {
		return 0
	}
	return count
}
