package orchestrator

import "testing"

func TestIsSafeCommandRejectsShellComposition(t *testing.T) {
	tests := []struct {
		name string
		cmd  string
		want bool
	}{
		{name: "ls", cmd: "ls -la", want: true},
		{name: "cat", cmd: "cat /etc/hosts", want: true},
		{name: "echo", cmd: "echo hello", want: true},
		{name: "git", cmd: "git status", want: true},
		{name: "go test", cmd: "go test ./pkg/orchestrator", want: true},
		{name: "semicolon command", cmd: "git status; sudo rm -rf /", want: false},
		{name: "and command", cmd: "ls && evil", want: false},
		{name: "or command", cmd: "git status || evil", want: false},
		{name: "pipe", cmd: "ls | evil", want: false},
		{name: "redirect", cmd: "echo x > /etc/foo", want: false},
		{name: "input redirect", cmd: "cat < /etc/passwd", want: false},
		{name: "command substitution", cmd: "echo $(id)", want: false},
		{name: "backtick substitution", cmd: "echo `id`", want: false},
		{name: "newline command", cmd: "git status\nsudo rm -rf /", want: false},
		{name: "trailing newline", cmd: "git status\n", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isSafeCommand(tt.cmd); got != tt.want {
				t.Errorf("isSafeCommand(%q) = %t, want %t", tt.cmd, got, tt.want)
			}
		})
	}
}
