package protocol

import (
	"strings"
	"testing"
)

func TestCompiler_EditFormat(t *testing.T) {
	for _, tt := range []struct {
		format, mode, tool string
		visible            bool
	}{
		{"exact", ModeDynamic, "edit_file", true},
		{"unified", ModeDynamic, "apply_patch", true},
		{"begin_patch", ModeDynamic, "apply_patch", true},
		{"tagged", ModeDynamic, "edit_file", true},
		{"tolerant", ModeDynamic, "edit_file", true},
		{"declaration", ModeDynamic, "edit_decl", true},
		{"declaration", ModeDynamic, "edit_file", false},
		{"tagged", ModeLegacy, "edit_file", false},
		{"tagged", ModeShadow, "edit_file", false},
		{"", ModeDynamic, "edit_file", false},
	} {
		profile := testProfile(ClassBalanced)
		profile.Capabilities.EditFormat = strings.ToUpper(tt.format)
		compiled, err := NewCompiler(nil, CompilerConfig{Mode: tt.mode}).Compile(TaskRequest{CandidateTools: []string{tt.tool, "read_file"}}, profile)
		if err != nil {
			t.Fatal(err)
		}
		if tt.visible {
			if compiled.EditFormat != tt.format || !strings.Contains(compiled.EditHint(), tt.tool) {
				t.Errorf("format=%s, compiled=%s hint=%q", tt.format, compiled.EditFormat, compiled.EditHint())
			}
		} else if compiled.EditFormat != "" || compiled.EditHint() != "" {
			t.Errorf("unexpected %s hint: %q", tt.format, compiled.EditHint())
		}
	}
	profile := testProfile(ClassBalanced)
	profile.Capabilities.EditFormat = "unknown"
	if _, err := NewCompiler(nil, CompilerConfig{}).Compile(TaskRequest{}, profile); err == nil {
		t.Fatal("unknown edit format passed validation")
	}
}
