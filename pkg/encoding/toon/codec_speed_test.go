package toon

import "testing"

func TestSanitizeOutput_CollapsesBlankLinesWhileCollecting(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "long blank run",
			input: "before\n\n\n\nresults[1]{key,value}:\n  a,b\n\n\nafter",
			want:  "before\n\nafter",
		},
		{
			name:  "whitespace-only lines remain unchanged",
			input: "before\n \t\n\n\nresults[1]{key,value}:\n  a,b\nafter",
			want:  "before\n \t\n\nafter",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SanitizeOutput(tt.input); got != tt.want {
				t.Errorf("SanitizeOutput() = %q, want %q", got, tt.want)
			}
		})
	}
}
