package main

import (
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentloop"
)

func TestShellPreflightError_Table(t *testing.T) {
	dropped := oneShotShellDecision{DropReason: "needs shell_exec; requested by --allow-shell but this project is not trusted"}
	cases := []struct {
		name    string
		shell   oneShotShellDecision
		flag    bool
		tools   []string
		intent  agentloop.TaskIntent
		root    string
		trust   projectTrustStatus
		wantNil bool
		want    []string
		notWant []string
	}{
		{
			name: "allowed returns nil", shell: oneShotShellDecision{Allow: true}, flag: true, intent: agentloop.MutationIntent, root: "/tmp/proj", trust: projectTrustUnknown, wantNil: true,
		},
		{
			name: "non-mutation returns nil", shell: dropped, flag: true, intent: agentloop.ReadOnlyIntent, root: "/tmp/proj", trust: projectTrustUnknown, wantNil: true,
		},
		{
			name: "no explicit request returns nil", shell: dropped, intent: agentloop.MutationIntent, root: "/tmp/proj", trust: projectTrustUnknown, wantNil: true,
		},
		{
			name: "unknown via flag includes quoted allow command", shell: dropped, flag: true, intent: agentloop.MutationIntent, root: "/tmp/my proj", trust: projectTrustUnknown,
			want: []string{"needs shell_exec", "stopped before model request", "buckley trust allow '/tmp/my proj'", "buckley trust status --worktrees"},
		},
		{
			name: "unknown via tools escapes apostrophe", shell: dropped, tools: []string{"run_shell"}, intent: agentloop.MutationIntent, root: "/tmp/it's here", trust: projectTrustUnknown,
			want: []string{"buckley trust allow '/tmp/it'\\''s here'"},
		},
		{
			name: "unknown relative root omits allow command", shell: dropped, flag: true, intent: agentloop.MutationIntent, root: "relative/proj", trust: projectTrustUnknown,
			want: []string{"stopped before model request", "buckley trust status --worktrees"}, notWant: []string{"buckley trust allow"},
		},
		{
			name: "unknown control root omits allow command", shell: dropped, flag: true, intent: agentloop.MutationIntent, root: "/tmp/bad\nroot", trust: projectTrustUnknown,
			want: []string{"stopped before model request"}, notWant: []string{"buckley trust allow"},
		},
		{
			name: "restricted via tools says operator restricted and root", shell: dropped, tools: []string{"run_shell"}, intent: agentloop.MutationIntent, root: "/tmp/restricted proj", trust: projectTrustRestricted,
			want: []string{"operator restricted", "/tmp/restricted proj", "buckley trust status --worktrees"}, notWant: []string{"buckley trust allow"},
		},
		{
			name: "trusted but denied still errors without allow command", shell: dropped, flag: true, intent: agentloop.MutationIntent, root: "/tmp/proj", trust: projectTrustTrusted,
			want: []string{"stopped before model request", "buckley trust status --worktrees"}, notWant: []string{"buckley trust allow"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := shellPreflightError(tc.shell, tc.flag, tc.tools, tc.intent, tc.root, tc.trust)
			if tc.wantNil {
				if err != nil {
					t.Fatalf("expected nil, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err.Error(), want)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(err.Error(), notWant) {
					t.Errorf("error %q unexpectedly contains %q", err.Error(), notWant)
				}
			}
		})
	}
}
