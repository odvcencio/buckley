package setup

import "testing"

func TestFormatEnvExportEscapesShellValues(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{name: "normal key and value", value: "plain-value", want: `export API_KEY="plain-value"`},
		{name: "quotes", value: `say "hello"`, want: `export API_KEY="say \"hello\""`},
		{name: "backslashes", value: `path\to\file`, want: `export API_KEY="path\\to\\file"`},
		{name: "command substitution", value: "$(cmd)", want: `export API_KEY="\$(cmd)"`},
		{name: "backtick substitution", value: "`cmd`", want: "export API_KEY=\"\\`cmd\\`\""},
		{name: "newlines removed", value: "first\nsecond\rthird", want: `export API_KEY="firstsecondthird"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatEnvExport("API_KEY", tt.value); got != tt.want {
				t.Errorf("formatEnvExport(%q, %q) = %q, want %q", "API_KEY", tt.value, got, tt.want)
			}
		})
	}
}
