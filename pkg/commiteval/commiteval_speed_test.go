package commiteval

import (
	"strings"
	"testing"
)

func TestOfflineHardChecksReuseLargeCaseStats(t *testing.T) {
	const files = 256
	var diff strings.Builder
	for i := 0; i < files; i++ {
		diff.WriteString("diff --git a/file.txt b/file.txt\nindex 1111111..2222222 100644\n--- a/file.txt\n+++ b/file.txt\n@@ -1 +1 @@\n-old\n+new\n")
	}
	c := Case{
		Diff:   diff.String(),
		Golden: "update: describe the change by its effect\n\n- The old name is gone; callers use the new name.\n",
		Expect: &Expect{Template: "chore: update generated files"},
	}
	stats := c.Stats()
	policy := c.Policy()
	for _, message := range []string{c.Golden, "chore: update generated files"} {
		got := c.hardChecks(message, nil, stats, policy)
		want := c.HardChecks(message, nil)
		if len(got) != len(want) {
			t.Fatalf("%q: got %d checks, want %d", message, len(got), len(want))
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%q check %d: got %+v, want %+v", message, i, got[i], want[i])
			}
		}
	}
	if stats.Files != files {
		t.Fatalf("got %d files, want %d", stats.Files, files)
	}
}

func BenchmarkHardChecksLargeDiff(b *testing.B) {
	c := Case{Diff: strings.Repeat("diff --git a/file b/file\nindex 1111111..2222222 100644\n--- a/file\n+++ b/file\n@@ -1 +1 @@\n-old\n+new\n", 256)}
	message := "update: describe the change by its effect\n\n- The old name is gone; callers use the new name.\n"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.HardChecks(message, nil)
	}
}

func BenchmarkHardChecksLargeDiffReuseStats(b *testing.B) {
	c := Case{Diff: strings.Repeat("diff --git a/file b/file\nindex 1111111..2222222 100644\n--- a/file\n+++ b/file\n@@ -1 +1 @@\n-old\n+new\n", 256)}
	stats, policy := c.Stats(), c.Policy()
	message := "update: describe the change by its effect\n\n- The old name is gone; callers use the new name.\n"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.hardChecks(message, nil, stats, policy)
	}
}
