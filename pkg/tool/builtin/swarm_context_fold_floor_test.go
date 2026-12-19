package builtin

import (
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
)

func newFoldFloorTestConversation(history string) (*conversation.Conversation, int) {
	conv := conversation.New("fold-floor")
	conv.AddSystemMessage("system")
	conv.AddUserMessage("task")
	basePrefixLen := len(conv.Messages)
	conv.AddToolCallMessage([]model.ToolCall{{
		ID: "read-1",
		Function: model.FunctionCall{
			Name:      "read_file",
			Arguments: `{"path":"example.go"}`,
		},
	}})
	conv.AddToolResponseMessage("read-1", "read_file", history)
	return conv, basePrefixLen
}

func TestFoldFloorSkipsSmallHistoryWithDiagnostic(t *testing.T) {
	conv, basePrefixLen := newFoldFloorTestConversation("small result")
	folder := &diffCheckpointFolder{foldEveryToolCalls: 2}
	folder.RecordToolOutcome("run_verification", agentloop.ToolOutcome{
		VerificationObserved: true,
		VerificationPassed:   false,
		Content:              "FAIL TestExample",
	})
	folder.RecordToolOutcome("read_file", agentloop.ToolOutcome{Success: true})

	if folded := folder.MaybeFold(conv, nil, basePrefixLen); folded {
		t.Fatal("expected small history to remain unfolded despite a failure diagnostic")
	}
}

func TestFoldFloorFoldsHistoryPastFloor(t *testing.T) {
	conv, basePrefixLen := newFoldFloorTestConversation(strings.Repeat("x", 300*1024))
	folder := &diffCheckpointFolder{foldEveryToolCalls: 2}
	folder.RecordToolOutcome("run_verification", agentloop.ToolOutcome{
		VerificationObserved: true,
		VerificationPassed:   false,
		Content:              "FAIL TestExample",
	})
	folder.RecordToolOutcome("read_file", agentloop.ToolOutcome{Success: true})

	if folded := folder.MaybeFold(conv, nil, basePrefixLen); !folded {
		t.Fatal("expected history past the floor to fold after the tool threshold")
	}
}

func TestFoldFloorForceFoldStillFoldsSmallHistory(t *testing.T) {
	conv, basePrefixLen := newFoldFloorTestConversation("small result")
	folder := &diffCheckpointFolder{foldEveryToolCalls: 2}
	folder.RecordToolOutcome("run_verification", agentloop.ToolOutcome{
		VerificationObserved: true,
		VerificationPassed:   false,
		Content:              "FAIL TestExample",
	})

	if folded := folder.ForceFold(conv, nil, basePrefixLen, "forced checkpoint"); !folded {
		t.Fatal("expected ForceFold to fold small history")
	}
}
