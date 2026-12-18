package main

import "testing"

func TestReviewAnnotations_ParseBothSurfaces(t *testing.T) {
	args := []string{"--annotate", "a.go:10:check boundary", "--annotate=b.go:5:retry: once"}
	local, err := parseReviewCommandOptions(args)
	if err != nil || len(local.annotations) != 2 {
		t.Fatalf("local notes %v: %v", local.annotations, err)
	}
	pr, err := parseReviewPRCommandOptions(append([]string{"208"}, args...))
	if err != nil || len(pr.annotations) != 2 || pr.annotations[1].Note != "retry: once" {
		t.Fatalf("PR notes %v: %v", pr.annotations, err)
	}
	if _, err := parseReviewCommandOptions(append([]string{"--project"}, args...)); err == nil {
		t.Fatal("project review accepted a diff annotation")
	}
}
