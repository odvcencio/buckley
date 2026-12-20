package runledger

import (
	"testing"
	"time"
)

func TestBuildRunNode_AllowsSharedChildInDiamondWithoutFalseCycle(t *testing.T) {
	now := time.Now().UTC()
	root := AgentRun{RunID: "root", StartedAt: now}
	a := AgentRun{RunID: "a", ParentRunID: "root", StartedAt: now.Add(time.Second)}
	b := AgentRun{RunID: "b", ParentRunID: "root", StartedAt: now.Add(2 * time.Second)}
	shared := AgentRun{RunID: "shared", StartedAt: now.Add(3 * time.Second)}

	byParent := map[string][]AgentRun{
		"root": {a, b},
		"a":    {shared},
		"b":    {shared},
	}
	node, err := buildRunNode(root, byParent, map[string][]Event{}, make(map[string]bool))
	if err != nil {
		t.Fatalf("expected acyclic diamond to succeed, got %v", err)
	}
	if len(node.Children) != 2 || len(node.Children[0].Children) != 1 || len(node.Children[1].Children) != 1 {
		t.Fatalf("unexpected tree shape: %+v", node)
	}
}
