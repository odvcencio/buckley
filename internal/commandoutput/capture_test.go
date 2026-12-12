package commandoutput

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCapture_ChunkingAndUTF8(t *testing.T) {
	for _, limit := range []int{1, 2, 3, 24, 25, 128, 2048} {
		for _, input := range []string{"", "short", strings.Repeat("界", 1000) + "final", strings.Repeat("\xff\xfe", 1000) + "final"} {
			t.Run(fmt.Sprintf("limit_%d/bytes_%d", limit, len(input)), func(t *testing.T) {
				var reference string
				for _, chunk := range []int{1, 7, 8192} {
					capture := NewCapture(limit)
					for offset := 0; offset < len(input); offset += chunk {
						part := input[offset:min(offset+chunk, len(input))]
						if n, err := capture.Write([]byte(part)); n != len(part) || err != nil {
							t.Fatalf("write=%d, %v", n, err)
						}
					}
					text, truncated := capture.Finish()
					if len(text) > limit || !utf8.ValidString(text) || capture.TotalBytes() != int64(len(input)) || (len(input) > limit && !truncated) {
						t.Fatalf("limit=%d bytes=%d valid=%t total=%d truncated=%t", limit, len(text), utf8.ValidString(text), capture.TotalBytes(), truncated)
					}
					if len(input) <= limit && utf8.ValidString(input) && (text != input || truncated) {
						t.Fatalf("small output changed: %q", text)
					}
					if chunk == 1 {
						reference = text
					} else if text != reference {
						t.Fatal("output depends on write chunking")
					}
				}
			})
		}
	}
}

func TestCapture_RingPreservesHeadTailAcrossWrites(t *testing.T) {
	const marker = "\n... (output omitted) ...\n"
	for _, limit := range []int{24, 25, 64, 128, 2048} {
		for _, size := range []int{0, 1, limit - 1, limit, limit + 1, 3*limit + 5, 10000} {
			for _, chunk := range []int{1, 7, 64, 1024, 8192} {
				input := make([]byte, size)
				for i := range input {
					input[i] = byte('a' + i%26)
				}
				capture := NewCapture(limit)
				for offset := 0; offset < len(input); offset += chunk {
					end := min(offset+chunk, len(input))
					if n, err := capture.Write(input[offset:end]); n != end-offset || err != nil {
						t.Fatalf("write=%d,%v", n, err)
					}
				}
				text, truncated := capture.Finish()
				if capture.TotalBytes() != int64(size) {
					t.Fatalf("total=%d want %d", capture.TotalBytes(), size)
				}
				if size <= limit {
					if truncated || text != string(input) {
						t.Fatalf("limit=%d size=%d chunk=%d small changed truncated=%t %q", limit, size, chunk, truncated, text)
					}
					continue
				}
				if !truncated {
					t.Fatalf("limit=%d size=%d not truncated", limit, size)
				}
				if limit <= len(marker) {
					want := string(input[:(limit+1)/2]) + string(input[len(input)-limit/2:])
					if text != want {
						t.Fatalf("limit=%d size=%d chunk=%d got %q want suffix %q", limit, size, chunk, text, want)
					}
					continue
				}
				headBytes := (limit - len(marker) + 1) / 2
				tailBytes := limit - len(marker) - headBytes
				want := string(input[:headBytes]) + marker + string(input[len(input)-tailBytes:])
				if text != want {
					t.Fatalf("limit=%d size=%d chunk=%d\ngot  %q\nwant %q", limit, size, chunk, text, want)
				}
			}
		}
	}
}

func BenchmarkCapture_Write1024To256KiB(b *testing.B) {
	payload := make([]byte, 1024)
	for i := range payload {
		payload[i] = byte('a' + i%26)
	}
	capture := NewCapture(256 << 10)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := capture.Write(payload); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if text, truncated := capture.Finish(); truncated != (b.N > 256) || len(text) > 256<<10 {
		b.Fatalf("truncated=%t len=%d", truncated, len(text))
	}
}
