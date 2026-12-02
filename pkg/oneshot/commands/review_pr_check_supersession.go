package commands

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type prWorkflowRun struct {
	ID           int64  `json:"id"`
	WorkflowID   int64  `json:"workflow_id"`
	CheckSuiteID int64  `json:"check_suite_id"`
	RunNumber    int64  `json:"run_number"`
	HeadSHA      string `json:"head_sha"`
	HeadBranch   string `json:"head_branch"`
	Event        string `json:"event"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
	PullRequests []struct {
		Number int `json:"number"`
		Base   struct {
			SHA string `json:"sha"`
		} `json:"base"`
	} `json:"pull_requests"`
}

type prWorkflowIdentity struct {
	suiteID, runID, workflowID int64
}

func getPRHeadChecks(run prCommandRunner, target prReference, headSHA, headBranch string) ([]PRCheck, error) {
	checks, err := getPRChecks(run, target)
	if err != nil || !strings.HasPrefix(summarizePRChecks(checks), "failing ") {
		return checks, err
	}
	owner, repo, repoErr := splitPRRepository(target.Repository)
	_, shaErr := hex.DecodeString(headSHA)
	if repoErr != nil || shaErr != nil || len(headSHA) != 40 || target.Host == "" || headBranch == "" {
		return checks, nil
	}

	endpoint := fmt.Sprintf("repos/%s/%s/actions/runs?head_sha=%s&per_page=100", owner, repo, headSHA)
	output, err := run("gh", withPRAPIHostname([]string{"api", "--paginate", "--slurp", endpoint}, target.Host)...)
	if err != nil {
		return checks, nil
	}
	replacements := canceledPRWorkflowReplacements(output, target.Number, headSHA, headBranch)
	if len(replacements) == 0 {
		return checks, nil
	}

	// Check run names and detail links are not workflow identities. The native
	// PR rollup binds each observed check to its GitHub Actions suite and run.
	output, err = run("gh", withPRAPIHostname([]string{
		"api", "graphql", "--paginate", "--slurp",
		"-F", "owner=" + owner, "-F", "name=" + repo, "-F", "number=" + strconv.Itoa(target.Number),
		"-f", "query=" + prCheckWorkflowRollupQuery,
	}, target.Host)...)
	if err != nil {
		return checks, nil
	}
	return withoutSupersededPRChecks(checks, prCheckWorkflowRollup(output, headSHA), replacements), nil
}

func canceledPRWorkflowReplacements(output []byte, prNumber int, headSHA, headBranch string) map[prWorkflowIdentity]prWorkflowIdentity {
	var pages []struct {
		TotalCount int             `json:"total_count"`
		Runs       []prWorkflowRun `json:"workflow_runs"`
	}
	if json.Unmarshal(output, &pages) != nil || len(pages) == 0 || pages[0].TotalCount >= 1000 {
		return nil
	}

	var matching []prWorkflowRun
	seen := make(map[int64]bool)
	latest := make(map[int64]prWorkflowRun)
	for _, page := range pages {
		if page.TotalCount != pages[0].TotalCount {
			return nil
		}
		for _, run := range page.Runs {
			if run.ID <= 0 || seen[run.ID] || run.HeadSHA != headSHA {
				return nil
			}
			seen[run.ID] = true
			if run.HeadBranch != headBranch || run.Event != "pull_request" || !run.belongsToPR(prNumber) {
				continue
			}
			if run.WorkflowID <= 0 || run.RunNumber <= 0 || run.CheckSuiteID <= 0 {
				return nil
			}
			matching = append(matching, run)
			newest := latest[run.WorkflowID]
			if run.RunNumber == newest.RunNumber {
				return nil
			}
			if run.RunNumber > newest.RunNumber {
				latest[run.WorkflowID] = run
			}
		}
	}
	if len(seen) != pages[0].TotalCount {
		return nil
	}

	replacements := make(map[prWorkflowIdentity]prWorkflowIdentity)
	for _, run := range matching {
		newest := latest[run.WorkflowID]
		if run.Status == "completed" && run.Conclusion == "cancelled" && newest.RunNumber > run.RunNumber &&
			newest.Status == "completed" && newest.Conclusion == "success" && newest.CheckSuiteID != run.CheckSuiteID &&
			run.baseForPR(prNumber) != "" && run.baseForPR(prNumber) == newest.baseForPR(prNumber) {
			cancelled := prWorkflowIdentity{run.CheckSuiteID, run.ID, run.WorkflowID}
			replacement := prWorkflowIdentity{newest.CheckSuiteID, newest.ID, newest.WorkflowID}
			replacements[cancelled] = replacement
		}
	}
	return replacements
}

func (r prWorkflowRun) belongsToPR(number int) bool {
	for _, pr := range r.PullRequests {
		if pr.Number == number {
			return true
		}
	}
	return false
}

func (r prWorkflowRun) baseForPR(number int) string {
	for _, pr := range r.PullRequests {
		if pr.Number == number {
			return pr.Base.SHA
		}
	}
	return ""
}

const prCheckWorkflowRollupQuery = `query($owner: String!, $name: String!, $number: Int!, $endCursor: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      headRefOid
      commits(last: 1) {
        nodes {
          commit {
            oid
            statusCheckRollup {
              contexts(first: 100, after: $endCursor) {
                totalCount
                pageInfo { hasNextPage endCursor }
                nodes {
                  ... on CheckRun {
                    id name status conclusion
                    checkSuite { databaseId app { slug } workflowRun { databaseId workflow { databaseId } } }
                  }
                  ... on StatusContext { id context state }
                }
              }
            }
          }
        }
      }
    }
  }
}`

type prCheckWorkflowNode struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Context    string `json:"context"`
	State      string `json:"state"`
	CheckSuite struct {
		ID  int64 `json:"databaseId"`
		App struct {
			Slug string `json:"slug"`
		} `json:"app"`
		Run struct {
			ID       int64 `json:"databaseId"`
			Workflow struct {
				ID int64 `json:"databaseId"`
			} `json:"workflow"`
		} `json:"workflowRun"`
	} `json:"checkSuite"`
}

func prCheckWorkflowRollup(output []byte, headSHA string) []prCheckWorkflowNode {
	type rollupContexts struct {
		TotalCount int `json:"totalCount"`
		PageInfo   struct {
			HasNextPage bool `json:"hasNextPage"`
		} `json:"pageInfo"`
		Nodes []prCheckWorkflowNode `json:"nodes"`
	}
	var pages []struct {
		Errors []json.RawMessage `json:"errors"`
		Data   struct {
			Repository struct {
				PullRequest struct {
					HeadSHA string `json:"headRefOid"`
					Commits struct {
						Nodes []struct {
							Commit struct {
								SHA    string `json:"oid"`
								Rollup struct {
									Contexts rollupContexts `json:"contexts"`
								} `json:"statusCheckRollup"`
							} `json:"commit"`
						} `json:"nodes"`
					} `json:"commits"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if json.Unmarshal(output, &pages) != nil || len(pages) == 0 {
		return nil
	}
	total := -1
	seen := make(map[string]bool)
	var result []prCheckWorkflowNode
	for i, page := range pages {
		pr := page.Data.Repository.PullRequest
		if len(page.Errors) > 0 || pr.HeadSHA != headSHA || len(pr.Commits.Nodes) != 1 {
			return nil
		}
		commit := pr.Commits.Nodes[0].Commit
		contexts := commit.Rollup.Contexts
		if i == 0 {
			total = contexts.TotalCount
		}
		if commit.SHA != headSHA || contexts.TotalCount != total || contexts.PageInfo.HasNextPage != (i+1 < len(pages)) {
			return nil
		}
		for _, node := range contexts.Nodes {
			if node.ID == "" || seen[node.ID] {
				return nil
			}
			seen[node.ID] = true
			result = append(result, node)
		}
	}
	if len(result) != total {
		return nil
	}
	return result
}

