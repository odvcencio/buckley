package policy

import "testing"

func TestMatchPathPatternNormalizesPaths(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		path    string
		want    bool
	}{
		{name: "traversal does not match directory", pattern: "/tmp/*", path: "/tmp/../etc/passwd", want: false},
		{name: "nested path matches directory", pattern: "/tmp/*", path: "/tmp/foo/bar", want: true},
		{name: "normalized path matches directory", pattern: "/tmp/*", path: "/tmp/a/../b", want: true},
		{name: "basename matches", pattern: "*.log", path: "app.log", want: true},
		{name: "traversal basename does not match", pattern: "*.log", path: "/tmp/../etc/passwd", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matchPathPattern(tt.pattern, tt.path); got != tt.want {
				t.Errorf("matchPathPattern(%q, %q) = %t, want %t", tt.pattern, tt.path, got, tt.want)
			}
		})
	}
}

func TestMatchPathPatternEmptyPath(t *testing.T) {
	if matchPathPattern("*", "") {
		t.Error("matchPathPattern should not match an empty path")
	}
}
