package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/reviewsandbox"
)

type fakeReviewVerifier struct {
	result  reviewsandbox.Result
	request reviewsandbox.Request
	ctx     context.Context
	calls   int
}

func (f *fakeReviewVerifier) Verify(ctx context.Context, request reviewsandbox.Request) reviewsandbox.Result {
	f.calls++
	f.ctx = ctx
	f.request = request
	return f.result
}

func TestRunVerificationToolSuccessRequiresPassAndZeroExit(t *testing.T) {
	cases := []struct {
		name     string
		status   reviewsandbox.Status
		exitCode int
		want     bool
	}{
		{"pass", reviewsandbox.StatusPass, 0, true},
		{"pass with nonzero exit", reviewsandbox.StatusPass, 1, false},
		{"fail", reviewsandbox.StatusFail, 1, false},
		{"unavailable", reviewsandbox.StatusUnavailable, -1, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			tool, err := NewRunVerificationToolWithSource(t.TempDir(), "")
			if err != nil {
				t.Fatal(err)
			}
			fake := &fakeReviewVerifier{result: reviewsandbox.Result{
				Kind:     reviewsandbox.KindTest,
				Language: reviewsandbox.LanguageGo,
				Path:     "pkg/tool",
				Pattern:  "TestFocused",
				Command:  "/usr/local/go/bin/go",
				Argv:     []string{"/usr/local/go/bin/go", "test", "."},
				ExitCode: test.exitCode,
				Status:   test.status,
				// CONFIRMED_FAIL requires attributable output; a silent
				// failure is INCONCLUSIVE by design.
				Stderr: "FAIL: TestFocused",
			}}
			tool.verifier = fake
			result, err := tool.Execute(map[string]any{
				"kind":     "test",
				"language": "go",
				"path":     "pkg/tool",
				"pattern":  "TestFocused",
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Success != test.want {
				t.Fatalf("Success = %v, want %v; result=%#v", result.Success, test.want, result)
			}
			for key, want := range map[string]any{
				"kind":      "test",
				"path":      "pkg/tool",
				"pattern":   "TestFocused",
				"exit_code": test.exitCode,
				"status":    string(test.status),
			} {
				if got := result.Data[key]; got != want {
					t.Fatalf("Data[%q] = %#v, want %#v", key, got, want)
				}
			}
			wantEvidence := "INCONCLUSIVE"
			if test.status == reviewsandbox.StatusPass && test.exitCode == 0 {
				wantEvidence = "CONFIRMED_PASS"
			} else if test.status == reviewsandbox.StatusFail {
				wantEvidence = "CONFIRMED_FAIL"
			}
			if got := result.Data["evidence"]; got != wantEvidence {
				t.Fatalf("Data[evidence] = %#v, want %q", got, wantEvidence)
			}
			wantProofs := 0
			if test.status == reviewsandbox.StatusPass && test.exitCode == 0 {
				wantProofs = 2
			}
			if got, ok := result.Data["proves"].([]string); !ok || len(got) != wantProofs {
				t.Fatalf("Data[proves] = %#v, want %d entries", result.Data["proves"], wantProofs)
			}
			if got, ok := result.Data["argv"].([]string); !ok || len(got) == 0 {
				t.Fatalf("trusted argv missing: %#v", result.Data["argv"])
			}
		})
	}
}

func TestRunVerificationToolNoTestFilesIsBuildOnlyPass(t *testing.T) {
	tool, err := NewRunVerificationToolWithSource(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	tool.verifier = &fakeReviewVerifier{result: reviewsandbox.Result{
		Kind:        reviewsandbox.KindTest,
		Language:    reviewsandbox.LanguageGo,
		Path:        "pkg/version",
		Command:     "/usr/local/go/bin/go",
		Argv:        []string{"/usr/local/go/bin/go", "test", "."},
		ExitCode:    0,
		Status:      reviewsandbox.StatusPass,
		Stdout:      "? m31labs.dev/buckley/pkg/version [no test files]",
		NoTestFiles: true,
	}}

	result, err := tool.Execute(map[string]any{
		"kind":     "test",
		"language": "go",
		"path":     "pkg/version",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success || result.Data["evidence"] != "CONFIRMED_PASS" || result.Data["no_test_files"] != true {
		t.Fatalf("no-test verification = %#v", result)
	}
	proofs, ok := result.Data["proves"].([]string)
	if !ok || len(proofs) != 1 || proofs[0] != "build" {
		t.Fatalf("no-test proofs = %#v, want build only", result.Data["proves"])
	}
}

func TestRunVerificationToolNodeNoTestScriptIsTypedNotApplicable(t *testing.T) {
	tool, err := NewRunVerificationToolWithSource(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	tool.verifier = &fakeReviewVerifier{result: reviewsandbox.Result{
		Kind:         reviewsandbox.KindTest,
		Language:     reviewsandbox.LanguageNode,
		Path:         "docs",
		Argv:         []string{},
		ExitCode:     -1,
		Status:       reviewsandbox.StatusNotApplicable,
		NoTestScript: true,
	}}

	result, err := tool.Execute(map[string]any{
		"kind":     "test",
		"language": "node",
		"path":     "docs/.vitepress",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success || result.Data["status"] != "NOT_APPLICABLE" || result.Data["evidence"] != "NO_TEST_GATE" || result.Data["no_test_script"] != true {
		t.Fatalf("no-test-script evidence = %#v", result)
	}
	if result.Data["command"] != "" || result.Data["exit_code"] != -1 {
		t.Fatalf("no-test-script evidence claimed a process launch: %#v", result.Data)
	}
	argv, argvOK := result.Data["argv"].([]string)
	proofs, proofsOK := result.Data["proves"].([]string)
	if !argvOK || len(argv) != 0 || !proofsOK || len(proofs) != 1 || proofs[0] != "test-policy" {
		t.Fatalf("no-test-script argv/proofs = %#v / %#v", result.Data["argv"], result.Data["proves"])
	}
}

func TestRunVerificationToolClampsRequestedTimeoutToReviewPlan(t *testing.T) {
	tool, err := NewRunVerificationToolWithSource(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	tool.SetTimeoutLimit(90 * time.Second)
	fake := &fakeReviewVerifier{result: reviewsandbox.Result{
		Kind:     reviewsandbox.KindTest,
		Language: reviewsandbox.LanguageGo,
		Path:     ".",
		ExitCode: 0,
		Status:   reviewsandbox.StatusPass,
	}}
	tool.verifier = fake

	result, err := tool.Execute(map[string]any{
		"kind":            "test",
		"language":        "go",
		"timeout_seconds": 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success {
		t.Fatalf("clamped verification failed: %#v", result)
	}
	if fake.request.Timeout != 90*time.Second {
		t.Fatalf("verification timeout = %s, want 90s", fake.request.Timeout)
	}
	parameters := tool.Parameters()
	if got := parameters.Properties["timeout_seconds"].Default; got != 90 {
		t.Fatalf("schema default timeout = %v, want 90", got)
	}
}

func TestRunVerificationToolUsesCallerContextAndSealedRoot(t *testing.T) {
	root := t.TempDir()
	sourceRoot := t.TempDir()
	tool, err := NewRunVerificationToolWithSource(root, sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeReviewVerifier{result: reviewsandbox.Result{
		Kind:     reviewsandbox.KindBuild,
		Language: reviewsandbox.LanguageGo,
		Path:     ".",
		ExitCode: -1,
		Status:   reviewsandbox.StatusUnavailable,
	}}
	tool.verifier = fake
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := tool.ExecuteWithContext(ctx, map[string]any{"kind": "build", "language": "go"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Success {
		t.Fatal("cancelled verification reported success")
	}
	if fake.ctx != ctx || fake.ctx.Err() != context.Canceled {
		t.Fatalf("verifier did not receive caller context: %#v", fake.ctx)
	}
	if fake.request.SnapshotRoot != tool.snapshotRoot || fake.request.SnapshotRoot == "" {
		t.Fatalf("verifier was not bound to sealed snapshot: %#v", fake.request)
	}
	if fake.request.SourceRoot != tool.sourceRoot || fake.request.SourceRoot != sourceRoot {
		t.Fatalf("verifier was not bound to internal source root: %#v", fake.request)
	}
	if _, exposed := tool.Parameters().Properties["source_root"]; exposed {
		t.Fatal("host-owned source root was exposed in model-controlled parameters")
	}
}

func TestNewRunVerificationToolRejectsInvalidSnapshot(t *testing.T) {
	if _, err := NewRunVerificationToolWithSource("", ""); err == nil {
		t.Fatal("empty snapshot root was accepted")
	}
	if _, err := NewRunVerificationToolWithSource(t.TempDir()+"/missing", ""); err == nil {
		t.Fatal("missing snapshot root was accepted")
	}
}

// TestRunVerificationToolCurrentDocsBuild exercises the production sealed tool
// against this checkout's real offline Node install. It is opt-in because it
// requires an installed Codex OS sandbox and the developer's docs/node_modules.
func TestRunVerificationToolCurrentDocsBuild(t *testing.T) {
	if os.Getenv("BUCKLEY_TEST_CODEX_SANDBOX") != "1" {
		t.Skip("set BUCKLEY_TEST_CODEX_SANDBOX=1 to exercise the current docs build")
	}
	repositoryRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(repositoryRoot, "docs", "package.json"),
		filepath.Join(repositoryRoot, "docs", "package-lock.json"),
		filepath.Join(repositoryRoot, "docs", "node_modules", ".package-lock.json"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Skipf("current docs offline install is unavailable: %v", err)
		}
	}
	snapshotRoot := t.TempDir()
	if err := copyDocsSnapshotForVerification(filepath.Join(repositoryRoot, "docs"), filepath.Join(snapshotRoot, "docs")); err != nil {
		t.Fatal(err)
	}
	command := strings.TrimSpace(os.Getenv("BUCKLEY_TEST_CODEX_COMMAND"))
	tool, err := NewRunVerificationToolWithSource(snapshotRoot, repositoryRoot, command)
	if err != nil {
		t.Fatal(err)
	}
	defer tool.Close()
	result, err := tool.Execute(map[string]any{"kind": "build", "language": "node", "path": "docs/.vitepress", "timeout_seconds": 300})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success {
		t.Fatalf("sealed docs build = %#v", result)
	}
}

func copyDocsSnapshotForVerification(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if relative == "node_modules" && entry.IsDir() {
			return filepath.SkipDir
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o644)
	})
}

func TestRunVerificationToolRejectsHostTestRequiredInDocker(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(`
- Do not run repo-wide `+"`go test ./...`"+` on the host.
- Focused package/unit tests inside Docker, scoped with `+"`-run`"+` whenever possible.
`), 0o644); err != nil {
		t.Fatal(err)
	}
	tool, err := NewRunVerificationToolWithSource(root, "")
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeReviewVerifier{result: reviewsandbox.Result{
		Kind:     reviewsandbox.KindTest,
		Language: reviewsandbox.LanguageGo,
		Status:   reviewsandbox.StatusPass,
		ExitCode: 0,
	}}
	tool.verifier = fake

	result, err := tool.Execute(map[string]any{
		"kind":     "test",
		"language": "go",
		"path":     ".",
		"pattern":  "TestMergeStacks|TestFaithful",
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls != 0 {
		t.Fatalf("forbidden host test reached verifier %d times", fake.calls)
	}
	if result.Success || result.Data["status"] != string(reviewsandbox.StatusUnavailable) ||
		result.Data["evidence"] != "INCONCLUSIVE" {
		t.Fatalf("policy rejection = %#v", result)
	}
	if !strings.Contains(result.Error, "Docker") || !strings.Contains(result.Error, "not started") {
		t.Fatalf("policy rejection error = %q", result.Error)
	}
}

func TestRunVerificationToolAbridgedFailureKeepsOutputTails(t *testing.T) {
	tool, err := NewRunVerificationToolWithSource(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeReviewVerifier{result: reviewsandbox.Result{
		Kind:     reviewsandbox.KindTest,
		Language: reviewsandbox.LanguageGo,
		Path:     "cmd/buckley",
		Command:  "go",
		ExitCode: 1,
		Status:   reviewsandbox.StatusFail,
		Stdout:   strings.Repeat("noise line\n", 900),
		Stderr:   strings.Repeat("x", 6_000) + "\nFAIL: TestSomething assertion mismatch",
	}}
	tool.verifier = fake
	result, err := tool.Execute(map[string]any{
		"kind":     "test",
		"language": "go",
		"path":     "cmd/buckley",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.ShouldAbridge {
		t.Fatalf("large output result = %#v, want abridged", result)
	}
	tail, _ := result.DisplayData["stderr_tail"].(string)
	if !strings.Contains(tail, "FAIL: TestSomething assertion mismatch") {
		t.Fatalf("stderr_tail = %q, want the failure summary retained", tail)
	}
	if len(tail) > verificationTailBytes+8 {
		t.Fatalf("stderr_tail is %d bytes, want bounded", len(tail))
	}
	if result.DisplayData["evidence"] != "CONFIRMED_FAIL" {
		t.Fatalf("evidence = %v, want CONFIRMED_FAIL with attributable output", result.DisplayData["evidence"])
	}
}

func TestRunVerificationToolSilentFailureIsInconclusive(t *testing.T) {
	tool, err := NewRunVerificationToolWithSource(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeReviewVerifier{result: reviewsandbox.Result{
		Kind:     reviewsandbox.KindTest,
		Language: reviewsandbox.LanguageGo,
		Path:     "cmd/buckley",
		Command:  "go",
		ExitCode: 1,
		Status:   reviewsandbox.StatusFail,
	}}
	tool.verifier = fake
	result, err := tool.Execute(map[string]any{
		"kind":     "test",
		"language": "go",
		"path":     "cmd/buckley",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Data["evidence"] != "INCONCLUSIVE" {
		t.Fatalf("evidence = %v, want INCONCLUSIVE for a failure with no captured output", result.Data["evidence"])
	}
}

// TestRunVerificationToolGoToolchainMismatchIsInconclusive covers a real
// harness incident: GOTOOLCHAIN=local pins the sandbox's own Go toolchain,
// and a generated module can legitimately declare a `go` directive newer
// than that pinned version. The resulting failure ("go.mod requires go >=
// 1.26.4 (running go 1.26.0; GOTOOLCHAIN=local)") is an environment fault,
// not evidence the change is broken, and must not be graded CONFIRMED_FAIL
// -- that produced a false PASS-vs-FAIL parity mismatch downstream.
func TestRunVerificationToolGoToolchainMismatchIsInconclusive(t *testing.T) {
	tool, err := NewRunVerificationToolWithSource(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeReviewVerifier{result: reviewsandbox.Result{
		Kind:     reviewsandbox.KindTest,
		Language: reviewsandbox.LanguageGo,
		Path:     ".",
		Command:  "go",
		ExitCode: 1,
		Status:   reviewsandbox.StatusFail,
		Stderr:   "go: go.mod requires go >= 1.26.4 (running go 1.26.0; GOTOOLCHAIN=local)\n",
	}}
	tool.verifier = fake
	result, err := tool.Execute(map[string]any{
		"kind":     "test",
		"language": "go",
		"path":     ".",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Data["evidence"] != "INCONCLUSIVE" {
		t.Fatalf("evidence = %v, want INCONCLUSIVE for a GOTOOLCHAIN=local module-version mismatch", result.Data["evidence"])
	}
}

// TestRunVerificationToolRealBuildFailureStaysConfirmed guards against the
// toolchain-mismatch carve-out swallowing genuine failures: an ordinary
// compile error with real output must still grade CONFIRMED_FAIL.
func TestRunVerificationToolRealBuildFailureStaysConfirmed(t *testing.T) {
	tool, err := NewRunVerificationToolWithSource(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeReviewVerifier{result: reviewsandbox.Result{
		Kind:     reviewsandbox.KindTest,
		Language: reviewsandbox.LanguageGo,
		Path:     "cmd/buckley",
		Command:  "go",
		ExitCode: 2,
		Status:   reviewsandbox.StatusFail,
		Stderr:   "cmd/buckley/main.go:10:2: undefined: someUndefinedFunc\n",
	}}
	tool.verifier = fake
	result, err := tool.Execute(map[string]any{
		"kind":     "test",
		"language": "go",
		"path":     "cmd/buckley",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Data["evidence"] != "CONFIRMED_FAIL" {
		t.Fatalf("evidence = %v, want CONFIRMED_FAIL for a real compile failure", result.Data["evidence"])
	}
}

// TestBuildVerificationToolResultMatchesDirectExecution guards the shared
// grading path a batched remote evidence collector uses: a
// reviewsandbox.Result built outside a direct run_verification tool call
// (for example one package's outcome parsed from a batched `go test -json`
// stream, which lands in Stdout rather than Stderr) must grade identically
// to the same Result surfacing through ExecuteWithContext, including the
// GOTOOLCHAIN=local inconclusive carve-out.
func TestBuildVerificationToolResultMatchesDirectExecution(t *testing.T) {
	verification := reviewsandbox.Result{
		Kind:     reviewsandbox.KindTest,
		Language: reviewsandbox.LanguageGo,
		Path:     "pkg/example",
		Command:  "go",
		ExitCode: 1,
		Status:   reviewsandbox.StatusFail,
		// A batched go test -json stream captures build/test output as
		// "output" events, which VerifyGoTestBatch concatenates into Stdout
		// (not Stderr, unlike the single-command sandbox launchers).
		Stdout: "go: go.mod requires go >= 1.26.4 (running go 1.26.0; GOTOOLCHAIN=local)\n",
	}
	result := BuildVerificationToolResult(verification)
	if result.Data["evidence"] != "INCONCLUSIVE" {
		t.Fatalf("evidence = %v, want INCONCLUSIVE for a batched GOTOOLCHAIN=local mismatch", result.Data["evidence"])
	}
	if result.Success {
		t.Fatal("a failed batched verification must not report Success")
	}
}

// TestBuildVerificationToolResultWrapperFailureIsInconclusiveNotFail proves a
// remote wrapper/transport failure (reviewsandbox already downgrades this to
// StatusUnavailable; see trustedWrapperExitCode) never reaches this shared
// builder as CONFIRMED_FAIL.
func TestBuildVerificationToolResultWrapperFailureIsInconclusiveNotFail(t *testing.T) {
	verification := reviewsandbox.Result{
		Kind:     reviewsandbox.KindTest,
		Language: reviewsandbox.LanguageGo,
		Path:     "pkg/example",
		ExitCode: -1,
		Status:   reviewsandbox.StatusUnavailable,
		Error:    "remote verification wrapper exited 255, which is not a recognized test result",
	}
	result := BuildVerificationToolResult(verification)
	if result.Data["evidence"] != "INCONCLUSIVE" {
		t.Fatalf("evidence = %v, want INCONCLUSIVE for a wrapper transport failure", result.Data["evidence"])
	}
	if result.Success {
		t.Fatal("a wrapper transport failure must not report Success")
	}
}
