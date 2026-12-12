package graft

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/odvcencio/graft/pkg/coord"
)

// Status is a snapshot of a Graft workspace's agents and claims.
type Status struct {
	Workspace string        `json:"workspace"`
	Agents    []AgentStatus `json:"agents"`
	Claims    []ClaimStatus `json:"claims"`
}

// AgentStatus is one registered agent in a workspace.
type AgentStatus struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	RunID       string    `json:"run_id,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	HeartbeatAt time.Time `json:"heartbeat_at"`
	PID         int       `json:"pid"`
	Status      string    `json:"status"`
}

// ClaimStatus is one claim in a workspace.
type ClaimStatus struct {
	Agent     string    `json:"agent"`
	File      string    `json:"file"`
	EntityKey string    `json:"entity_key"`
	Level     string    `json:"level"`
	Resource  string    `json:"resource"`
	Mode      string    `json:"mode"`
	ClaimedAt time.Time `json:"claimed_at"`
}

// WorkspaceStatus returns the agents and claims registered in the workspace at root.
// If the workspace is absent, it returns a Status with empty (non-nil) arrays.
func WorkspaceStatus(root string) (*Status, error) {
	r, canonical, err := coordinationRepo(root, false)
	if err != nil {
		return nil, fmt.Errorf("graft workspace status: %w", err)
	}
	st := &Status{
		Workspace: canonical,
		Agents:    make([]AgentStatus, 0),
		Claims:    make([]ClaimStatus, 0),
	}
	if r == nil {
		return st, nil
	}
	c := coord.New(r, coord.DefaultConfig)
	agents, err := c.ListAgents()
	if err != nil {
		return nil, fmt.Errorf("graft workspace status: listing agents: %w", err)
	}
	claims, err := c.ListClaims()
	if err != nil {
		return nil, fmt.Errorf("graft workspace status: listing claims: %w", err)
	}
	now := time.Now()
	for _, a := range agents {
		status := "running"
		if a.HeartbeatAt.IsZero() || now.Sub(a.HeartbeatAt) > coord.DefaultConfig.StaleThreshold {
			status = "stale"
		}
		st.Agents = append(st.Agents, AgentStatus{
			ID:          a.ID,
			Name:        a.Name,
			RunID:       buckleyRunID(a.Name),
			StartedAt:   a.StartedAt,
			HeartbeatAt: a.HeartbeatAt,
			PID:         a.PID,
			Status:      status,
		})
	}
	sort.Slice(st.Agents, func(i, j int) bool {
		if st.Agents[i].Name != st.Agents[j].Name {
			return st.Agents[i].Name < st.Agents[j].Name
		}
		return st.Agents[i].ID < st.Agents[j].ID
	})
	for _, cl := range claims {
		level := "entity"
		resource := cl.File + "::" + cl.EntityKey
		if cl.EntityKey == "file:"+cl.File {
			level = "file"
			resource = cl.File
		}
		st.Claims = append(st.Claims, ClaimStatus{
			Agent:     cl.Agent,
			File:      cl.File,
			EntityKey: cl.EntityKey,
			Level:     level,
			Resource:  resource,
			Mode:      string(cl.Mode),
			ClaimedAt: cl.ClaimedAt,
		})
	}
	sort.Slice(st.Claims, func(i, j int) bool {
		a, b := st.Claims[i], st.Claims[j]
		if a.Agent != b.Agent {
			return a.Agent < b.Agent
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.EntityKey != b.EntityKey {
			return a.EntityKey < b.EntityKey
		}
		if a.Resource != b.Resource {
			return a.Resource < b.Resource
		}
		return a.Mode < b.Mode
	})
	return st, nil
}

// buckleyRunID extracts the run ID from a buckley-<16hex>-<runID> agent name.
func buckleyRunID(name string) string {
	const prefix = "buckley-"
	if !strings.HasPrefix(name, prefix) {
		return ""
	}
	rest := name[len(prefix):]
	if len(rest) < 18 || rest[16] != '-' {
		return ""
	}
	for _, ch := range rest[:16] {
		isHex := (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
		if !isHex {
			return ""
		}
	}
	runID := rest[17:]
	if strings.TrimSpace(runID) == "" {
		return ""
	}
	return runID
}
