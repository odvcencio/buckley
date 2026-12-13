package builtin

import (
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