func withoutSupersededPRChecks(checks []PRCheck, nodes []prCheckWorkflowNode, replacements map[prWorkflowIdentity]prWorkflowIdentity) []PRCheck {
	type key struct{ name, state string }
	observed := make(map[key]int)
	identityForCheck := make(map[key]prWorkflowIdentity)
	for _, node := range nodes {
		name := firstPRString(node.Name, node.Context)
		state := strings.ToUpper(firstPRString(node.Conclusion, node.Status, node.State))
		id := key{name, state}
		observed[id]++
		if node.CheckSuite.App.Slug == "github-actions" {
			identityForCheck[id] = prWorkflowIdentity{node.CheckSuite.ID, node.CheckSuite.Run.ID, node.CheckSuite.Run.Workflow.ID}
		}
	}

	visibleSuccess := make(map[prWorkflowIdentity]bool)
	checkCount := make(map[key]int)
	for _, check := range checks {
		id := key{check.Name, strings.ToUpper(check.Status)}
		checkCount[id]++
		if id.state == "SUCCESS" && observed[id] == 1 {
			visibleSuccess[identityForCheck[id]] = true
		}
	}

	result := make([]PRCheck, 0, len(checks))
	for _, check := range checks {
		id := key{check.Name, strings.ToUpper(check.Status)}
		if id.state == "CANCELLED" || id.state == "FAILURE" {
			replacement, found := replacements[identityForCheck[id]]
			if found && observed[id] == 1 && checkCount[id] == 1 && visibleSuccess[replacement] {
				continue
			}
		}
		result = append(result, check)
	}
	return result
}
