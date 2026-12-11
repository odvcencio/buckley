package main

import (
	"testing"

	"m31labs.dev/buckley/pkg/agentspec"
)

func strictNoToolsFixture() (acpLoopLimits, oneShotOptions) {
	limits := acpLoopLimits{ChildContract: true}
	opts := oneShotOptions{AgentProfile: &agentspec.RuntimeProfile{Spec: &agentspec.Spec{}}}
	opts.AgentProfile.Spec.Tools.Tier = "none"
	return limits, opts
}

func TestStrictNoToolsChild_Eligible(t *testing.T) {
	limits, opts := strictNoToolsFixture()
	if !strictNoToolsChild(limits, opts, "") {
		t.Fatal("expected strict no-tools child to be eligible")
	}
	opts.AgentProfile.Spec.Tools.Tier = " none "
	if !strictNoToolsChild(limits, opts, "  ") {
		t.Fatal("expected trimmed tier and schema to remain eligible")
	}
}

func TestStrictNoToolsChild_Excluded(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*acpLoopLimits, *oneShotOptions, *string)
	}{
		{"ordinary session", func(l *acpLoopLimits, _ *oneShotOptions, _ *string) { l.ChildContract = false }},
		{"nil profile", func(_ *acpLoopLimits, o *oneShotOptions, _ *string) { o.AgentProfile = nil }},
		{"nil spec", func(_ *acpLoopLimits, o *oneShotOptions, _ *string) { o.AgentProfile.Spec = nil }},
		{"actual tool tier", func(_ *acpLoopLimits, o *oneShotOptions, _ *string) { o.AgentProfile.Spec.Tools.Tier = "core" }},
		{"explicit allowed tools", func(_ *acpLoopLimits, o *oneShotOptions, _ *string) { o.AllowedTools = []string{"read_file"} }},
		{"spec allowed tools", func(_ *acpLoopLimits, o *oneShotOptions, _ *string) {
			o.AgentProfile.Spec.Tools.Allow = []string{"read_file"}
		}},
		{"code mode", func(_ *acpLoopLimits, o *oneShotOptions, _ *string) { o.CodeMode = true }},
		{"shell", func(_ *acpLoopLimits, o *oneShotOptions, _ *string) { o.AllowShell = true }},
		{"output schema", func(_ *acpLoopLimits, _ *oneShotOptions, s *string) { *s = "buckley.artifact/v1" }},
		{"context files", func(_ *acpLoopLimits, o *oneShotOptions, _ *string) { o.ContextFiles = []string{"ctx.txt"} }},
		{"required source text", func(l *acpLoopLimits, _ *oneShotOptions, _ *string) { l.RequiredSourceText = []string{"x"} }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			limits, opts := strictNoToolsFixture()
			schema := ""
			tc.mutate(&limits, &opts, &schema)
			if strictNoToolsChild(limits, opts, schema) {
				t.Fatal("expected ineligible case to be excluded")
			}
		})
	}
	// A child with actual tools (non-none tier plus named tools) is excluded
	// even when it is a child contract.
	limits, opts := strictNoToolsFixture()
	opts.AgentProfile.Spec.Tools.Tier = "core"
	opts.AgentProfile.Spec.Tools.Allow = []string{"read_file"}
	if strictNoToolsChild(limits, opts, "") {
		t.Fatal("expected child with actual tools to be excluded")
	}
}
