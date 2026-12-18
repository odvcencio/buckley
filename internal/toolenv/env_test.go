package toolenv

import (
	"slices"
	"sort"
	"testing"
)

func TestNormalizedKey(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want bool
	}{
		{name: "empty string", key: "", want: false},
		{name: "whitespace only", key: "   ", want: false},
		{name: "simple key", key: "FOO", want: true},
		{name: "lowercase", key: "foo", want: true},
		{name: "mixed case", key: "FooBar", want: true},
		{name: "with underscore", key: "FOO_BAR", want: true},
		{name: "starts with underscore", key: "_FOO", want: true},
		{name: "with numbers", key: "FOO123", want: true},
		{name: "underscore and numbers", key: "FOO_123_BAR", want: true},
		{name: "starts with number", key: "123FOO", want: false},
		{name: "with dash", key: "FOO-BAR", want: false},
		{name: "with space", key: "FOO BAR", want: false},
		{name: "with equals", key: "FOO=BAR", want: false},
		{name: "with dot", key: "FOO.BAR", want: false},
		{name: "unicode letter", key: "Ñ_٣", want: true},
		{name: "leading whitespace (trimmed)", key: "  FOO", want: true},
		{name: "trailing whitespace (trimmed)", key: "FOO  ", want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizedKey(tc.key) != ""
			if got != tc.want {
				t.Errorf("normalizedKey(%q) = %v, want %v", tc.key, got, tc.want)
			}
		})
	}
}

func TestSanitize(t *testing.T) {
	tests := []struct {
		name     string
		input    map[string]string
		wantNil  bool
		wantKeys []string
	}{
		{
			name:    "nil input",
			input:   nil,
			wantNil: true,
		},
		{
			name:    "empty map",
			input:   map[string]string{},
			wantNil: true,
		},
		{
			name:     "valid keys only",
			input:    map[string]string{"FOO": "1", "BAR": "2"},
			wantKeys: []string{"BAR", "FOO"},
		},
		{
			name:     "mixed valid and invalid",
			input:    map[string]string{"FOO": "1", "123BAD": "2", "GOOD": "3"},
			wantKeys: []string{"FOO", "GOOD"},
		},
		{
			name:    "all invalid",
			input:   map[string]string{"123": "1", "foo-bar": "2"},
			wantNil: true,
		},
		{
			name:     "key with leading whitespace",
			input:    map[string]string{"  FOO": "1"},
			wantKeys: []string{"FOO"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Sanitize(tc.input)
			if tc.wantNil {
				if got != nil {
					t.Errorf("Sanitize(%v) = %v, want nil", tc.input, got)
				}
				return
			}
			if got == nil {
				t.Errorf("Sanitize(%v) = nil, want non-nil", tc.input)
				return
			}
			gotKeys := make([]string, 0, len(got))
			for k := range got {
				gotKeys = append(gotKeys, k)
			}
			sort.Strings(gotKeys)
			if len(gotKeys) != len(tc.wantKeys) {
				t.Errorf("got %d keys, want %d", len(gotKeys), len(tc.wantKeys))
				return
			}
			for i, want := range tc.wantKeys {
				if gotKeys[i] != want {
					t.Errorf("key[%d] = %q, want %q", i, gotKeys[i], want)
				}
			}
		})
	}
}

func TestMerge_ReadsBaseAtExecution(t *testing.T) {
	pairs := []string{"PLUGIN_SETTING=override"}
	for _, value := range []string{"first", "second"} {
		t.Setenv("BUCKLEY_TEST_TOOLENV", value)
		merged := Merge(nil, pairs)
		if !slices.Contains(merged, "BUCKLEY_TEST_TOOLENV="+value) || merged[len(merged)-1] != pairs[0] {
			t.Fatal("parent environment or overrides were lost")
		}
		merged[len(merged)-1] = "changed"
		if pairs[0] != "PLUGIN_SETTING=override" {
			t.Fatal("merged environment aliases saved overrides")
		}
	}
	if Merge(nil, nil) != nil {
		t.Fatal("no overrides should preserve nil base for exec.Cmd")
	}
	if got := Merge([]string{}, pairs); !slices.Equal(got, pairs) {
		t.Fatal("explicit empty base should exclude parent environment")
	}
}
