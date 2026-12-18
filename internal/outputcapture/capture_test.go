package outputcapture

import (
	"io"
	"strings"
	"testing"
)

func TestBuffer_DrainsPastLimit(t *testing.T) {
	for _, limit := range []int64{-1, 0, 4, 5, 6} {
		b := Buffer{Limit: limit}
		n, err := io.Copy(&b, strings.NewReader("abc"))
		n2, err2 := io.Copy(&b, strings.NewReader("de"))
		want := "abcde"
		if limit == 4 {
			want = "abcd"
		}
		if n+n2 != 5 || err != nil || err2 != nil || b.String() != want || b.Truncated != (limit == 4) {
			t.Fatalf("limit %d: %q truncated=%v errors=%v %v", limit, b.String(), b.Truncated, err, err2)
		}
	}
}
