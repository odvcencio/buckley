package builtin

import "testing"

func TestInProcVerifyPromoteCompletionContract(t *testing.T) {
	contract := newInProcCompletionContract("go test ./...")
	if !contract.PromoteVerifiedStop {
		t.Fatal("in-process completion contract must promote verified stops")
	}
}
