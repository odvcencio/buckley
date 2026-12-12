package context

import (
	"strings"
	"testing"
)

func TestPackSource_ExactFit(t *testing.T) {
	src := "alpha\nbeta\n"
	got, err := PackSource(src, "beta", 64)
	if err != nil || got != src {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestPackSource_ExcerptBudgetAndRanking(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("func handleRequest(ctx int) {\n")
	for i := 0; i < 200; i++ {
		sb.WriteString("filler line about nothing at all here\n")
	}
	sb.WriteString("const maxRetries = 3\n")
	sb.WriteString("if err != nil { t.Fatalf(\"request failed\") }\n")
	src := sb.String()
	if len(src) <= 512 {
		t.Fatal("source too small")
	}
	got, err := PackSource(src, "maxRetries request failure", 512)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 512 || !strings.HasPrefix(got, "[excerpt]\n") {
		t.Fatalf("bad excerpt len=%d %q", len(got), got[:20])
	}
	if !strings.Contains(got, "maxRetries") {
		t.Fatalf("expected maxRetries in %q", got)
	}
	// 1-based prefixes present.
	if !strings.Contains(got, ": ") {
		t.Fatalf("missing prefix %q", got)
	}
}

func TestPackSource_NoLineFitsHugeLineTrailingNewline(t *testing.T) {
	src := strings.Repeat("x", 500) + "\n"
	if _, err := PackSource(src, "x", 64); err == nil {
		t.Fatal("expected no-line-fits error")
	}
}

func TestPackSource_DeterministicUnicodeRepeatedQuery(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("func ÜberCaféHandler(ctx int) {\n")
	for i := 0; i < 200; i++ {
		sb.WriteString("filler über café line nothing\n")
	}
	sb.WriteString("const caféLimit = 42\n")
	sb.WriteString("if caféÜber { assert café }\n")
	src := sb.String()
	q := "café café Über über caféÜber caféÜber"
	first, err := PackSource(src, q, 512)
	if err != nil {
		t.Fatal(err)
	}
	for run := 0; run < 5; run++ {
		got, err := PackSource(src, q, 512)
		if err != nil {
			t.Fatal(err)
		}
		if got != first {
			t.Fatalf("nondeterministic output:\nfirst %q\ngot %q", first, got)
		}
	}
	if len(first) > 512 || !strings.Contains(first, "café") {
		t.Fatalf("bad deterministic excerpt len=%d %q", len(first), first)
	}
}

func TestPackSource_InvalidInputs(t *testing.T) {
	cases := []struct {
		src, q string
		b      int
	}{
		{"", "x", 64}, {"x", "", 64}, {"x", "x", 63}, {"x", "x", 65537},
		{"a\x00b", "x", 64}, {"\xff", "x", 1024},
	}
	for _, c := range cases {
		if _, err := PackSource(c.src, c.q, c.b); err == nil {
			t.Fatalf("expected error for %q %q %d", c.src, c.q, c.b)
		}
	}
}
