package jsonsize

import (
	"encoding/json"
	"testing"
)

func TestPrefix_MatchesMarshal(t *testing.T) {
	var allBytes [256]byte
	for i := range allBytes {
		allBytes[i] = byte(i)
	}
	for _, text := range []string{"", string(allBytes[:]), "aé🌍\u2028\u2029\ufffd\xff\xf0\x80\x81z<>&\n\r\b\t\f\x00\"\\"} {
		encoded, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		if got := EscapedLen(text); got != len(encoded)-2 {
			t.Fatalf("escaped length = %d, want %d", got, len(encoded)-2)
		}
		last, budget := 0, 0
		for end := range text {
			prefix, _ := json.Marshal(text[:end])
			for ; budget < len(prefix)-2; budget++ {
				if got := Prefix(text, budget); got != last {
					t.Fatalf("budget %d gave %d, want %d", budget, got, last)
				}
			}
			last = end
		}
		for ; budget <= len(encoded); budget++ {
			if budget >= len(encoded)-2 {
				last = len(text)
			}
			if got := Prefix(text, budget); got != last {
				t.Fatalf("budget %d gave %d, want %d", budget, got, last)
			}
		}
	}
}
