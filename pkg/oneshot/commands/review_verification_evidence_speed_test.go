package commands

import (
	"reflect"
	"testing"
)

func TestRecordCommandsReusesMatchedPathsInDeclarationOrder(t *testing.T) {
	report := VerificationReport{
		Unverified: []string{"pkg/a.go", "pkg/b.go", "other/c.go"},
		Declared: []DeclaredVerification{
			{Name: "empty", Paths: []string{"pkg/**"}},
			{Name: "first", Paths: []string{"pkg/**"}, Command: []string{"go", "test", "./pkg"}},
			{Name: "overlap", Paths: []string{"pkg/a.go", "pkg/b.go"}, Command: []string{"go", "test", "./other"}},
		},
	}
	got := report.RecordCommands()
	want := []string{
		"buckley verify record --paths 'pkg/**' -- go test ./pkg",
		"buckley verify record --paths 'other/**' -- '<your test command>'",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RecordCommands() = %#v, want %#v", got, want)
	}
}
