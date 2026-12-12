package builtin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsVerificationCommand_WasmTarget(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    bool
	}{
		{name: "js wasm", command: "GOOS=js GOARCH=wasm go test ./...", want: true},
		{name: "wasm wasip1 reversed", command: "GOARCH=wasm GOOS=wasip1 go build ./...", want: true},
		{name: "env wrappers", command: "env GOOS=js env GOARCH=wasm go vet ./...", want: true},
		{name: "env single", command: "env GOOS=wasip1 GOARCH=wasm go test ./pkg/...", want: true},
		{name: "with cgo and nice", command: "GOOS=js GOARCH=wasm CGO_ENABLED=0 nice -n 10 go test ./...", want: true},
		{name: "nice then env", command: "nice -n 10 env GOOS=js GOARCH=wasm go test ./...", want: true},
		{name: "bare after nice rejected", command: "nice -n 10 GOOS=js GOARCH=wasm go test ./...", want: false},
		{name: "missing goarch", command: "GOOS=js go test ./...", want: false},
		{name: "missing goos", command: "GOARCH=wasm go test ./...", want: false},
		{name: "duplicate goos", command: "GOOS=js GOOS=wasip1 GOARCH=wasm go test ./...", want: false},
		{name: "duplicate goarch", command: "GOOS=js GOARCH=wasm GOARCH=wasm go test ./...", want: false},
		{name: "unsupported goos", command: "GOOS=linux GOARCH=wasm go test ./...", want: false},
		{name: "unsupported goarch", command: "GOOS=js GOARCH=amd64 go test ./...", want: false},
		{name: "non go tool", command: "GOOS=js GOARCH=wasm npm test", want: false},
		{name: "non go make", command: "GOOS=js GOARCH=wasm make test", want: false},
		{name: "exec still rejected", command: "GOOS=js GOARCH=wasm go test -exec=echo ./...", want: false},
		{name: "output still rejected", command: "GOOS=js GOARCH=wasm go build -o out ./...", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsVerificationCommand(tt.command); got != tt.want {
				t.Errorf("IsVerificationCommand(%q) = %v, want %v (rejection: %q)", tt.command, got, tt.want, VerificationCommandRejection(tt.command))
			}
		})
	}
}

func TestVerificationCommand_WasmTargetMessages(t *testing.T) {
	if !strings.Contains(VerificationCommandHelp(), "GOOS=js or GOOS=wasip1") || !strings.Contains(VerificationCommandHelp(), "GOARCH=wasm") {
		t.Errorf("help does not describe wasm target: %q", VerificationCommandHelp())
	}
	if got := VerificationCommandRejection("GOOS=js go test ./..."); !strings.Contains(got, "GOARCH=wasm") {
		t.Errorf("missing-pair rejection = %q", got)
	}
	if got := VerificationCommandRejection("GOOS=js GOARCH=wasm npm test"); !strings.Contains(got, "only for go commands") {
		t.Errorf("non-go rejection = %q", got)
	}
}

func TestWorkspaceVerificationTool_WasmTarget(t *testing.T) {
	_, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go unavailable")
	}
	root := t.TempDir()
	files := map[string]string{
		"go.mod":              "module wasmverify\n\ngo 1.22\n",
		"wasmverify.go":       "package wasmverify\n\nfunc Tiny() int { return tinyValue() }\n",
		"platform_js_wasm.go": "package wasmverify\n\nfunc tinyValue() int { return 42 }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOWORK", "off")
	shell := &ShellCommandTool{}
	shell.SetWorkDir(root)
	tool := NewWorkspaceVerificationTool(shell)
	result, err := tool.ExecuteWithContext(context.Background(), map[string]any{"command": "GOOS=js GOARCH=wasm go build ./..."})
	if err != nil {
		t.Fatalf("ExecuteWithContext error: %v", err)
	}
	if !result.Success {
		t.Fatalf("wasm build failed: %+v", result)
	}
}
