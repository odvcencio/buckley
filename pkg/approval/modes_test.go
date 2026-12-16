package approval

import (
	"testing"
)

func TestOperationString(t *testing.T) {
	if got := Operation(-1).String(); got != "unknown" {
		t.Errorf("Operation(-1).String() = %q, want %q", got, "unknown")
	}
}

func TestClassifyCommand(t *testing.T) {
	tests := []struct {
		command string
		want    Operation
	}{
		{"ls -la", OpShellRead},
		{"cat file.txt", OpShellRead},
		{"grep pattern file", OpShellRead},
		{"find . -name '*.go'", OpShellRead},
		{"git status", OpShellRead},
		{"curl http://example.com", OpShellNetwork},
		{"wget http://example.com/file", OpShellNetwork},
		{"git push origin main", OpShellNetwork},
		{"npm install express", OpShellNetwork},
		{"rm -rf ./build", OpShellWrite},
		{"go build ./...", OpShellWrite},
		{"make clean", OpShellWrite},
		{"env", OpShellWrite},
		{"env rm -rf /tmp/x", OpShellWrite},
		{"env FOO=bar sh -c 'id'", OpShellWrite},
		{"find . -exec rm {} +", OpShellWrite},
		{"find . -execdir rm {} +", OpShellWrite},
		{"find . -delete", OpShellWrite},
		{"find . -fprint /tmp/out", OpShellWrite},
		{"lsblk", OpShellWrite},
		{"echo_evil", OpShellWrite},
	}

	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			got := ClassifyCommand(tt.command)
			if got != tt.want {
				t.Errorf("ClassifyCommand(%q) = %v, want %v", tt.command, got, tt.want)
			}
		})
	}
}

func TestIsReadOnlyCommand(t *testing.T) {
	readOnly := []string{
		"ls", "ls -la", "cat file", "head -n 10 file",
		"grep pattern", "find . -name '*.go'", "git status", "git log", "go version",
		"go env GOPATH", "git branch", "echo hello",
	}

	for _, cmd := range readOnly {
		if !isReadOnlyCommand(cmd) {
			t.Errorf("isReadOnlyCommand(%q) = false, want true", cmd)
		}
	}

	notReadOnly := []string{
		"", "   ",
		"rm file", "mkdir dir", "mv src dst",
		"echo 'data' > file", "go build",
		"env", "env rm -rf /", "env -i sh",
		"find . -exec rm {} +", "find . -execdir rm {} +",
		"find . -ok rm {} +", "find . -delete",
		"find . -fls /tmp/out", "find . -fprintf /tmp/out '%p'",
		"fd -x rm", "fd --exec=rm",
		"lsblk", "catastrophe", "echo_tool",
		"git branch -D main", "go env -w GOPROXY=evil",
	}

	for _, cmd := range notReadOnly {
		if isReadOnlyCommand(cmd) {
			t.Errorf("isReadOnlyCommand(%q) = true, want false", cmd)
		}
	}
}
