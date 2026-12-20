package tool

import (
	"testing"

	"m31labs.dev/buckley/pkg/policy"
)

func TestFilePathCategory_RemoveToolsAreFileWrites(t *testing.T) {
	for _, toolName := range []string{"remove_file", "remove_directory"} {
		t.Run(toolName, func(t *testing.T) {
			if got := filePathCategory(toolName); got != string(policy.CategoryFileWrite) {
				t.Fatalf("filePathCategory(%q) = %q, want %q", toolName, got, policy.CategoryFileWrite)
			}
		})
	}
}
