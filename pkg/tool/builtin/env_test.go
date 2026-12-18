package builtin

import (
	"strings"
	"testing"
)

func TestEnvPairs(t *testing.T) {
	tests := []struct {
		name      string
		input     map[string]string
		wantPairs []string
	}{
		{
			name:      "nil input",
			input:     nil,
			wantPairs: nil,
		},
		{
			name:      "empty map",
			input:     map[string]string{},
			wantPairs: nil,
		},
		{
			name:      "single entry",
			input:     map[string]string{"FOO": "bar"},
			wantPairs: []string{"FOO=bar"},
		},
		{
			name:      "multiple entries sorted",
			input:     map[string]string{"ZZZ": "3", "AAA": "1", "MMM": "2"},
			wantPairs: []string{"AAA=1", "MMM=2", "ZZZ=3"},
		},
		{
			name:      "prefix names sorted by pair",
			input:     map[string]string{" A ": "1", "A1": "2", "A-B": "invalid"},
			wantPairs: []string{"A1=2", "A=1"},
		},
		{
			name:      "value with equals sign",
			input:     map[string]string{"FOO": "a=b=c"},
			wantPairs: []string{"FOO=a=b=c"},
		},
		{
			name:      "empty value",
			input:     map[string]string{"FOO": ""},
			wantPairs: []string{"FOO="},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := envPairs(tc.input)
			if tc.wantPairs == nil {
				if got != nil {
					t.Errorf("envPairs(%v) = %v, want nil", tc.input, got)
				}
				return
			}
			if len(got) != len(tc.wantPairs) {
				t.Errorf("got %d pairs, want %d", len(got), len(tc.wantPairs))
				return
			}
			for i, want := range tc.wantPairs {
				if got[i] != want {
					t.Errorf("pairs[%d] = %q, want %q", i, got[i], want)
				}
			}
		})
	}
}

func TestMergeEnv(t *testing.T) {
	t.Run("empty overrides returns base", func(t *testing.T) {
		base := []string{"FOO=1", "BAR=2"}
		got := mergeEnv(base, nil)
		if len(got) != len(base) {
			t.Errorf("mergeEnv with nil overrides changed length")
		}
	})

	t.Run("empty map overrides returns base", func(t *testing.T) {
		base := []string{"FOO=1"}
		got := mergeEnv(base, map[string]string{})
		if len(got) != len(base) {
			t.Errorf("mergeEnv with empty overrides changed length")
		}
	})

	t.Run("overrides are appended", func(t *testing.T) {
		base := []string{"FOO=1"}
		got := mergeEnv(base, map[string]string{"BAR": "2"})
		if len(got) != 2 {
			t.Errorf("expected 2 entries, got %d", len(got))
		}
		// Last entry should be the new one
		found := false
		for _, pair := range got {
			if strings.HasPrefix(pair, "BAR=") {
				found = true
				break
			}
		}
		if !found {
			t.Error("BAR should be in merged env")
		}
	})

	t.Run("invalid overrides are filtered", func(t *testing.T) {
		base := []string{"FOO=1"}
		got := mergeEnv(base, map[string]string{"123INVALID": "bad"})
		if len(got) != 1 {
			t.Errorf("expected 1 entry (invalid filtered), got %d", len(got))
		}
	})
}
