package commandoutput

import (
	"strings"
	"testing"
)

func TestCapture_FinishLargeTruncatedUTF8(t *testing.T) {
	const marker = "\n... (output omitted) ...\n"
	for _, input := range []string{
		strings.Repeat("界", 100) + "tail",
		strings.Repeat("\xff\xfe", 100) + "tail",
	} {
		for _, limit := range []int{len(marker) + 1, len(marker) + 2, 64} {
			capture := NewCapture(limit)
			_, _ = capture.Write([]byte(input))
			got, truncated := capture.Finish()
			if !truncated || len(got) > limit {
				t.Fatalf("limit=%d: got %q truncated=%t", limit, got, truncated)
			}
			if !strings.Contains(got, marker) {
				t.Fatalf("limit=%d: missing omission marker in %q", limit, got)
			}
		}
	}
}

func BenchmarkCapture_FinishLargeTruncated(b *testing.B) {
	input := []byte(strings.Repeat("界", 1<<16))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		capture := NewCapture(1024)
		_, _ = capture.Write(input)
		_, _ = capture.Finish()
	}
}
