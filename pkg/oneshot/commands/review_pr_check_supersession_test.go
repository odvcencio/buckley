package commands

import (
	"fmt"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/reviewpolicy"
)

const supersessionTestHead = "0123456789abcdef0123456789abcdef01234567"

func TestPRHeadChecksSupersededActionsRuns(t *testing.T) {
	target := prReference{Number: 208, Host: "github.com", Repository: "m31labs/buckley"}
	cancelled := prSupersessionTestRun(10, 100, 200, 600, "completed", "cancelled")
	replacement := prSupersessionTestRun(11, 101, 200, 601, "completed", "success")
	placeholder := "parity (${{ matrix.pin }})"
	rollup := []string{
		prSupersessionTestCheck("old-matrix", placeholder, "COMPLETED", "CANCELLED", 10, 100, 200),
		prSupersessionTestCheck("old-build", "build", "COMPLETED", "FAILURE", 10, 100, 200),
		prSupersessionTestCheck("new-matrix", "parity (pinned)", "COMPLETED", "SUCCESS", 11, 101, 200),
		prSupersessionTestCheck("new-build", "build", "COMPLETED", "SUCCESS", 11, 101, 200),
	}
	checks := fmt.Sprintf(`{"name":%q,"state":"CANCELLED"},{"name":"build","state":"FAILURE"},{"name":"parity (pinned)","state":"SUCCESS"},{"name":"build","state":"SUCCESS"}`, placeholder)
	for _, tc := range []struct {
		name        string
		runs        []string
		rollup      []string
		extraChecks string
		want        string
	}{
		{
			name: "old aggregate and matrix placeholder replaced",
			runs: []string{replacement, cancelled}, rollup: rollup, want: "passing (2/2)",
		},
		{
			name: "new genuine failure remains",
			runs: []string{cancelled, replacement},
			rollup: append(append([]string(nil), rollup...),
				prSupersessionTestCheck("new-lint", "lint", "COMPLETED", "FAILURE", 11, 101, 200)),
			extraChecks: `,{"name":"lint","state":"FAILURE"}`, want: "failing (1/3)",
		},
		{
			name: "unrelated pending check remains",
			runs: []string{cancelled, replacement},
			rollup: append(append([]string(nil), rollup...),
				prSupersessionTestCheck("pending", "coverage", "PENDING", "", 12, 110, 201)),
			extraChecks: `,{"name":"coverage","state":"PENDING"}`, want: "pending (1/3)",
		},
		{
			name:   "a newer pending run prevents reuse of earlier success",
			runs:   []string{cancelled, replacement, prSupersessionTestRun(12, 102, 200, 602, "in_progress", "")},
			rollup: rollup, want: "failing (2/4)",
		},
		{
			name:   "a newer failed run prevents reuse of earlier success",
			runs:   []string{cancelled, replacement, prSupersessionTestRun(12, 102, 200, 602, "completed", "failure")},
			rollup: rollup, want: "failing (2/4)",
		},
		{
			name:   "another workflow cannot replace the cancelled run",
			runs:   []string{cancelled, strings.Replace(replacement, `"workflow_id":200`, `"workflow_id":201`, 1)},
			rollup: rollup, want: "failing (2/4)",
		},
		{
			name: "an independent status with the same name and conclusion remains",
			runs: []string{cancelled, replacement},
			rollup: append(append([]string(nil), rollup...),
				`{"id":"status","context":"build","state":"FAILURE"}`),
			want: "failing (1/3)",
		},
		{
			name:   "another PR cannot replace the cancelled run",
			runs:   []string{cancelled, strings.Replace(replacement, `"number":208`, `"number":209`, 1)},
			rollup: rollup, want: "failing (2/4)",
		},
		{
			name:   "a run against a different PR base cannot replace the cancelled run",
			runs:   []string{cancelled, strings.Replace(replacement, `"sha":"base"`, `"sha":"other"`, 1)},
			rollup: rollup, want: "failing (2/4)",
		},
		{
			name:   "the replacement must be visible under its actual run ID",
			runs:   []string{cancelled, strings.Replace(replacement, `"id":11`, `"id":12`, 1)},
			rollup: rollup, want: "failing (2/4)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(name string, args ...string) ([]byte, error) {
				switch {
				case name == "gh" && hasPRArgPrefix(args, "pr", "checks", "208", "--json", "name,state"):
					if hasPRArg(args, "--required") {
						return []byte(`[{"name":"required","state":"FAILURE"}]`), nil
					}
					return []byte("[" + checks + tc.extraChecks + "]"), nil
				case name == "gh" && hasPRArg(args, "repos/m31labs/buckley/actions/runs?head_sha="+supersessionTestHead+"&per_page=100"):
					return []byte(fmt.Sprintf(`[{"total_count":%d,"workflow_runs":[%s]}]`, len(tc.runs), strings.Join(tc.runs, ","))), nil
				case name == "gh" && hasPRArgPrefix(args, "api", "graphql", "--paginate", "--slurp"):
					return prSupersessionTestRollup(tc.rollup), nil
				default:
					return nil, fmt.Errorf("unexpected %s %v", name, args)
				}
			}
			selected, err := getPRHeadChecks(run, target, supersessionTestHead, "topic")
			if got := summarizePRChecks(selected); err != nil || got != tc.want {
				t.Fatalf("head checks = %q, %v, want %q", got, err, tc.want)
			}
			if tc.want == "passing (2/2)" {
				pr := &PRInfo{
					Number: target.Number, Host: target.Host, Repository: target.Repository,
					BaseBranch: "main", BaseSHA: strings.Repeat("f", 40), HeadBranch: "topic", HeadSHA: supersessionTestHead,
				}
				admission, err := capturePRCIAdmission(run, target, pr, []string{"file.go"})
				if err != nil || admission.Receipt.Reason != reviewpolicy.CIAdmissionReasonRequiredContextsNotPassing {
					t.Fatalf("required checks should still deny admission: %s, %v", admission.Receipt.Reason, err)
				}
			}
		})
	}
}

func prSupersessionTestRun(id, suite, workflow, number int, status, conclusion string) string {
	return fmt.Sprintf(`{"id":%d,"check_suite_id":%d,"workflow_id":%d,"run_number":%d,"head_sha":%q,"head_branch":"topic","event":"pull_request","status":%q,"conclusion":%q,"pull_requests":[{"number":208,"base":{"sha":"base"}}]}`,
		id, suite, workflow, number, supersessionTestHead, status, conclusion)
}

func prSupersessionTestCheck(id, name, status, conclusion string, run, suite, workflow int) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"status":%q,"conclusion":%q,"checkSuite":{"databaseId":%d,"app":{"slug":"github-actions"},"workflowRun":{"databaseId":%d,"workflow":{"databaseId":%d}}}}`,
		id, name, status, conclusion, suite, run, workflow)
}

func prSupersessionTestRollup(nodes []string) []byte {
	return []byte(fmt.Sprintf(`[{"data":{"repository":{"pullRequest":{"headRefOid":%q,"commits":{"nodes":[{"commit":{"oid":%q,"statusCheckRollup":{"contexts":{"totalCount":%d,"pageInfo":{"hasNextPage":false},"nodes":[%s]}}}}]}}}}}]`,
		supersessionTestHead, supersessionTestHead, len(nodes), strings.Join(nodes, ",")))
}
