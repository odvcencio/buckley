package main

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestCommitSplitPlan_OrderAndValidate(t *testing.T) {
	staged := []string{"z/b", "a/c", "z/a"}
	plan := buildCommitSplitPlan(staged)
	plan.Groups[0].DependsOn = []string{"z"}
	groups, err := validateCommitSplitPlan(plan, staged)
	if err != nil || len(groups) != 2 || groups[0].Name != "z" || !reflect.DeepEqual(groups[0].Files, []string{"z/a", "z/b"}) {
		t.Fatalf("%v %v", groups, err)
	}
	for _, tc := range []commitSplitGroup{
		{Name: "z", Files: []string{"z/a", "z/b"}, DependsOn: []string{"a"}},
		{Name: "z", Files: []string{"z/a", "z/b"}, DependsOn: []string{"unknown"}},
		{Name: "z", Files: []string{"z/a", "a/c"}},
		{Name: "z", Files: []string{"z/a", "z/b", "new"}},
		{Name: "z", Files: []string{"z/a"}},
		{Name: "a", Files: []string{"z/a", "z/b"}},
	} {
		plan.Groups[1] = tc
		if _, err := validateCommitSplitPlan(plan, staged); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
}
func TestCommitSplit_RequiresReviewedPlan(t *testing.T) {
	for _, args := range [][]string{{"--split-apply"}, {"--split-apply", "--yes"}, {"--split-plan", "plan", "--split-apply"}, {"--split", "--paths", "a"}} {
		opts, err := parseCommitCommandOptions(args)
		if err != nil {
			t.Fatal(err)
		}
		if runSplitCommit(opts) == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestCommitSplit_PreservesPartialStagingAndRejectsDrift(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	runGit(t, repo, "init")
	path := "partial.go"
	if err := os.WriteFile(path, []byte("package staged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "--", path)
	metadata, err := collectStagedChangeMetadata(nil)
	if err != nil {
		t.Fatal(err)
	}
	plan := buildCommitSplitPlan([]string{path})
	plan.Digest = metadata.Digest
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("plan.json", encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("package unstaged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := commitCommandOptions{paths: []string{path}, approvedDigest: metadata.Digest}
	if err := prepareCommitIndex(opts); err != nil {
		t.Fatal(err)
	}
	if got := gitOutputInDir(t, repo, "show", ":"+path); strings.TrimSpace(got) != "package staged" {
		t.Fatalf("unstaged edit entered index: %q", got)
	}
	runGit(t, repo, "add", "--", path)
	if err := runSplitCommit(commitCommandOptions{splitPlan: "plan.json"}); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("accepted stale plan: %v", err)
	}
}
