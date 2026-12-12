package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/odvcencio/graft/pkg/repo"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/subagent"
)

func TestBuckleySubagentRunnerGraft_FailureReleasesWorkerAndValidatesBeforeProcess(t *testing.T) {
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	const source = "package fixture\n\nfunc Alpha() string {\n\treturn \"alpha\"\n}\n"
	if err := os.WriteFile(filepath.Join(root, "fixture.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	resources, err := graft.EntityResources(root, "fixture.go")
	if err != nil {
		t.Fatalf("EntityResources: %v", err)
	}
	if len(resources) != 1 {
		t.Fatalf("EntityResources = %v, want exactly one", resources)
	}
	resource := resources[0]

	contractPath := filepath.Join(root, "contract.txt")
	invokedPath := filepath.Join(root, "invoked.txt")
	stubPath := filepath.Join(root, "stub.sh")
	stub := "#!/bin/sh\n" +
		"printf invoked > invoked.txt\n" +
		"printf '%s' \"$BUCKLEY_SUBAGENT_CONTRACT_V1\" > contract.txt\n" +
		"printf 'short answer\\n'\n" +
		"exit 3\n"
	if err := os.WriteFile(stubPath, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}

	runner := &buckleySubagentRunner{command: stubPath, workDir: root}
	base := subagent.Request{
		ID:              "r1",
		ParentSessionID: "sess",
		Task:            "inspect Alpha",
		AllowedTools:    []string{"graft_coord", "read_file", "edit_file"},
		WorkspaceClaims: []string{resource},
	}

	forbidden := base
	forbidden.AllowedTools = []string{"graft_coord", "read_file", "edit_file", "bash"}
	if _, err := runner.RunCaptured(context.Background(), forbidden, nil); err == nil {
		t.Fatal("forbidden tool: expected error")
	} else if !strings.Contains(err.Error(), "bash") {
		t.Fatalf("forbidden tool: unexpected error: %v", err)
	}

	scoped := base
	scoped.SourceScope = &agentcoord.SourceScope{}
	if _, err := runner.RunCaptured(context.Background(), scoped, nil); err == nil {
		t.Fatal("source scope: expected error")
	}

	unguarded := base
	unguarded.AllowedTools = []string{"edit_file"}
	if _, err := os.Stat(invokedPath); !os.IsNotExist(err) {
		t.Fatalf("child process must not start for rejected requests, stat err=%v", err)
	}

	out, err := runner.RunCaptured(context.Background(), base, nil)
	if out.SpoolPath != "" {
		t.Cleanup(func() { _ = os.Remove(out.SpoolPath) })
	}
	if err == nil {
		t.Fatal("expected child failure")
	}
	if out.Answer == nil {
		t.Fatalf("expected captured answer, got %+v (err=%v)", out, err)
	}
	if *out.Answer != "short answer\n" {
		t.Fatalf("answer = %q, want %q", *out.Answer, "short answer\n")
	}
	encoded, readErr := os.ReadFile(contractPath)
	if readErr != nil {
		t.Fatalf("read captured contract: %v", readErr)
	}
	contract, ok, decodeErr := subagent.DecodeChildContract(string(encoded))
	if decodeErr != nil {
		t.Fatalf("DecodeChildContract: %v", decodeErr)
	}
	if !ok {
		t.Fatal("DecodeChildContract: not a child contract")
	}
	if contract.SchemaVersion != subagent.ChildContractGraftVersion {
		t.Fatalf("schema = %q, want %q", contract.SchemaVersion, subagent.ChildContractGraftVersion)
	}
	if contract.GraftAgentID == "" {
		t.Fatal("GraftAgentID is empty")
	}

	out, err = runner.RunCaptured(context.Background(), unguarded, nil)
	if out.SpoolPath != "" {
		t.Cleanup(func() { _ = os.Remove(out.SpoolPath) })
	}
	if err == nil {
		t.Fatal("unguarded: expected child failure")
	}
	if out.Answer == nil || *out.Answer != "short answer\n" {
		t.Fatalf("unguarded: expected captured answer, got %+v (err=%v)", out, err)
	}
	encoded, readErr = os.ReadFile(contractPath)
	if readErr != nil {
		t.Fatalf("unguarded: read captured contract: %v", readErr)
	}
	contract, ok, decodeErr = subagent.DecodeChildContract(string(encoded))
	if decodeErr != nil {
		t.Fatalf("unguarded: DecodeChildContract: %v", decodeErr)
	}
	if !ok {
		t.Fatal("unguarded: DecodeChildContract: not a child contract")
	}
	if contract.SchemaVersion != subagent.ChildContractAutoVersion {
		t.Fatalf("unguarded: schema = %q, want %q", contract.SchemaVersion, subagent.ChildContractAutoVersion)
	}
	if contract.GraftAgentID == "" {
		t.Fatal("unguarded: GraftAgentID is empty")
	}
	if len(contract.AllowedTools) != 1 || contract.AllowedTools[0] != "edit_file" {
		t.Fatalf("unguarded: AllowedTools = %v, want only [edit_file]", contract.AllowedTools)
	}

	worker, err := graft.BeginWorker(root, "r2", "sess", []string{resource})
	if err != nil {
		t.Fatalf("BeginWorker after child failure: %v", err)
	}
	if err := worker.Close(); err != nil {
		t.Fatalf("worker.Close: %v", err)
	}
}
