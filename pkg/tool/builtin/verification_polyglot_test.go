package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerificationCommandRejection_QuotedPatterns(t *testing.T) {
	for _, tc := range []struct {
		name    string
		command string
		want    string
	}{
		{"separate quoted pattern", "go test ./scene -run 'TestA|TestB'", ""},
		{"attached quoted pattern", "go test ./scene -run='TestScene/(Init|Dispose)$'", ""},
		{"quoted keyword expression", "pytest -k 'render or shader'", ""},
		{"quoted node name pattern", "node --test --test-name-pattern 'webgpu|webgl2'", ""},
		{"double quotes", `go test ./scene -run "TestA|TestB"`, `"`},
		{"unquoted pipe", "go test ./scene -run TestA|TestB", `"|"`},
		{"substitution inside single quotes", "go test ./scene -run '$(echo hi)'", `"$"`},
		{"semicolon inside single quotes", "go test ./scene -run 'TestA;TestB'", `";"`},
		{"quoted absolute path", "go test '/tmp/x'", "absolute or leaves the workspace"},
		{"quoted parent path", "go test '../x'", "absolute or leaves the workspace"},
		{"quoted exec flag", "go test '-exec=true'", "can run another program"},
		{"unclosed single quote", "go test ./scene -run 'TestA|TestB", "unclosed single quote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := VerificationCommandRejection(tc.command)
			if tc.want == "" {
				if got != "" {
					t.Fatalf("VerificationCommandRejection(%q) = %q, want accepted", tc.command, got)
				}
				if !IsVerificationCommand(tc.command) {
					t.Fatalf("IsVerificationCommand(%q) = false, want true", tc.command)
				}
				return
			}
			if got == "" {
				t.Fatalf("VerificationCommandRejection(%q) accepted, want rejection containing %q", tc.command, tc.want)
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("VerificationCommandRejection(%q) = %q, want it to contain %q", tc.command, got, tc.want)
			}
			if IsVerificationCommand(tc.command) {
				t.Fatalf("IsVerificationCommand(%q) = true, want false", tc.command)
			}
		})
	}
}

func TestVerificationCommandRejection_NodeAndTypeScript(t *testing.T) {
	for _, tc := range []struct {
		name    string
		command string
		want    string
	}{
		{"node test without files", "node --test", ""},
		{"node test with file", "node --test src/renderer.test.mjs", ""},
		{"tsc noEmit", "tsc --noEmit", ""},
		{"tsc noEmit with project", "tsc -p tsconfig.renderer.json --noEmit", ""},
		{"npx tsc noEmit", "npx --no-install tsc --noEmit", ""},
		{"npm run typecheck", "npm run typecheck", ""},
		{"npm run check", "npm run check", ""},
		{"bare tsc", "tsc", "tsc must include --noEmit"},
		{"tsc outDir", "tsc --noEmit --outDir dist", "--outDir"},
		{"tsc watch", "tsc --noEmit -w", "-w"},
		{"npx tsc without no-install", "npx tsc --noEmit", "npx may be used only as npx --no-install tsc --noEmit"},
		{"node script", "node script.js", "node needs --test"},
		{"node eval", "node --test -e 'process.exit(0)'", "-e"},
		{"node import hook", "node --test --import ./hook.mjs", "--import"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := VerificationCommandRejection(tc.command)
			if tc.want == "" {
				if got != "" {
					t.Fatalf("VerificationCommandRejection(%q) = %q, want accepted", tc.command, got)
				}
				if !IsVerificationCommand(tc.command) {
					t.Fatalf("IsVerificationCommand(%q) = false, want true", tc.command)
				}
				return
			}
			if got == "" {
				t.Fatalf("VerificationCommandRejection(%q) accepted, want rejection containing %q", tc.command, tc.want)
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("VerificationCommandRejection(%q) = %q, want it to contain %q", tc.command, got, tc.want)
			}
			if IsVerificationCommand(tc.command) {
				t.Fatalf("IsVerificationCommand(%q) = true, want false", tc.command)
			}
		})
	}
}

func TestVerificationCommandRejection_LocalHeavyAndGoC(t *testing.T) {
	for _, tc := range []struct {
		name     string
		command  string
		accepted bool
	}{
		{"go -C separate", "go -C sdk test ./...", true},
		{"go -C attached", "go -C=./sdk vet ./...", true},
		{"local-heavy prefix", "local-heavy go test ./pkg/overlay", true},
		{"local-heavy class env", "LOCAL_HEAVY_CLASS=heavy local-heavy go test ./...", true},
		{"go test -c", "go test -c", false},
		{"go -C parent", "go -C ../outside test ./...", false},
		{"go -C absolute", "go -C /abs test ./...", false},
		{"class env without local-heavy", "LOCAL_HEAVY_CLASS=heavy go test ./...", false},
		{"bare local-heavy", "local-heavy", false},
		{"bad class env", "LOCAL_HEAVY_CLASS=bad;rm local-heavy go test ./...", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := VerificationCommandRejection(tc.command)
			if tc.accepted {
				if got != "" {
					t.Fatalf("VerificationCommandRejection(%q) = %q, want accepted", tc.command, got)
				}
				if !IsVerificationCommand(tc.command) {
					t.Fatalf("IsVerificationCommand(%q) = false, want true", tc.command)
				}
				return
			}
			if got == "" {
				t.Fatalf("VerificationCommandRejection(%q) accepted, want rejected", tc.command)
			}
			if IsVerificationCommand(tc.command) {
				t.Fatalf("IsVerificationCommand(%q) = true, want false", tc.command)
			}
		})
	}
}

