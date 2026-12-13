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

func TestEncodeChildContract_GraftEditWithoutResourcesAllowed(t *testing.T) {
	c := validGraftContract()
	c.GraftResources = nil
	enc, err := EncodeChildContract(c)
	if err != nil {
		t.Fatalf("edit_file without graft_resources rejected: %v", err)
	}
	got, _, err := DecodeChildContract(enc)
	if err != nil || got.SchemaVersion != ChildContractGraftVersion {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func validAutoContract() ChildContract {
	return ChildContract{
		SchemaVersion: ChildContractAutoVersion,
		RunID:         "run-1", ParentSessionID: "sess-1",
		GraftAgentID: "agent-1", GraftResources: []string{"pkg/a.go"},
	}
}

func TestEncodeDecodeChildContract_AutoRoundtripPreservesNilToolsAndSourceScope(t *testing.T) {
	c := validAutoContract()
	c.SourceScope = &agentcoord.SourceScope{Files: []agentcoord.SourceFile{{Path: "pkg"}}}
	enc, err := EncodeChildContract(c)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	got, present, err := DecodeChildContract(enc)
	if err != nil || !present {
		t.Fatalf("decode present=%v err=%v", present, err)
	}
	if got.SchemaVersion != ChildContractAutoVersion || got.AllowedTools != nil || got.SourceScope == nil || len(got.GraftResources) != 1 {
		t.Fatalf("got=%+v", got)
	}
	c.ToolsConstrained = true
	c.AllowedTools = []string{}
	enc, err = EncodeChildContract(c)
	if err != nil {
		t.Fatalf("encode empty tools: %v", err)
	}
	got, _, err = DecodeChildContract(enc)
	if err != nil || !got.ToolsConstrained || got.AllowedTools == nil || len(got.AllowedTools) != 0 {
		t.Fatalf("empty tools got=%+v err=%v", got, err)
	}
}

func TestEncodeChildContract_AutoNegative(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ChildContract)
		want   string
	}{
		{"empty id", func(c *ChildContract) { c.GraftAgentID = " " }, "graft_agent_id"},
		{"missing run id", func(c *ChildContract) { c.RunID = "" }, "run_id"},
		{"missing parent session", func(c *ChildContract) { c.ParentSessionID = "" }, "parent_session_id"},
		{"explicit graft_coord", func(c *ChildContract) { c.AllowedTools = []string{"graft_coord"} }, "graft_coord"},
		{"negative budget", func(c *ChildContract) { c.Budget.MaxToolCalls = -1 }, "must not be negative"},
		{"invalid source scope", func(c *ChildContract) {
			c.SourceScope = &agentcoord.SourceScope{Files: []agentcoord.SourceFile{{Path: ".."}}}
		}, "source_scope"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := validAutoContract()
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

func TestEncodeChildContract_GraftDiscoveryToolsAndVerificationCommand(t *testing.T) {
	c := validGraftContract()
	c.AllowedTools = append(c.AllowedTools, "search_text", "find_files", "list_directory", "code_outline", "find_symbol")
	c.VerificationCommand = "go test ./pkg/subagent"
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
	if got.VerificationCommand != "go test ./pkg/subagent" {
		t.Fatalf("verification_command=%q want %q", got.VerificationCommand, "go test ./pkg/subagent")
	}
	for _, want := range []string{"search_text", "find_files", "list_directory", "code_outline", "find_symbol"} {
		if !strings.Contains(strings.Join(got.AllowedTools, ","), want) {
			t.Fatalf("allowed_tools=%v missing %q", got.AllowedTools, want)
		}
	}
	c.VerificationCommand = strings.Repeat("x", 1025)
	if _, err := EncodeChildContract(c); err == nil || !strings.Contains(err.Error(), "verification_command") {
		t.Fatalf("oversized verification_command err=%v want rejection", err)
	}
}
