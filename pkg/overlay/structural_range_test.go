package overlay

import (
	"slices"
	"strings"
	"testing"
)

func TestStructuralLineRange_Bounds(t *testing.T) {
	lines := strings.Split("one\n\nthree\n", "\n")
	for _, tc := range []struct {
		start, end int
		want       []string
	}{
		{-1, 1, []string{"one"}}, {2, 2, nil}, {3, 9, []string{"three", ""}},
		{5, 7, nil}, {2, 1, nil}, {1, 0, nil}, {1, 3, []string{"one", "", "three"}},
	} {
		if got := structuralLineRange(lines, tc.start, tc.end); !slices.Equal(got, tc.want) {
			t.Errorf("[%d,%d] = %q, want %q", tc.start, tc.end, got, tc.want)
		}
	}
}

func BenchmarkStructuralLineRanges(b *testing.B) {
	before := []byte(strings.Repeat("func Sample() int { return 1 }\n", 2000))
	after := []byte(strings.Repeat("func Sample() int { return 2 }\n", 2000))
	b.ReportAllocs()
	for b.Loop() {
		left, right := strings.Split(string(before), "\n"), strings.Split(string(after), "\n")
		changes := 0
		for n := 1; n <= 2000; n += 10 {
			if !slices.Equal(structuralLineRange(left, n, n+4), structuralLineRange(right, n, n+4)) {
				changes++
			}
		}
		if changes != 200 {
			b.Fatal(changes)
		}
	}
}
