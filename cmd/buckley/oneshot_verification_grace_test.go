package main

import (
	"encoding/json"
	"testing"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/subagent"
)

func TestACPCompletionContract_GraceAndAutoVerification(t *testing.T) {
	tests := []struct {
		name        string
		limits      acpLoopLimits
		wantGrace   bool
		wantAuto    bool
		wantCommand string
	}{
		{
			name: "focused_with_verification_command",
			limits: acpLoopLimits{
				TaskIntent:          agentloop.MutationIntent,
				VerificationDepth:   "focused",
				VerificationCommand: "go test ./pkg/foo",
			},
			wantGrace:   true,
			wantAuto:    true,
			wantCommand: "go test ./pkg/foo",
		},
		{
			name: "focused_without_verification_command",
			limits: acpLoopLimits{
				TaskIntent:        agentloop.MutationIntent,
				VerificationDepth: "focused",
			},
			wantGrace: true,
			wantAuto:  false,
		},
		{
			name: "none_disables_grace_and_auto",
			limits: acpLoopLimits{
				TaskIntent:          agentloop.MutationIntent,
				VerificationDepth:   "none",
				VerificationCommand: "go test ./pkg/foo",
			},
			wantGrace: false,
			wantAuto:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			contract := acpCompletionContract(tt.limits)
			if contract == nil {
				t.Fatal("expected non-nil contract")
			}
			if contract.AllowGraceVerification != tt.wantGrace {
				t.Errorf("AllowGraceVerification = %v, want %v", contract.AllowGraceVerification, tt.wantGrace)
			}
			if !tt.wantAuto {
				if contract.AutoVerificationCall != nil {
					t.Errorf("AutoVerificationCall = %+v, want nil", contract.AutoVerificationCall)
				}
				return
			}
			if contract.AutoVerificationCall == nil {
				t.Fatal("AutoVerificationCall = nil, want non-nil")
			}
			if got := contract.AutoVerificationCall.Function.Name; got != "run_verification" {
				t.Errorf("AutoVerificationCall.Function.Name = %q, want %q", got, "run_verification")
			}
			var args struct {
				Command string `json:"command"`
			}
			if err := json.Unmarshal([]byte(contract.AutoVerificationCall.Function.Arguments), &args); err != nil {
				t.Fatalf("unmarshal AutoVerificationCall.Function.Arguments: %v", err)
			}
			if args.Command != tt.wantCommand {
				t.Errorf("AutoVerificationCall command = %q, want %q", args.Command, tt.wantCommand)
			}
		})
	}
}

func TestACPLoopLimitsFromChildContract_VerificationCommand(t *testing.T) {
	limits, err := acpLoopLimitsFromChildContract(subagent.ChildContract{
		VerificationCommand: "  go test ./...  ",
	})
	if err != nil {
		t.Fatalf("acpLoopLimitsFromChildContract: %v", err)
	}
	if limits.VerificationCommand != "go test ./..." {
		t.Errorf("VerificationCommand = %q, want %q", limits.VerificationCommand, "go test ./...")
	}
}
