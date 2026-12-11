package toolargs

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestNormalizeObject_Literal(t *testing.T) {
	got, err := NormalizeObject(` {"path":"a.go","content":"hi"} `)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"path":"a.go","content":"hi"}` {
		t.Fatalf("got %s", got)
	}
}

func TestNormalizeObject_Quoted(t *testing.T) {
	got, err := NormalizeObject(`"{\"path\":\"a.go\"}"`)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"path":"a.go"}` {
		t.Fatalf("got %s", got)
	}
}

func TestNormalizeObject_Fenced(t *testing.T) {
	got, err := NormalizeObject("```json\n{\"path\":\"a.go\"}\n```")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"path":"a.go"}` {
		t.Fatalf("got %s", got)
	}
}

func TestNormalizeObject_EmptyAndNull(t *testing.T) {
	for _, in := range []string{"", "  ", "null", `"null"`, "```json\nnull\n```"} {
		got, err := NormalizeObject(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if string(got) != "{}" {
			t.Fatalf("%q: got %s", in, got)
		}
	}
}

func TestNormalizeObject_NonObject(t *testing.T) {
	for _, in := range []string{`[]`, `[{"a":1}]`, `"text"`, `123`, `true`, `"[1]"`} {
		if _, err := NormalizeObject(in); err == nil {
			t.Fatalf("%q: expected error", in)
		}
	}
}

func TestNormalizeObject_Overflow(t *testing.T) {
	if _, err := NormalizeObject(`{"n":1e999}`); err == nil {
		t.Fatal("expected overflow error")
	}
}

func TestNormalizeObject_Trailing(t *testing.T) {
	for _, in := range []string{`{"a":1} {"b":2}`, `{"a":1} garbage`, `null null`} {
		if _, err := NormalizeObject(in); err == nil {
			t.Fatalf("%q: expected error", in)
		}
	}
}

func TestNormalizeObject_Malformed(t *testing.T) {
	for _, in := range []string{`{`, `{"a":}`, `{"a":1`, `{"a":[1,]}`, "```json\n{\"a\":1}"} {
		if _, err := NormalizeObject(in); err == nil {
			t.Fatalf("%q: expected error", in)
		}
	}
}

func TestNormalizeObject_DuplicateKeys(t *testing.T) {
	cases := []string{
		`{"a":1,"a":2}`,
		`{"a":1,"\u0061":2}`,
		`{"outer":{"b":1,"b":2}}`,
		`{"arr":[{"b":1,"b":2}]}`,
		`{"arr":[[[{"b":1,"b":2}]]]}`,
	}
	for _, in := range cases {
		if _, err := NormalizeObject(in); !errors.Is(err, ErrDuplicateObjectKey) {
			t.Fatalf("%q: got %v, want ErrDuplicateObjectKey", in, err)
		}
	}
}

func TestNormalizeObject_EscapedBackslashKeyDistinct(t *testing.T) {
	in := `{"a":1,"\\u0061":2}`
	got, err := NormalizeObject(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != in {
		t.Fatalf("got %s want %s", got, in)
	}
}

func TestNormalizeObject_PreservesRawBytes(t *testing.T) {
	in := "{ \"a\" : [1,  2.50e+10, \"x\\u0061\"], \"b\": null }"
	got, err := NormalizeObject(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != in {
		t.Fatalf("got %q want %q", got, in)
	}
	var v map[string]any
	if err := json.Unmarshal(got, &v); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkNormalizeObject(b *testing.B) {
	payload := `{"path":"pkg/toolargs/object.go","old":"func NormalizeObject(raw string) ([]byte, error) {\\n\\ttrimmed := strings.TrimSpace(raw)\\n}","new":"func NormalizeObject(raw string) ([]byte, error) {\\n\\tdec := json.NewDecoder(strings.NewReader(trimmed))\\n\\treturn validate(dec)\\n}","replace_all":false}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := NormalizeObject(payload)
		if err != nil {
			b.Fatal(err)
		}
		_ = out
	}
}