func TestValidateVerificationWrapper(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wrapper string
		valid   bool
	}{
		{"empty", "", true},
		{"blank", "  ", true},
		{"local-heavy", "local-heavy", true},
		{"gpu class", "LOCAL_HEAVY_CLASS=gpu local-heavy", true},
		{"ci class", "LOCAL_HEAVY_CLASS=ci_1-a local-heavy", true},
		{"sh -c", "sh -c", false},
		{"nice", "nice -n 10", false},
		{"injected class", "LOCAL_HEAVY_CLASS=bad;x local-heavy", false},
		{"empty class", "LOCAL_HEAVY_CLASS= local-heavy", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateVerificationWrapper(tc.wrapper)
			if tc.valid && err != nil {
				t.Fatalf("ValidateVerificationWrapper(%q) = %v, want valid", tc.wrapper, err)
			}
			if !tc.valid && err == nil {
				t.Fatalf("ValidateVerificationWrapper(%q) = nil, want error", tc.wrapper)
			}
		})
	}
}

func TestCoordinatorVerificationCommandRejection(t *testing.T) {
	for _, tc := range []struct {
		name     string
		command  string
		accepted bool
	}{
		{"declared script", "./scripts/test.sh", true},
		{"script with args", "scripts/gate.sh --quick", true},
		{"sh script", "sh scripts/gate.sh", true},
		{"bash script", "bash tools/verify.sh", true},
		{"docker build", "docker build .", true},
		{"docker compose config", "docker compose -f compose.yml config", true},
		{"sh -c", "sh -c 'echo hi'", false},
		{"bash -lc", "bash -lc 'ls'", false},
		{"docker privileged", "docker build --privileged .", false},
		{"curl", "curl https://example.com", false},
		{"parent escape", "../escape.sh", false},
		{"true", "true", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CoordinatorVerificationCommandRejection(tc.command)
			if tc.accepted && got != "" {
				t.Fatalf("CoordinatorVerificationCommandRejection(%q) = %q, want accepted", tc.command, got)
			}
			if !tc.accepted && got == "" {
				t.Fatalf("CoordinatorVerificationCommandRejection(%q) accepted, want rejected", tc.command)
			}
		})
	}
}

func TestWorkspaceVerificationTool_DeclaredCommandAndWrapper(t *testing.T) {
	wsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wsDir, "scripts"), 0o755); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "scripts", "test.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write scripts/test.sh: %v", err)
	}

	t.Setenv("BUCKLEY_VERIFICATION_WRAPPER", "local-heavy")
	shell := &ShellCommandTool{}
	shell.SetWorkDir(wsDir)
	vt := NewWorkspaceVerificationTool(shell)

	if vt.AcceptsCommand("./scripts/test.sh") {
		t.Fatalf("AcceptsCommand before SetDeclaredCommand = true, want false")
	}
	vt.SetDeclaredCommand("./scripts/test.sh")
	if !vt.AcceptsCommand("./scripts/test.sh") {
		t.Fatalf("AcceptsCommand after SetDeclaredCommand = false, want true")
	}
	if vt.AcceptsCommand("./scripts/other.sh") {
		t.Fatalf("AcceptsCommand(./scripts/other.sh) = true, want false")
	}

	if err := vt.SetWrapper("bad wrapper"); err == nil {
		t.Fatalf("SetWrapper(bad wrapper) = nil, want error")
	}
	vt.mu.RLock()
	wrapper := vt.wrapper
	vt.mu.RUnlock()
	if wrapper != "local-heavy" {
		t.Fatalf("wrapper after rejected SetWrapper = %q, want %q", wrapper, "local-heavy")
	}

	// Assert wrapper rewriting directly: executing via the login shell
	// would depend on the machine's PATH/profile and a real local-heavy.
	if got := vt.wrappedCommand("./scripts/test.sh"); got != "local-heavy ./scripts/test.sh" {
		t.Fatalf("wrappedCommand(./scripts/test.sh) = %q, want %q", got, "local-heavy ./scripts/test.sh")
	}
	if got := vt.wrappedCommand("local-heavy go test ./pkg/overlay"); got != "local-heavy go test ./pkg/overlay" {
		t.Fatalf("wrappedCommand(local-heavy go test ./pkg/overlay) = %q, want %q", got, "local-heavy go test ./pkg/overlay")
	}

	if err := vt.SetWrapper(""); err != nil {
		t.Fatalf("SetWrapper empty: %v", err)
	}
	params := map[string]any{"command": "./scripts/test.sh"}
	result, err := vt.ExecuteWithContext(context.Background(), params)
	if err != nil {
		t.Fatalf("ExecuteWithContext(./scripts/test.sh): %v", err)
	}
	if result == nil || !result.Success {
		t.Fatalf("ExecuteWithContext(./scripts/test.sh) result = %+v, want success", result)
	}
	if params["command"] != "./scripts/test.sh" {
		t.Fatalf("params mutated: command = %v, want unmutated ./scripts/test.sh", params["command"])
	}
}
