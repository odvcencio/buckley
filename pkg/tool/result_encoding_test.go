package tool

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestSetResultEncoding_ConcurrentChangesPreserveCompletePayloads(t *testing.T) {
	t.Cleanup(func() { SetResultEncoding(true) })
	result := &builtin.Result{Success: true, Data: map[string]any{"output": strings.Repeat("Observed \\\"result\\\" 🎉\n", 2048)}}
	cases := []struct {
		name   string
		encode func() (string, error)
		want   map[string]bool
	}{
		{"full result", func() (string, error) { return NewResultCodec().MarshalString(result) }, map[string]bool{}},
		{"model result", func() (string, error) { return ToModelOutputWithLimit(result, 0) }, map[string]bool{}},
		{"bounded model result", func() (string, error) { return ToModelOutputWithLimit(result, 2048) }, map[string]bool{}},
	}
	for _, useToon := range []bool{false, true} {
		SetResultEncoding(useToon)
		for _, tc := range cases {
			output, err := tc.encode()
			if err != nil {
				t.Fatal(err)
			}
			tc.want[output] = true
		}
	}
	start, stop := make(chan struct{}), make(chan struct{})
	var readers, writer sync.WaitGroup
	writer.Go(func() {
		<-start
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				SetResultEncoding(i%2 == 0)
			}
		}
	})
	for range 4 {
		readers.Go(func() {
			<-start
			for range 32 {
				for _, tc := range cases {
					output, err := tc.encode()
					if err != nil || !tc.want[output] {
						t.Errorf("%s returned mixed encoding or an error: bytes=%d error=%v", tc.name, len(output), err)
						return
					}
				}
			}
		})
	}
	close(start)
	readers.Wait()
	close(stop)
	writer.Wait()
}

var originalBytesRe = regexp.MustCompile(`original_bytes"?\s*[:=]\s*(\d+)`)

func TestToModelOutputWithLimit_OversizedSimpleTextFieldBothCodecs(t *testing.T) {
	t.Cleanup(func() { SetResultEncoding(true) })
	const limit = 2048
	for _, field := range []string{"output", "stdout", "content"} {
		raw := "HEADMARK-" + strings.Repeat("🎉", 3000) + "-TAILMARK"
		for _, useToon := range []bool{false, true} {
			SetResultEncoding(useToon)
			data := map[string]any{
				field:                  raw,
				"count":                7,
				"ok":                   true,
				"stdout_evidence_id":   "ev-stdout-123",
				"stderr_evidence_id":   "ev-stderr-456",
				"stdout_omitted_bytes": int64(42),
			}
			result := &builtin.Result{Success: true, Data: data}
			out, err := ToModelOutputWithLimit(result, limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(out) > limit {
				t.Fatalf("toon=%t field=%s: %d bytes over limit", useToon, field, len(out))
			}
			if !utf8.ValidString(out) {
				t.Fatalf("toon=%t field=%s: invalid UTF-8", useToon, field)
			}
			for _, want := range []string{"original_field", field, "truncated", "HEADMARK-", "-TAILMARK", "ev-stdout-123", "ev-stderr-456", "42", "7"} {
				if !strings.Contains(out, want) {
					t.Fatalf("toon=%t field=%s: missing %q in %q", useToon, field, want, out)
				}
			}
			m := originalBytesRe.FindStringSubmatch(out)
			if m == nil {
				t.Fatalf("toon=%t field=%s: no original_bytes in %q", useToon, field, out)
			}
			if got, _ := strconv.Atoi(m[1]); got != len(raw) {
				t.Fatalf("toon=%t field=%s: original_bytes=%d want raw %d", useToon, field, got, len(raw))
			}
			if data[field] != raw || len(data) != 6 {
				t.Fatalf("toon=%t field=%s: original mutated: %v", useToon, field, data)
			}
		}
	}
}

func TestToModelOutputWithLimit_StructuredOtherFieldSkipsSimpleFastPath(t *testing.T) {
	t.Cleanup(func() { SetResultEncoding(true) })
	const limit = 2048
	raw := strings.Repeat("x", 9000)
	data := map[string]any{"output": raw, "nested": map[string]any{"keep": "NESTEDVALUE"}}
	for _, useToon := range []bool{false, true} {
		SetResultEncoding(useToon)
		out, err := ToModelOutputWithLimit(&builtin.Result{Success: true, Data: data}, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) > limit || !utf8.ValidString(out) {
			t.Fatalf("toon=%t: len=%d valid=%t", useToon, len(out), utf8.ValidString(out))
		}
		if strings.Contains(out, "original_field") {
			t.Fatalf("toon=%t: structured payload took simple fast path: %q", useToon, out)
		}
		if data["output"] != raw {
			t.Fatalf("toon=%t: original mutated", useToon)
		}
	}
}

func BenchmarkResultEncoding(b *testing.B) {
	b.Cleanup(func() { SetResultEncoding(true) })
	b.Run("toggle", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			SetResultEncoding(i%2 == 0)
		}
	})
	for _, useToon := range []bool{false, true} {
		name := "json"
		if useToon {
			name = "toon"
		}
		b.Run(name, func(b *testing.B) {
			SetResultEncoding(useToon)
			result := &builtin.Result{Success: true, Data: map[string]any{"passed": 3, "output": "Tests passed."}}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := ToModelOutput(result); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
