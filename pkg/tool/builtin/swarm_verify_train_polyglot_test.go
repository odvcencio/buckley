package builtin

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/overlay"
)

func runPolyglotTrainTickets(t *testing.T, train *swarmVerifyTrain, tickets []struct{ cmd, path string }) []bool {
	t.Helper()
	var wg sync.WaitGroup
	rode := make([]bool, len(tickets))
	for i, ticket := range tickets {
		wg.Add(1)
		go func(i int, ticket struct{ cmd, path string }) {
			defer wg.Done()
			_, rode[i] = train.Submit(context.Background(), ticket.cmd, []overlay.FileChange{{RelPath: ticket.path}})
		}(i, ticket)
	}
	wg.Wait()
	return rode
}

func TestSwarmVerifyTrainPolyglotCoalescesExplicitTestTargets(t *testing.T) {
	train := newSwarmVerifyTrain(t.TempDir(), "", make(chan struct{}, 2), 4)
	train.window = 30 * time.Millisecond
	var mu sync.Mutex
	var commands []string
	train.execCombined = func(_ context.Context, command string, _ []overlay.FileChange) (string, int, error) {
		mu.Lock()
		commands = append(commands, command)
		mu.Unlock()
		return "ok", 0, nil
	}
	tickets := []struct{ cmd, path string }{
		{"pytest z_test.py", "py/z.py"}, {"pytest a_test.py", "py/a.py"},
		{"uv run pytest z_test.py", "uv/z.py"}, {"uv run pytest a_test.py", "uv/a.py"},
		{"vitest run z.test.ts", "vitest/z.ts"}, {"vitest run a.test.ts", "vitest/a.ts"},
		{"npx vitest run z.test.ts", "npx/z.ts"}, {"npx vitest run a.test.ts", "npx/a.ts"},
		{"pnpm exec vitest run z.test.ts", "pnpm/z.ts"}, {"pnpm exec vitest run a.test.ts", "pnpm/a.ts"},
		{"bunx vitest run z.test.ts", "bunx/z.ts"}, {"bunx vitest run a.test.ts", "bunx/a.ts"},
		{"bun test z.test.ts", "bun/z.ts"}, {"bun test a.test.ts", "bun/a.ts"},
	}
	for i, rode := range runPolyglotTrainTickets(t, train, tickets) {
		if !rode {
			t.Errorf("ticket %q was not coalesced", tickets[i].cmd)
		}
	}
	sort.Strings(commands)
	if len(commands) != 7 {
		t.Fatalf("commands = %q, want one batch per runner", commands)
	}
	for _, want := range []string{
		"pytest a_test.py z_test.py", "uv run pytest a_test.py z_test.py",
		"vitest run a.test.ts z.test.ts", "npx vitest run a.test.ts z.test.ts",
		"pnpm exec vitest run a.test.ts z.test.ts", "bunx vitest run a.test.ts z.test.ts",
		"bun test a.test.ts z.test.ts",
	} {
		found := false
		for _, command := range commands {
			found = found || command == want
		}
		if !found {
			t.Errorf("commands %q missing sorted merged command %q", commands, want)
		}
	}
}

func TestSwarmVerifyTrainPolyglotSeparatesRunnersAndFlags(t *testing.T) {
	train := newSwarmVerifyTrain(t.TempDir(), "", make(chan struct{}, 2), 4)
	train.window = 30 * time.Millisecond
	var mu sync.Mutex
	var commands []string
	train.execCombined = func(_ context.Context, command string, _ []overlay.FileChange) (string, int, error) {
		mu.Lock()
		commands = append(commands, command)
		mu.Unlock()
		return "ok", 0, nil
	}
	tickets := []struct{ cmd, path string }{
		{"pytest a_test.py", "a/1.py"}, {"pytest b_test.py", "b/1.py"},
		{"uv run pytest c_test.py", "c/1.py"}, {"uv run pytest d_test.py", "d/1.py"},
		{"pytest -q e_test.py", "e/1.py"}, {"pytest -q f_test.py", "f/1.py"},
	}
	for i, rode := range runPolyglotTrainTickets(t, train, tickets) {
		if !rode {
			t.Errorf("ticket %q was not coalesced", tickets[i].cmd)
		}
	}
	if len(commands) != 3 {
		t.Fatalf("commands = %q, want three distinct buckets", commands)
	}
	for _, command := range commands {
		if strings.Contains(command, "a_test.py") && (strings.Contains(command, "c_test.py") || strings.Contains(command, "e_test.py")) {
			t.Errorf("cross-merged runners or flags: %q", command)
		}
	}
}

