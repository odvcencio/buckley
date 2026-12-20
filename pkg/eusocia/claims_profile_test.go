package eusocia

import (
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func TestCheckClaimsReadOnlyProfileAllowedTools(t *testing.T) {
	tests := []struct {
		name    string
		worker  map[string]any
		wantErr bool
	}{
		{
			name: "recon cannot request write tools",
			worker: map[string]any{
				"id": "recon-worker", "role": "recon",
				"allowed_tools": []any{"read_file", "edit_file"},
			},
			wantErr: true,
		},
		{
			name: "normal recon",
			worker: map[string]any{
				"id": "recon-worker", "role": "recon",
				"allowed_tools": []any{"read_file", "search_text"},
			},
		},
		{
			name: "normal implementer",
			worker: map[string]any{
				"id": "implementer-worker", "role": "implementer",
				"allowed_tools": []any{"read_file", "edit_file"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diags := CheckClaims([]any{tt.worker})
			gotErr := eusocia.HasErrors(diags)
			if gotErr != tt.wantErr {
				t.Fatalf("CheckClaims diagnostics = %+v, hasErrors=%v; want %v", diags, gotErr, tt.wantErr)
			}
		})
	}
}
