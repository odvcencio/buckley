package builtin

import "testing"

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
