package subagent

import (
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
)

func validGraftContract() ChildContract {
	return ChildContract{
		RunID: "run-1", ParentSessionID: "sess-1", ToolsConstrained: true,
		AllowedTools: []string{"graft_coord", "read_file", "edit_file"},
		GraftAgentID: "agent-1", GraftResources: []string{"pkg/a.go"},
	}
}

func TestEncodeDecodeChildContract_GraftRoundtrip(t *testing.T) {
	c := validGraftContract()
	enc, err := EncodeChildContract(c)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	got, present, err := DecodeChildContract(enc)
	if err != nil || !present {
		t.Fatalf("decode present=%v err=%v", present, err)
	}
	if got.SchemaVersion != ChildContractGraftVersion {
		t.Fatalf("version=%q want %q", got.SchemaVersion, ChildContractGraftVersion)
	}
	if got.GraftAgentID != "agent-1" || len(got.GraftResources) != 1 || got.GraftResources[0] != "pkg/a.go" {
		t.Fatalf("graft fields=%+v", got)
	}
}

func TestEncodeChildContract_GraftNegative(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ChildContract)
		want   string
	}{
		{"empty id with resources", func(c *ChildContract) { c.GraftAgentID = "" }, "graft_agent_id"},
		{"empty id with graft_coord", func(c *ChildContract) { c.GraftAgentID = ""; c.GraftResources = nil }, "graft_agent_id"},
		{"missing run id", func(c *ChildContract) { c.RunID = "" }, "run_id"},
		{"missing parent session", func(c *ChildContract) { c.ParentSessionID = "" }, "parent_session_id"},
		{"unconstrained", func(c *ChildContract) { c.ToolsConstrained = false }, "tools_constrained"},
		{"missing graft_coord", func(c *ChildContract) { c.AllowedTools = []string{"read_file", "edit_file"} }, "graft_coord"},
		{"source scope", func(c *ChildContract) {
			c.SourceScope = &agentcoord.SourceScope{}
			c.SchemaVersion = ChildContractGraftVersion
		}, "source_scope"},
		{"other tool", func(c *ChildContract) { c.AllowedTools = append(c.AllowedTools, "bash") }, "allows only"},
		{"edit without resources", func(c *ChildContract) { c.GraftResources = nil }, "graft_resources"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := validGraftContract()
			tc.mutate(&c)
			if _, err := EncodeChildContract(c); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v want containing %q", err, tc.want)
			}
		})
	}
}

func TestEncodeChildContract_GraftAllowsRunVerification(t *testing.T) {
	c := validGraftContract()
	c.AllowedTools = append(c.AllowedTools, "run_verification")
	enc, err := EncodeChildContract(c)
	if err != nil {
		t.Fatalf("run_verification rejected: %v", err)
	}
	got, _, err := DecodeChildContract(enc)
	if err != nil || !strings.Contains(strings.Join(got.AllowedTools, ","), "run_verification") {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	c.AllowedTools = append(c.AllowedTools, "run_shell")
	if _, err := EncodeChildContract(c); err == nil || !strings.Contains(err.Error(), "allows only") {
		t.Fatalf("run_shell err=%v want allows-only rejection", err)
	}
}

func TestChildContractFromRequest_ParentSetsGraftFields(t *testing.T) {
	// Ordinary children keep v1/v2; parent explicitly sets graft fields for graft mode.
	c := ChildContractFromRequest(Request{ID: "run-1", ParentSessionID: "sess-1", AllowedTools: []string{"graft_coord"}})
	if c.SchemaVersion != childContractVersion {
		t.Fatalf("ordinary version=%q", c.SchemaVersion)
	}
	c.GraftAgentID = "agent-1"
	c.GraftResources = []string{"pkg/subagent/child_contract.go"}
	if _, err := EncodeChildContract(c); err == nil {
		t.Fatalf("graft fields on schema %q accepted, want rejection", c.SchemaVersion)
	}
	c.SchemaVersion = ChildContractGraftVersion
	enc, err := EncodeChildContract(c)
	if err != nil {
		t.Fatalf("encode graft: %v", err)
	}
	got, _, err := DecodeChildContract(enc)
	if err != nil || got.SchemaVersion != ChildContractGraftVersion {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}
