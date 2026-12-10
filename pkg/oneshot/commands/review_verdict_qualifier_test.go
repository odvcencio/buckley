package commands

import "testing"

func TestParseVerdictDecision_Qualifiers(t *testing.T) {
	tests := []struct {
		line    string
		want    string
		wantErr bool
	}{
		{"- **Recommendation**: REQUEST CHANGES (unverified)", "REQUEST CHANGES", false},
		{"- **Recommendation**: NEEDS DISCUSSION (pending CI)", "NEEDS DISCUSSION", false},
		{"- **Recommendation**: APPROVE (unverified)", "", true},
		{"- **Recommendation**: REQUEST CHANGES", "REQUEST CHANGES", false},
	}
	for _, tt := range tests {
		got, err := parseVerdictDecision(tt.line + "\n")
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("parseVerdictDecision(%q) = %q, %v; want %q, error %v", tt.line, got, err, tt.want, tt.wantErr)
		}
	}
}
