package commands

import (
	"fmt"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/oneshot"
	"m31labs.dev/buckley/pkg/verifyreceipt"
)

func TestSuppliedEvidence_CheckKindsAndPathCoverage(t *testing.T) {
	type recordedCheck struct {
		argv   []string
		status verifyreceipt.Status
		paths  []string
	}
	buildPass := recordedCheck{[]string{"go", "build", "./..."}, verifyreceipt.StatusPass, []string{"**"}}
	testPass := recordedCheck{[]string{"go", "test", "./..."}, verifyreceipt.StatusPass, []string{"**"}}
	testFail := recordedCheck{[]string{"go", "test", "-count=1", "./..."}, verifyreceipt.StatusFail, []string{"**"}}
	buildFail := recordedCheck{[]string{"go", "build", "./..."}, verifyreceipt.StatusFail, []string{"**"}}
	for _, tc := range []struct {
		name         string
		checks       []recordedCheck
		build, tests VerificationState
		wantErr      bool
	}{
		{"test failure cannot prove build failure", []recordedCheck{testFail}, VerificationFail, VerificationFail, true},
		{"test failure alone", []recordedCheck{testFail}, VerificationUnavailable, VerificationFail, false},
		{"passing test cannot prove build check", []recordedCheck{testPass}, VerificationPass, VerificationPass, true},
		{"passing test alone", []recordedCheck{testPass}, VerificationUnavailable, VerificationPass, false},
		{"passing build cannot prove tests", []recordedCheck{buildPass}, VerificationPass, VerificationPass, true},
		{"passing build alone", []recordedCheck{buildPass}, VerificationPass, VerificationUnavailable, false},
		{"mixed actual results", []recordedCheck{buildPass, testFail}, VerificationPass, VerificationFail, false},
		{"mixed results cannot swap phases", []recordedCheck{buildPass, testFail}, VerificationFail, VerificationPass, true},
		{"build failure alone", []recordedCheck{buildFail}, VerificationFail, VerificationUnavailable, false},
		{"build failure cannot prove test failure", []recordedCheck{buildFail}, VerificationFail, VerificationFail, true},
		{"both passing", []recordedCheck{buildPass, testPass}, VerificationPass, VerificationPass, false},
		{"opaque passing command", []recordedCheck{{[]string{"./scripts/build-and-test.sh"}, verifyreceipt.StatusPass, []string{"**"}}}, VerificationUnavailable, VerificationUnavailable, false},
		{"opaque cannot prove phases", []recordedCheck{{[]string{"./scripts/build-and-test.sh"}, verifyreceipt.StatusPass, []string{"**"}}}, VerificationPass, VerificationPass, true},
		{"opaque failure cannot prove phases", []recordedCheck{{[]string{"./scripts/build-and-test.sh"}, verifyreceipt.StatusFail, []string{"**"}}}, VerificationFail, VerificationFail, true},
		{"disjoint passing phases", []recordedCheck{{buildPass.argv, buildPass.status, []string{"a.go"}}, {testPass.argv, testPass.status, []string{"b.go"}}}, VerificationPass, VerificationPass, true},
		{"passing phase union", []recordedCheck{{buildPass.argv, buildPass.status, []string{"a.go"}}, {[]string{"go", "build", "./pkg/..."}, buildPass.status, []string{"b.go"}}}, VerificationPass, VerificationUnavailable, false},
		{"partially covered phase", []recordedCheck{{buildPass.argv, buildPass.status, []string{"a.go"}}, {[]string{"go", "vet", "./..."}, verifyreceipt.StatusPass, []string{"b.go"}}}, VerificationPass, VerificationUnavailable, true},
		{"compile only test command", []recordedCheck{{[]string{"go", "test", "-run", "^$", "./..."}, verifyreceipt.StatusPass, []string{"**"}}}, VerificationPass, VerificationUnavailable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := VerificationInput{Mode: VerifyNone, Files: []string{"a.go", "b.go"}}
			for i, check := range tc.checks {
				r := receipt(fmt.Sprintf("ev_case_%d", i), check.status, 0, check.paths...)
				r.Argv = check.argv
				if check.status == verifyreceipt.StatusFail {
					r.ExitCode = 1
				}
				input.Receipts = append(input.Receipts, r)
			}
			report := EvaluateVerification(input)
			parsed := baseParsedReview(GradeC, false)
			parsed.BuildVerification, parsed.TestVerification = tc.build, tc.tests
			for _, def := range []interface {
				ValidateAgentExecution(any, *oneshot.AgentResult) error
			}{
				ReviewBranchDef{SuppliedEvidenceOnly: true, Verification: &report},
				ReviewPRDef{SuppliedEvidenceOnly: true, Verification: &report},
			} {
				err := def.ValidateAgentExecution(&ReviewAgentResult{Parsed: parsed}, nil)
				if (err != nil) != tc.wantErr {
					t.Errorf("%T claims build=%s tests=%s: %v, want error=%v", def, tc.build, tc.tests, err, tc.wantErr)
				}
			}
		})
	}
}

