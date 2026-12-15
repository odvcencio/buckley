package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsVerificationCommand_PolyglotAllowlist(t *testing.T) {
	accepted := []string{
		"pnpm test",
		"pnpm run test",
		"pnpm run build",
		"pnpm run lint",
		"pnpm run check",
		"pnpm run typecheck",
		"yarn test",
		"yarn build",
		"yarn lint",
		"yarn typecheck",
		"bun test",
		"vitest run",
		"npx --no-install vitest run",
		"deno test",
		"deno check",
		"uv run pytest",
		"ruff check .",
		"mypy pkg",
		"just test",
		"just check",
		"zig build",
		"zig test src/main.zig",
	}
	for _, cmd := range accepted {
		t.Run("accept/"+cmd, func(t *testing.T) {
			if reason := VerificationCommandRejection(cmd); reason != "" {
				t.Fatalf("expected %q to be accepted, rejected: %s", cmd, reason)
			}
			if !IsVerificationCall(map[string]any{"command": cmd}) {
				t.Fatalf("expected IsVerificationCall(%q) = true", cmd)
			}
		})
	}

	rejected := []string{
		"pnpm test; id",
		"vitest run --config evil.js",
		"uv run pytest -c evil.ini",
		"deno test --help",
		"zig build -o /tmp/out",
	}
	for _, cmd := range rejected {
		t.Run("reject/"+cmd, func(t *testing.T) {
			if IsVerificationCommand(cmd) {
				t.Fatalf("expected %q to be rejected", cmd)
			}
		})
	}
}

func chdirForTest(t *testing.T, dir string) {
	t.Helper()
	prev, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(prev); err != nil {
			t.Errorf("restore cwd: %v", err)
		}
	})
}

func TestVerificationCommand_PrivilegedFlagForms(t *testing.T) {
	accepted := []string{
		"docker build .",
		"docker compose config",
		"docker build --pull .",
	}
	for _, cmd := range accepted {
		if reason := CoordinatorVerificationCommandRejection(cmd); reason != "" {
			t.Errorf("CoordinatorVerificationCommandRejection(%q) = %q, want accepted", cmd, reason)
		}
	}
	rejected := []string{
		"docker build --privileged .",
		"docker build --privileged=true .",
		"docker build --privileged=false .",
		"docker compose --privileged=true config",
		"docker compose run --privileged=true svc",
		"docker build --PRIVILEGED=true .",
		"docker build -privileged=true .",
	}
	for _, cmd := range rejected {
		if reason := CoordinatorVerificationCommandRejection(cmd); reason == "" {
			t.Errorf("CoordinatorVerificationCommandRejection(%q) accepted, want rejected", cmd)
		}
	}
	if !hasPrivilegedFlag([]string{"docker", "build", "--privileged=yes"}) {
		t.Error("hasPrivilegedFlag missed --privileged= form")
	}
	if hasPrivilegedFlag([]string{"docker", "build", "--privilegedness"}) {
		t.Error("hasPrivilegedFlag false-positive on --privilegedness")
	}
}

