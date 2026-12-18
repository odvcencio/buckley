package sqlitepath

import "testing"

func TestFromDSN_PathForms(t *testing.T) {
	for _, tc := range []struct{ dsn, path string }{
		{" test.db ", "test.db"},
		{"file:opaque.db?cache=shared", "opaque.db"},
		{"file:///tmp/a%20b.db?mode=rw", "/tmp/a b.db"},
		{"file::memory:?cache=shared", ""},
		{":memory:", ""},
		{"file:", ""},
		{"https://example.com/a.db", ""},
		{"file:///a%zz", ""},
		{"", ""},
	} {
		got, ok := FromDSN(tc.dsn)
		if got != tc.path || ok != (tc.path != "") {
			t.Errorf("FromDSN(%q) = %q %t, want %q", tc.dsn, got, ok, tc.path)
		}
	}
}
