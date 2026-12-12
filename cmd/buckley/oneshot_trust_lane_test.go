package main

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestOneShotTrustLane_UnknownShellPreflight(t *testing.T) {
	run := runScriptedLane(t,
		map[string]string{"target.txt": "before\n"},
		[]laneStep{sayStep("done")},
		func(t *testing.T) {
			isolateBuckleyHome(t)
			t.Setenv("BUCKLEY_APPROVAL_MODE", "safe")
			t.Setenv("BUCKLEY_UNSAFE", "0")
			t.Setenv("BUCKLEY_TOOL_SANDBOX_MODE", "workspace")
		},
	)
	combined := run.stdout + run.stderr
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if run.code != 2 {
		t.Fatalf("code = %d, want 2; stdout=%q stderr=%q", run.code, run.stdout, run.stderr)
	}
	if run.requests != 0 {
		t.Fatalf("model requests = %d, want 0 before preflight failure", run.requests)
	}
	if !strings.Contains(combined, "shell requested but unavailable; stopped before model request") {
		t.Fatalf("output missing shell preflight failure: %q", combined)
	}
	if !strings.Contains(combined, "buckley trust allow '"+root+"'") {
		t.Fatalf("unknown project output missing actionable trust allow advice for %q: %q", root, combined)
	}
	if !strings.Contains(combined, "buckley trust status --worktrees") {
		t.Fatalf("output missing trust status diagnosis: %q", combined)
	}
}

func TestOneShotTrustLane_RestrictedShellPreflight(t *testing.T) {
	run := runScriptedLane(t,
		map[string]string{"target.txt": "before\n"},
		[]laneStep{sayStep("done")},
		func(t *testing.T) {
			isolateBuckleyHome(t)
			t.Setenv("BUCKLEY_APPROVAL_MODE", "safe")
			t.Setenv("BUCKLEY_UNSAFE", "0")
			t.Setenv("BUCKLEY_TOOL_SANDBOX_MODE", "workspace")
			_ = captureStdout(t, func() {
				if err := runTrustCommand([]string{"deny", "."}); err != nil {
					t.Fatal(err)
				}
			})
		},
	)
	combined := run.stdout + run.stderr
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if run.code != 2 {
		t.Fatalf("code = %d, want 2; stdout=%q stderr=%q", run.code, run.stdout, run.stderr)
	}
	if run.requests != 0 {
		t.Fatalf("model requests = %d, want 0 before preflight failure", run.requests)
	}
	if !strings.Contains(combined, "shell requested but unavailable; stopped before model request") {
		t.Fatalf("output missing shell preflight failure: %q", combined)
	}
	if !strings.Contains(combined, "operator restricted (root: "+strconv.Quote(root)+")") {
		t.Fatalf("restricted project output missing operator-restricted advice for %q: %q", root, combined)
	}
	if strings.Contains(combined, "buckley trust allow") {
		t.Fatalf("restricted project output must not offer local trust allow override: %q", combined)
	}
	if !strings.Contains(combined, "buckley trust status --worktrees") {
		t.Fatalf("output missing trust status diagnosis: %q", combined)
	}
}