func TestSuppliedEvidence_CapturedLunaTestFailureCannotBecomeBuildFailure(t *testing.T) {
	r := receipt("ev_captured", verifyreceipt.StatusFail, 1, "sample.go")
	r.Argv = []string{"go", "test", "-count=1", "./..."}
	report := EvaluateVerification(VerificationInput{Mode: VerifyNone, Files: []string{"sample.go"}, Receipts: []verifyreceipt.Receipt{r}})
	const response = "## Grade: D\n\n## Build & Test Status\n- Build: FAIL — receipt reports go test failed, without build-specific output.\n- Tests: FAIL — receipt reports go test failed.\n"
	result, err := (ReviewBranchDef{}).ParseResult(response)
	if err != nil {
		t.Fatal(err)
	}
	parsed := result.(*ReviewAgentResult).Parsed
	if parsed == nil || parsed.BuildVerification != VerificationFail || parsed.TestVerification != VerificationFail {
		t.Fatal("captured failure claims were not parsed")
	}
	if err := (ReviewBranchDef{SuppliedEvidenceOnly: true, Verification: &report}).ValidateAgentExecution(result, nil); err == nil {
		t.Fatal("captured unsupported Build FAIL claim accepted")
	}
}

func TestSuppliedEvidence_OpaqueCIChecksDoNotProvePhases(t *testing.T) {
	for _, state := range []CICheckState{CICheckPass, CICheckFail} {
		t.Run(string(state), func(t *testing.T) {
			report := EvaluateVerification(VerificationInput{Mode: VerifyReceiptOrCI, Files: []string{"a.go"}, ChecksOnHead: true,
				Checks:   []CICheck{{Name: "Build and Tests", State: state}},
				Declared: []DeclaredVerification{{Name: "all", Paths: []string{"**"}, CIChecks: []string{"Build and Tests"}}}})
			parsed := baseParsedReview(GradeC, false)
			parsed.BuildVerification, parsed.TestVerification = VerificationPass, VerificationPass
			if state == CICheckFail {
				parsed.BuildVerification, parsed.TestVerification = VerificationFail, VerificationFail
			}
			if err := validateReviewSuppliedEvidence(&ReviewAgentResult{Parsed: parsed}, &report); err == nil {
				t.Fatal("CI label alone proved both phases")
			}
			parsed.BuildVerification, parsed.TestVerification = VerificationUnavailable, VerificationUnavailable
			if err := validateReviewSuppliedEvidence(&ReviewAgentResult{Parsed: parsed}, &report); err != nil {
				t.Fatalf("aggregate CI evidence lost: %v", err)
			}
		})
	}
}

func TestSuppliedEvidence_TaggedGoReceiptsRequireObservedTestPass(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		observed bool
		want     VerificationState
	}{
		{"tagged test passed", []string{"-tags", "cgo treesitter_c_parity", "-v", "-run", "^TestParity$"}, true, VerificationPass},
		{"tagged test skipped", []string{"-tags=cgo,treesitter_c_parity", "-v", "-run", "^TestParity$"}, false, VerificationUnavailable},
		{"focused test skipped", []string{"-v", "-run", "^TestParity$"}, false, VerificationUnavailable},
		{"empty tags", []string{"-tags=", "-v", "-run", "^TestParity$"}, true, VerificationUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := receipt("ev_tagged", verifyreceipt.StatusPass, 0, "harness/parity_test.go")
			r.Argv = append([]string{"go", "-C", "harness", "test", "."}, tc.args...)
			r.GoTestPassObserved = tc.observed
			report := EvaluateVerification(VerificationInput{Mode: VerifyReceipt, Files: []string{"harness/parity_test.go"}, Receipts: []verifyreceipt.Receipt{r}})
			if got := report.checkStatus(reviewEvidenceTest); got != tc.want {
				t.Fatalf("test status = %s, want %s", got, tc.want)
			}
			if got := report.checkStatus(reviewEvidenceBuild); got != VerificationUnavailable {
				t.Fatalf("build status = %s, want UNAVAILABLE", got)
			}
		})
	}
}

