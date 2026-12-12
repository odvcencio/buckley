package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/subagent"
)

func TestLargeTaskStdin_LargeTaskUsesSentinel(t *testing.T) {
	task := strings.Repeat("héllo 🌍 ", 3000)
	args, stdin := largeTaskStdin([]string{"agent", "run", "worker", task}, task)
	if stdin == nil {
		t.Fatal("expected stdin reader")
	}
	if _, ok := subagent.ParseChildTaskSentinel(args[len(args)-1]); !ok {
		t.Fatalf("last arg is not sentinel: %q", args[len(args)-1])
	}
	got, err := subagent.ResolveChildTaskFromStdin(args[len(args)-1], subagent.ChildTaskStdinMarker, stdin)
	if err != nil {
		t.Fatal(err)
	}
	if got != task {
		t.Fatal("resolved task mismatch")
	}
}

func TestBuckleySubagentRunner_RunCapturedLargeTaskStdin_NamedAndGeneric(t *testing.T) {
	task := strings.Repeat("héllo 🌍 ", 15000)
	if len(task) != 180000 {
		t.Fatalf("task bytes = %d, want 180000", len(task))
	}
	for _, tc := range []struct {
		name  string
		agent string
	}{
		{name: "named", agent: "worker"},
		{name: "generic", agent: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			script := filepath.Join(root, "child.sh")
			source := "#!/bin/sh\n" +
				"for a in \"$@\"; do last=\"$a\"; done\n" +
				"printf %s \"$last\" > argv-last.txt\n" +
				"printf %s \"$3\" > arg3.txt\n" +
				"cat > stdin.txt\n" +
				"printf %s \"$BUCKLEY_CHILD_USAGE_PATH\" > usage-path.txt\n" +
				"printf '%s' '{\"input_tokens\":123,\"output_tokens\":45,\"total_tokens\":168}' > \"$BUCKLEY_CHILD_USAGE_PATH\"\n" +
				"printf 'worker answer\\n'\n"
			if err := os.WriteFile(script, []byte(source), 0o700); err != nil {
				t.Fatal(err)
			}
			runner := &buckleySubagentRunner{command: script, workDir: root}
			capture, err := runner.RunCaptured(context.Background(), subagent.Request{Agent: tc.agent, Task: task}, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Remove(capture.SpoolPath) })
			argvLast, err := os.ReadFile(filepath.Join(root, "argv-last.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if want := subagent.ChildTaskSentinel(task); string(argvLast) != want {
				t.Fatalf("last argv = %q, want sentinel %q", argvLast, want)
			}
			stdinData, err := os.ReadFile(filepath.Join(root, "stdin.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if string(stdinData) != task {
				t.Fatalf("stdin bytes = %d, want exact task of %d bytes", len(stdinData), len(task))
			}
			if capture.Answer == nil || *capture.Answer != "worker answer\n" {
				t.Fatalf("answer = %v, want worker answer", capture.Answer)
			}
			if usage := capture.Usage; usage == nil || usage.InputTokens != 123 || usage.OutputTokens != 45 {
				t.Fatalf("unexpected usage %+v", usage)
			}
			usagePathData, err := os.ReadFile(filepath.Join(root, "usage-path.txt"))
			if err != nil {
				t.Fatal(err)
			}
			usagePath := string(usagePathData)
			if usagePath == "" {
				t.Fatal("empty usage path")
			}
			if _, err := os.Stat(usagePath); !os.IsNotExist(err) {
				t.Fatalf("usage path %q still exists or err = %v, want cleaned up", usagePath, err)
			}
			if tc.agent == "" {
				arg3, err := os.ReadFile(filepath.Join(root, "arg3.txt"))
				if err != nil {
					t.Fatal(err)
				}
				profilePath := string(arg3)
				if profilePath == "" || filepath.Dir(profilePath) == root {
					t.Fatalf("generic profile path = %q", profilePath)
				}
				if _, err := os.Stat(profilePath); !os.IsNotExist(err) {
					t.Fatalf("generic profile path %q still exists or err = %v, want cleaned up", profilePath, err)
				}
			}
		})
	}
}

func TestLargeTaskStdin_SmallTaskUnchanged(t *testing.T) {
	args, stdin := largeTaskStdin([]string{"agent", "run", "worker", "hello"}, "hello")
	if stdin != nil {
		t.Fatal("expected nil stdin")
	}
	if args[len(args)-1] != "hello" {
		t.Fatalf("last arg changed: %q", args[len(args)-1])
	}
}
