package builtin

import (
	"testing"

	"github.com/odvcencio/graft/pkg/repo"
	"m31labs.dev/buckley/pkg/graft"
)

func TestGraftCoordTool_StatusAcrossGroups(t *testing.T) {
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	first, err := graft.BeginWorker(root, "first", "group", nil)
	if err != nil {
		t.Fatalf("BeginWorker first: %v", err)
	}
	defer first.Close()
	other, err := graft.BeginWorker(root, "second", "other-group", []string{"x.txt"})
	if err != nil {
		t.Fatalf("BeginWorker other: %v", err)
	}
	defer other.Close()

	tool := &GraftCoordTool{Worker: first}
	res, err := tool.Execute(map[string]any{"action": "status"})
	if err != nil {
		t.Fatalf("Execute status: %v", err)
	}
	if !res.Success {
		t.Fatalf("status result not successful: %+v", res)
	}
	workspace, ok := res.Data["workspace"].(string)
	if !ok || workspace == "" {
		t.Fatalf("status workspace = %v, want non-empty string", res.Data["workspace"])
	}
	agents, ok := res.Data["agents"].([]graft.AgentStatus)
	if !ok {
		t.Fatalf("status agents type %T, want []graft.AgentStatus", res.Data["agents"])
	}
	if len(agents) != 2 {
		t.Fatalf("status agents = %d, want 2: %+v", len(agents), agents)
	}
	claims, ok := res.Data["claims"].([]graft.ClaimStatus)
	if !ok {
		t.Fatalf("status claims type %T, want []graft.ClaimStatus", res.Data["claims"])
	}
	if len(claims) != 1 {
		t.Fatalf("status claims = %d, want 1: %+v", len(claims), claims)
	}
	if claims[0].File != "x.txt" {
		t.Fatalf("claim file = %q, want x.txt", claims[0].File)
	}
	if claims[0].Agent == "" {
		t.Fatalf("claim owner agent is empty: %+v", claims[0])
	}
	foundOwner := false
	for _, a := range agents {
		if a.ID == claims[0].Agent || a.Name == claims[0].Agent {
			foundOwner = true
		}
	}
	if !foundOwner {
		t.Fatalf("claim owner %q not among agents %+v", claims[0].Agent, agents)
	}
}

func TestGraftCoordTool_PeersRemainScopedAfterStatus(t *testing.T) {
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	first, err := graft.BeginWorker(root, "first", "group", nil)
	if err != nil {
		t.Fatalf("BeginWorker first: %v", err)
	}
	defer first.Close()
	other, err := graft.BeginWorker(root, "second", "other-group", []string{"x.txt"})
	if err != nil {
		t.Fatalf("BeginWorker other: %v", err)
	}
	defer other.Close()

	tool := &GraftCoordTool{Worker: first}
	res, err := tool.Execute(map[string]any{"action": "peers"})
	if err != nil {
		t.Fatalf("Execute peers: %v", err)
	}
	if !res.Success {
		t.Fatalf("peers result not successful: %+v", res)
	}
	peers, ok := res.Data["peers"].([]graft.Peer)
	if !ok {
		t.Fatalf("peers type %T, want []graft.Peer", res.Data["peers"])
	}
	if len(peers) != 0 {
		t.Fatalf("peers = %+v, want none across parent groups", peers)
	}
}
