package main

import (
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/protocol"
)

func TestOneShotEditInstruction_EditFormat(t *testing.T) {
	profile, err := protocolProfileFromConfig("example/model", nil, config.ModelBehaviorProfileConfig{Version: "v1", ToolCalls: true, EditFormat: " TAGGED "})
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := protocol.NewCompiler(nil, protocol.CompilerConfig{Mode: protocol.ModeDynamic}).Compile(protocol.TaskRequest{CandidateTools: []string{"edit_file", "read_file"}}, profile)
	if err != nil {
		t.Fatal(err)
	}
	if contract := oneShotEditInstruction(&compiled, nil); !strings.Contains(contract, "page.snapshot") {
		t.Fatalf("missing edit instructions: %s", contract)
	}
	if got := oneShotEditInstruction(&compiled, []string{"read_file"}); got != "" {
		t.Fatalf("hint for a hidden edit tool: %s", got)
	}
	if got := oneShotEditInstruction(&compiled, []string{"edit_file", "read_file"}); got == "" {
		t.Fatal("lost visible tools after filtering")
	}
	compiled.Mode = protocol.ModeLegacy
	if contract := oneShotEditInstruction(&compiled, nil); contract != "" {
		t.Fatalf("legacy contract: %s", contract)
	}
}
