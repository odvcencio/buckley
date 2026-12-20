package builtin

import "testing"

func TestDelegationGuard_GetCurrentDepthFailClosed(t *testing.T) {
	g := &DelegationGuard{}
	for _, tc := range []struct {
		name string
		val  string
		want int
	}{
		{"empty", "", 0},
		{"zero", "0", 0},
		{"valid_two", "2", 2},
		{"negative", "-1", MaxDelegationDepth},
		{"malformed", "abc", MaxDelegationDepth},
		{"overflow", "999999999999999999999999", MaxDelegationDepth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(DelegationDepthEnvVar, tc.val)
			if got := g.GetCurrentDepth(); got != tc.want {
				t.Fatalf("GetCurrentDepth(%q) = %d, want %d", tc.val, got, tc.want)
			}
		})
	}
}
