package eusocia

import "testing"

func TestCheckProfileWritePathRejectsEscapingAndEmptyPaths(t *testing.T) {
	paths := []string{
		"../outside_test.go",
		"../outside.md",
		"../outside.eus",
		"sub/../../outside_test.go",
		"/etc/passwd",
		"C:/secret_test.go",
		"",
		".",
	}
	scopes := []ProfileWriteScope{ProfileWriteCode, ProfileWriteTests, ProfileWriteDocs, ProfileWriteEUS}
	for _, scope := range scopes {
		for _, rel := range paths {
			t.Run(string(scope)+"/"+rel, func(t *testing.T) {
				if err := CheckProfileWritePath(scope, rel); err == nil {
					t.Errorf("CheckProfileWritePath(%q, %q) succeeded; want rejection", scope, rel)
				}
			})
		}
	}
}

func TestCheckProfileWritePathScopesValidWorkspacePaths(t *testing.T) {
	tests := []struct {
		scope ProfileWriteScope
		path  string
		want  bool
	}{
		{ProfileWriteCode, "src/main.go", true},
		{ProfileWriteTests, "pkg/example_test.go", true},
		{ProfileWriteTests, "pkg/example.go", false},
		{ProfileWriteDocs, "docs/guide.md", true},
		{ProfileWriteDocs, "src/guide.go", false},
		{ProfileWriteEUS, "workflows/build.eus", true},
		{ProfileWriteEUS, "workflows/build.go", false},
	}
	for _, tt := range tests {
		t.Run(string(tt.scope)+"/"+tt.path, func(t *testing.T) {
			err := CheckProfileWritePath(tt.scope, tt.path)
			if got := err == nil; got != tt.want {
				t.Errorf("CheckProfileWritePath(%q, %q) success = %t, want %t (err %v)", tt.scope, tt.path, got, tt.want, err)
			}
		})
	}
}

func TestCheckProfileWritePathNoneRejectsWorkspacePath(t *testing.T) {
	if err := CheckProfileWritePath(ProfileWriteNone, "src/main.go"); err == nil {
		t.Fatal("read-only scope accepted an in-workspace path")
	}
}

func TestCheckProfileWritePathAcceptsOtherRelativePaths(t *testing.T) {
	if err := CheckProfileWritePath(ProfileWriteCode, "./src/../src/main.go"); err != nil {
		t.Fatalf("valid relative path rejected: %v", err)
	}
}