func TestVerificationReport_PartialTypedCoverageWithExactHeadCI(t *testing.T) {
	build := receipt("ev_build", verifyreceipt.StatusPass, 0, "parser.go")
	build.Argv = []string{"go", "build", "."}
	tests := receipt("ev_tests", verifyreceipt.StatusPass, 0, "harness/parity_test.go")
	tests.Argv = []string{"go", "-C", "harness", "test", "-tags=cgo,treesitter_c_parity", "-v", "-run", "^TestParity$", "."}
	tests.GoTestPassObserved = true
	report := EvaluateVerification(VerificationInput{
		Mode: VerifyReceiptOrCI, Files: []string{"parser.go", "fixtures/table.json", "harness/parity_test.go", "README.md"},
		Receipts: []verifyreceipt.Receipt{build, tests}, ChecksOnHead: true,
		Checks: []CICheck{{Name: "build", State: CICheckPass}, {Name: "focused_tests", State: CICheckPass}},
	})
	if got := report.Qualifier(); got != "verified" {
		t.Fatalf("overall evidence = %s", got)
	}
	markdown := report.Markdown()
	for _, line := range []string{
		"Build **UNAVAILABLE**; Tests **UNAVAILABLE**",
		"Passing build evidence covers 1/3 required paths. Missing build evidence: fixtures/table.json, harness/parity_test.go.",
		"Passing test evidence covers 1/3 required paths. Missing test evidence: fixtures/table.json, parser.go.",
	} {
		if !strings.Contains(markdown, line) {
			t.Errorf("missing %q in report:\n%s", line, markdown)
		}
	}
}

func TestSuppliedEvidence_RecordedGoCompileCoversOnlyItsPackage(t *testing.T) {
	files := []string{"harness/clean_c_test.go", "harness/clean_chunks_test.go"}
	compile := []string{"-c", "-tags", "cgo treesitter_c_parity", "-o", "/tmp/harness.test", "."}
	for _, tc := range []struct {
		name     string
		args     []string
		files    []string
		observed bool
		status   verifyreceipt.Status
		want     VerificationState
	}{
		{"compile only", compile, files, true, verifyreceipt.StatusPass, VerificationPass},
		{"compile failed", compile, files, false, verifyreceipt.StatusFail, VerificationFail},
		{"no eligible tests or complete log", compile, files, false, verifyreceipt.StatusPass, VerificationUnavailable},
		{"wrong package", compile, []string{"other/check_test.go"}, true, verifyreceipt.StatusPass, VerificationUnavailable},
		{"uncompiled asset", compile, []string{"harness/fixture.json"}, true, verifyreceipt.StatusPass, VerificationUnavailable},
		{"compile output omitted", []string{"-c", "-tags=cgo,treesitter_c_parity", "."}, files, true, verifyreceipt.StatusPass, VerificationUnavailable},
		{"test filter is separate evidence", []string{"-c", "-run", "^TestOne$", "-o", "/tmp/harness.test", "."}, files, true, verifyreceipt.StatusPass, VerificationUnavailable},
		{"recursive targets rejected", []string{"-c", "-o", "/tmp/output", "./..."}, files, true, verifyreceipt.StatusPass, VerificationUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := receipt("ev_compile", tc.status, 0, tc.files...)
			if tc.status == verifyreceipt.StatusFail {
				r.ExitCode = 1
			}
			r.Argv = append([]string{"go", "-C", "harness", "test"}, tc.args...)
			r.GoTestCompileObserved = tc.observed
			input := VerificationInput{Mode: VerifyReceipt, Files: tc.files, Receipts: []verifyreceipt.Receipt{r}}
			report := EvaluateVerification(input)
			if got := report.checkStatus(reviewEvidenceBuild); got != tc.want {
				t.Fatalf("compile status = %s, want %s", got, tc.want)
			}
			if got := report.checkStatus(reviewEvidenceTest); got != VerificationUnavailable {
				t.Fatalf("compile-only receipt gave test status %s", got)
			}
			if tc.want == VerificationPass {
				tested := receipt("ev_tagged_tests", verifyreceipt.StatusPass, 0, files...)
				tested.Argv = []string{"go", "-C", "harness", "test", "-tags=cgo,treesitter_c_parity", "-v", "-run", "^TestParity$", "."}
				tested.GoTestPassObserved = true
				input.Receipts = append(input.Receipts, tested)
				paired := EvaluateVerification(input)
				if paired.checkStatus(reviewEvidenceBuild) != VerificationPass || paired.checkStatus(reviewEvidenceTest) != VerificationPass {
					t.Fatalf("separate compile and test receipts did not prove both statuses: %s", paired.Markdown())
				}
			}
		})
	}
}
