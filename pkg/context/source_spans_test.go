package context

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPackSourceWithSpans_LargeMinifiedLine(t *testing.T) {
	src := strings.Repeat("x", 4000) + "needleZz" + strings.Repeat("y", 4000) + "\n"
	out, err := PackSourceWithSpans(src, "needleZz", 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > 200 || !utf8.ValidString(out) {
		t.Fatalf("len=%d valid=%v out=%q", len(out), utf8.ValidString(out), out)
	}
	off := strings.Index(src, "needleZz")
	if !strings.Contains(out, "1: @"+strconv.Itoa(off)+": ") {
		t.Fatalf("missing line/offset prefix:\n%s", out)
	}
	if !strings.Contains(out, "needleZz") || !strings.Contains(out, "…") {
		t.Fatalf("missing match or omission markers:\n%s", out)
	}
}

func TestPackSourceWithSpans_MultibyteOffsets(t *testing.T) {
	src := "héllo😀wörld\n" + strings.Repeat("é", 300) + "cible42" + strings.Repeat("😀", 300) + "\n"
	out, err := PackSourceWithSpans(src, "cible42", 180)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > 180 || !utf8.ValidString(out) {
		t.Fatalf("len=%d valid=%v", len(out), utf8.ValidString(out))
	}
	want := "@" + strconv.Itoa(strings.Index(src, "cible42")) + ":"
	if !strings.Contains(out, "2: "+want) || !strings.Contains(out, "cible42") {
		t.Fatalf("want %q in:\n%s", want, out)
	}
}

func TestPackSourceWithSpans_LaterLine(t *testing.T) {
	var b strings.Builder
	b.WriteString(strings.Repeat("a", 2000) + "\n")
	b.WriteString(strings.Repeat("b", 2000) + "\n")
	b.WriteString(strings.Repeat("c", 1500) + "profond" + strings.Repeat("d", 1500) + "\n")
	src := b.String()
	out, err := PackSourceWithSpans(src, "profond", 160)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "3: @"+strconv.Itoa(strings.Index(src, "profond"))+":") {
		t.Fatalf("expected line 3 excerpt:\n%s", out)
	}
	if len(out) > 160 || !utf8.ValidString(out) {
		t.Fatalf("len=%d valid=%v", len(out), utf8.ValidString(out))
	}
}

func TestPackSourceWithSpans_AbsentMatchesPackSource(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 60; i++ {
		b.WriteString("alpha beta gamma filler line number value\n")
	}
	b.WriteString("delta epsilon zeta\n")
	src := b.String()
	got, err := PackSourceWithSpans(src, "absentzzz", 300)
	if err != nil {
		t.Fatal(err)
	}
	want, err := PackSource(src, "absentzzz", 300)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("absent query should preserve PackSource:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestPackSourceWithSpans_StrictBounds(t *testing.T) {
	src := strings.Repeat("é", 2000) + "zz9" + strings.Repeat("q", 2000) + "\n"
	for _, budget := range []int{64, 65, 100, 450} {
		out, err := PackSourceWithSpans(src, "zz9", budget)
		if err != nil {
			t.Fatalf("budget %d: %v", budget, err)
		}
		if len(out) > budget {
			t.Fatalf("budget %d: len %d exceeds budget: %q", budget, len(out), out)
		}
		if !utf8.ValidString(out) {
			t.Fatalf("budget %d: invalid utf8 %q", budget, out)
		}
		if !strings.Contains(out, "zz9") {
			t.Fatalf("budget %d: missing match: %q", budget, out)
		}
	}
}

func TestPackSourceWithSpans_SmallSourceUnchanged(t *testing.T) {
	src := "short source\nneedle here\n"
	got, err := PackSourceWithSpans(src, "needle", 450)
	if err != nil {
		t.Fatal(err)
	}
	if got != src {
		t.Fatalf("small source should pass through, got %q", got)
	}
}