func TestSwarmVerifyTrainPolyglotUnsafeAndBroadCommandsFallBackSolo(t *testing.T) {
	cases := []struct{ cmd, path string }{
		{"pytest -k expression a_test.py", "a.py"},
		{"vitest run -t expression a.test.ts", "b.ts"},
		{"pytest", "c.py"},
		{"vitest run", "d.ts"},
	}
	train := newSwarmVerifyTrain(t.TempDir(), "", make(chan struct{}, 2), 4)
	train.window = 25 * time.Millisecond
	train.execCombined = func(_ context.Context, command string, _ []overlay.FileChange) (string, int, error) {
		t.Errorf("unsafe command was combined: %q", command)
		return "", 0, nil
	}
	for i, rode := range runPolyglotTrainTickets(t, train, cases) {
		if rode {
			t.Errorf("unsafe/broad ticket %q rode the train", cases[i].cmd)
		}
	}
}

func TestSwarmVerifyTrainPolyglotOverlappingPathsAndFailedMergeFallBackSolo(t *testing.T) {
	t.Run("overlap", func(t *testing.T) {
		train := newSwarmVerifyTrain(t.TempDir(), "", make(chan struct{}, 2), 4)
		train.window = 25 * time.Millisecond
		train.execCombined = func(_ context.Context, command string, _ []overlay.FileChange) (string, int, error) {
			t.Errorf("overlapping changes were combined: %q", command)
			return "", 0, nil
		}
		tickets := []struct{ cmd, path string }{{"pytest a_test.py", "shared.py"}, {"pytest b_test.py", "shared.py"}}
		for i, rode := range runPolyglotTrainTickets(t, train, tickets) {
			if rode {
				t.Errorf("overlapping ticket %d rode the train", i)
			}
		}
	})
	t.Run("nonzero", func(t *testing.T) {
		train := newSwarmVerifyTrain(t.TempDir(), "", make(chan struct{}, 2), 4)
		train.window = 25 * time.Millisecond
		var mu sync.Mutex
		calls := 0
		train.execCombined = func(_ context.Context, _ string, _ []overlay.FileChange) (string, int, error) {
			mu.Lock()
			calls++
			mu.Unlock()
			return "FAIL", 1, errors.New("failed")
		}
		tickets := []struct{ cmd, path string }{{"vitest run a.test.ts", "a.ts"}, {"vitest run b.test.ts", "b.ts"}}
		for i, rode := range runPolyglotTrainTickets(t, train, tickets) {
			if rode {
				t.Errorf("failed polyglot ticket %d rode the train", i)
			}
		}
		if calls != 1 {
			t.Fatalf("combined calls = %d, want one failed attempt", calls)
		}
		if stats := train.Stats(); stats["fallback_runs"] != 1 {
			t.Errorf("stats = %v, want one fallback", stats)
		}
	})
}

func TestSwarmVerifyTrainPolyglotParserRejectsShellSyntax(t *testing.T) {
	for _, command := range []string{"pytest a_test.py; echo bad", "vitest run -t 'some pattern' a.test.ts"} {
		if _, ok := parseVerificationTrainCmd(command); ok {
			t.Errorf("parseVerificationTrainCmd(%q) unexpectedly accepted", command)
		}
	}
}