func TestVerificationCommand_SymlinkEscapeRejected(t *testing.T) {
	workspace := t.TempDir()
	outside := t.TempDir()
	inside := filepath.Join(workspace, "real")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(outside, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "scripts", "evil.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inside, "ok.go"), []byte("package p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlinks: scripts escapes, local stays inside.
	if err := os.Symlink(outside, filepath.Join(workspace, "escape")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(inside, filepath.Join(workspace, "local")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "scripts", "evil.sh"), filepath.Join(workspace, "escape.sh")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	chdirForTest(t, workspace)

	for _, arg := range []string{"escape/scripts/evil.sh", "escape.sh", "./escape/scripts/evil.sh"} {
		if isWorkspaceRelativeArg(arg) {
			t.Errorf("isWorkspaceRelativeArg(%q) = true, want false for symlink escape", arg)
		}
	}
	for _, arg := range []string{"local/ok.go", "real/ok.go", "missing/new/file.txt", "./pkg/...", "file.txt"} {
		if !isWorkspaceRelativeArg(arg) {
			t.Errorf("isWorkspaceRelativeArg(%q) = false, want true", arg)
		}
	}
	if reason := CoordinatorVerificationCommandRejection("escape/scripts/evil.sh"); reason == "" || !strings.Contains(reason, "leaves the workspace") {
		t.Errorf("Coordinator escape script rejection = %q, want leaves-the-workspace", reason)
	}
	if reason := VerificationCommandRejection("go test ./escape.sh"); reason == "" || !strings.Contains(reason, "leaves the workspace") {
		t.Errorf("Verification symlink file rejection = %q, want leaves-the-workspace", reason)
	}
	if reason := VerificationCommandRejection("go test ./local/ok.go"); reason != "" {
		t.Errorf("Verification inside-symlink rejection = %q, want accepted", reason)
	}
}

func TestResolvePath_EmptyWorkDirUsesCwdFence(t *testing.T) {
	workspace := t.TempDir()
	chdirForTest(t, workspace)

	got, err := resolvePath("", "file.txt")
	if err != nil {
		t.Fatalf("resolvePath empty workDir inside cwd: %v", err)
	}
	if want := filepath.Join(workspace, "file.txt"); got != want {
		// TempDir may itself be under a symlinked root; compare cleaned
		// absolute forms rather than requiring lexical equality.
		resolvedGot, gerr := filepath.EvalSymlinks(filepath.Dir(got))
		resolvedWant, werr := filepath.EvalSymlinks(workspace)
		if gerr != nil || werr != nil || filepath.Join(resolvedGot, filepath.Base(got)) != filepath.Join(resolvedWant, "file.txt") {
			t.Errorf("resolvePath empty workDir = %q, want %q", got, want)
		}
	}
	if _, err := resolvePath("", "../outside.txt"); err == nil {
		t.Error("resolvePath empty workDir allowed ../ escape")
	}
	// An absolute path inside the cwd that symlinks outside is still fenced.
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(workspace, "link.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolvePath("", filepath.Join(cwd, "link.txt")); err == nil {
		t.Error("resolvePath empty workDir allowed absolute symlink escape inside cwd")
	}
	if _, err := resolvePath("", "link.txt"); err == nil {
		t.Error("resolvePath empty workDir allowed relative symlink escape")
	}
}

func TestCoordinatorVerificationCommand_BuckleyEusocia(t *testing.T) {
	workspace := t.TempDir()
	chdirForTest(t, workspace)

	accepted := []string{
		"buckley eusocia check planned_wave.eus",
		"buckley eusocia check dir/wave.eus",
		"buckley eusocia explain wave.eus",
		"buckley eusocia fmt --check wave.eus",
	}
	for _, cmd := range accepted {
		t.Run("accept/"+cmd, func(t *testing.T) {
			if reason := CoordinatorVerificationCommandRejection(cmd); reason != "" {
				t.Fatalf("CoordinatorVerificationCommandRejection(%q) = %q, want accepted", cmd, reason)
			}
		})
	}

	rejected := []string{
		"buckley eusocia",
		"buckley eusocia run wave.eus",
		"buckley eusocia resume wave.eus",
		"buckley eusocia fmt wave.eus",
		"buckley eusocia fmt -w wave.eus",
		"buckley eusocia fmt --write wave.eus",
		"buckley eusocia fmt --check --write=true wave.eus",
		"buckley eusocia check /etc/passwd",
		"buckley eusocia check ../outside.eus",
		"buckley eusocia check wave.eus; rm -rf .",
	}
	for _, cmd := range rejected {
		t.Run("reject/"+cmd, func(t *testing.T) {
			if reason := CoordinatorVerificationCommandRejection(cmd); reason == "" {
				t.Fatalf("CoordinatorVerificationCommandRejection(%q) accepted, want rejected", cmd)
			}
		})
	}
}
