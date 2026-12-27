package kernel

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/subagent/kernel/kudacontract"
)

const prefix = "buckley.subagent-contract/v"

func encode(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func payload(v int, fields string) string {
	if fields != "" {
		fields = "," + fields
	}
	return fmt.Sprintf(`{"schema_version":"%s%d"%s}`, prefix, v, fields)
}

func compare(t *testing.T, input string) Result {
	t.Helper()
	want := Decoder{}.Decode(input)
	got := Decoder{UseKuda: true}.Decode(input)
	if got != want {
		t.Fatalf("input %.200q (%d bytes) Go %+v Kuda %+v", input, len(input), want, got)
	}
	return got
}

func check(t *testing.T, raw string, valid bool) Result {
	t.Helper()
	got := compare(t, encode(raw))
	if !got.Present || got.Invalid == valid {
		t.Fatalf("JSON %.200q got %+v, want valid=%t", raw, got, valid)
	}
	return got
}

func TestDecode_Envelope(t *testing.T) {
	for _, s := range []string{"", " \t\n\r", "\u3000\u0085\u00a0"} {
		if got := compare(t, s); got != (Result{}) {
			t.Fatal(got)
		}
	}
	raw := payload(1, "")
	for _, s := range []string{"!", "a", "not-base64", encode(raw) + "=", "ab cd", "a+b/"} {
		if got := compare(t, s); !got.Present || !got.Invalid {
			t.Fatal(s, got)
		}
	}
	if got := compare(t, " \t"+encode(raw)+"\n"); got.Version != 1 {
		t.Fatal(got)
	}
	for _, s := range []string{"{", raw + "{}", raw + " garbage", raw + "\x00", "null", "[]", raw[:len(raw)-1] + ",}", `{"schema_version":1}`} {
		check(t, s, false)
	}
	for _, n := range []int{65535, 65536, 65537} {
		body := payload(1, `"system_prompt":""`)
		body = strings.Replace(body, `:""`, `:"`+strings.Repeat("x", n-len(body))+`"`, 1)
		if len(body) != n {
			t.Fatal(len(body))
		}
		check(t, body, n <= 65536)
		// Also exercise the kernel directly beyond the bridge's input copy limit.
		code := kudacontract.Decode([]byte(encode(body)), make([]byte, 65536), make([]uint32, 16384))
		if (code > 0) != (n <= 65536) || code == 0 {
			t.Fatal(n, code)
		}
	}
	for _, v := range []string{prefix + "5", "other/v1"} {
		raw := fmt.Sprintf(`{"schema_version":%q}`, v)
		check(t, raw, false)
		if got := kudacontract.Decode([]byte(encode(raw)), make([]byte, 65536), nil); got != -3 {
			t.Fatal(got)
		}
	}
}

func TestDecode_Tools(t *testing.T) {
	for _, tc := range []struct {
		fields               string
		present, constrained bool
		count                int
	}{
		{"", false, false, 0}, {`"allowed_tools":null`, false, false, 0}, {`"allowed_tools":[]`, true, false, 0},
		{`"allowed_tools":["a","b"," a ","",null]`, true, false, 2},
		{`"tools_constrained":true`, true, true, 0}, {`"tools_constrained":true,"allowed_tools":null`, true, true, 0},
		{`"allowed_tools":[],"tools_constrained":true`, true, true, 0},
	} {
		got := check(t, payload(1, tc.fields), true)
		if got.AllowedToolsPresent != tc.present || got.ToolsConstrained != tc.constrained || got.AllowedToolsCount != tc.count {
			t.Fatal(tc.fields, got)
		}
	}
	for _, fields := range []string{
		`"source_scope":null`,
		`"source_scope":{}`,
		`"graft_agent_id":"id"`,
		`"graft_resources":["r"]`,
		`"allowed_tools":[" graft_coord "]`,
	} {
		check(t, payload(1, fields), false)
	}
}

func TestDecode_UnicodeAndWhitespace(t *testing.T) {
	check(t, " \n"+payload(1, `"allowed_tools" : [ "\ud83d\ude00" , "😀" , "\u2000" ]`)+"\t", true)
	check(t, payload(1, `"output_schema":"`+strings.Repeat(`\ud83d\ude00`, 64)+`"`), true)
	check(t, payload(1, `"output_schema":"`+strings.Repeat(`\ud83d\ude00`, 64)+`x"`), false)
	check(t, payload(2, `"source_scope":{"files":[{"path":"é"},{"path":"\u00e9"}]}`), false)
	check(t, payload(2, `"source_scope":{"files":[{"path":"a","start_line":0,"end_line":0}]}`), true)
}

func TestDecode_Scope(t *testing.T) {
	check(t, payload(2, ""), false)
	for _, scope := range []string{`{}`, `{"files":[]}`, `{"files":null}`, `{"files":[{"path":"a/b/../c","start_line":1,"end_line":2},{"path":"b"}]}`} {
		check(t, payload(2, `"source_scope":`+scope), true)
	}
	for _, scope := range []string{
		`null`,
		`[]`,
		`{} {}`,
		`{"unknown":0}`,
		`{"files":{}}`,
		`{"files":[null]}`,
		`{"files":[{"path":"a","other":0}]}`,
		`{"files":[{"path":"x/y/../z"},{"path":"x//./z"}]}`,
	} {
		check(t, payload(2, `"source_scope":`+scope), false)
	}
	for _, s := range []string{"", " ", " a", "a\u3000", "a\x00", "a\\b", "C:\\x", "d:file", "/abs", "a/", ".", "..", "../a", "a/..", "a/../../b"} {
		path, _ := json.Marshal(s)
		check(t, payload(2, `"source_scope":{"files":[{"path":`+string(path)+`}]}`), false)
	}
	for _, bounds := range []string{
		`"start_line":null`,
		`"end_line":null`,
		`"start_line":1`,
		`"end_line":1`,
		`"start_line":-1`,
		`"end_line":-1`,
		`"start_line":3,"end_line":2`,
		`"start_line":1.0`,
	} {
		check(t, payload(2, `"source_scope":{"files":[{"path":"a",`+bounds+`}]}`), false)
	}
	var files []string
	for i := 1; i <= 33; i++ {
		files = append(files, fmt.Sprintf(`{"path":"%d"}`, i))
		if i >= 32 {
			check(t, payload(2, `"source_scope":{"files":[`+strings.Join(files, ",")+`]}`), i == 32)
		}
	}
	for _, s := range []string{`"graft_agent_id":"id"`, `"graft_resources":["r"]`, `"allowed_tools":["graft_coord"]`} {
		check(t, payload(2, `"source_scope":{},`+s), false)
	}
}

const ids = `"graft_agent_id":"id","run_id":"run","parent_session_id":"session"`
const explicit = `"tools_constrained":true,"allowed_tools":["graft_coord","edit_file"]`

func TestDecode_Graft(t *testing.T) {
	for _, v := range []int{3, 4} {
		fields := ids
		if v == 3 {
			fields += "," + explicit
		}
		check(t, payload(v, fields), true)
		check(t, payload(v, fields+`,"graft_resources":["pkg/a.go"]`), true)
		for _, val := range []string{"id", "run", "session"} {
			bad := strings.Replace(fields, `:"`+val+`"`, `:"\u2003"`, 1)
			check(t, payload(v, bad), false)
			check(t, payload(v, bad+`,"graft_resources":["r"]`), false)
		}
		for _, s := range []string{
			`"graft_resources":[" "]`,
			`"graft_resources":[null]`,
			`"budget":{"max_tool_calls":-1}`,
			`"source_scope":{"files":[{"path":".."}]}`,
		} {
			check(t, payload(v, fields+","+s), false)
		}
	}
	all := `"tools_constrained":true,"allowed_tools":[" graft_coord ","read_file","search_text","find_files","list_directory","code_outline","find_symbol","run_verification","edit_file"]`
	check(t, payload(3, ids+","+all), true)
	check(t, payload(3, ids+","+explicit+`,"source_scope":null`), true)
	for _, s := range []string{
		explicit + `,"source_scope":{}`,
		strings.Replace(explicit, "true", "false", 1),
		strings.Replace(explicit, "graft_coord", "read_file", 1),
		strings.Replace(explicit, "edit_file", "bash", 1),
		`"tools_constrained":true`,
		`"allowed_tools":["graft_coord"]`,
	} {
		check(t, payload(3, ids+","+s), false)
	}
	for _, s := range []string{
		`"source_scope":{}`,
		`"allowed_tools":[]`,
		`"allowed_tools":null`,
		`"allowed_tools":["bash"]`,
		`"tools_constrained":true`,
	} {
		check(t, payload(4, ids+","+s), true)
	}
	check(t, payload(4, ids+`,"allowed_tools":[" graft_coord "]`), false)
}

func TestDecode_Limits(t *testing.T) {
	for _, name := range []string{"step_cap", "timeout_seconds", "max_tool_calls", "max_model_requests", "max_elapsed_seconds", "max_cost_usd"} {
		field := fmt.Sprintf(`"%s":-1`, name)
		if strings.HasPrefix(name, "max_") {
			field = `"budget":{` + field + `}`
		}
		check(t, payload(1, field), false)
	}
	for _, val := range []string{"1e1000", "1.7976931348623159e308", "-1e-323", "-0.01", "1.", "1e", "01", "NaN", "true"} {
		check(t, payload(1, `"budget":{"max_cost_usd":`+val+`}`), false)
	}
	for _, val := range []string{"-0", "-1e-1000", "0e9999", "1.7976931348623157e308", "1.25", "10.3E+2", "null"} {
		check(t, payload(1, `"budget":{"max_cost_usd":`+val+`}`), true)
	}
	check(t, payload(1, `"step_cap":9223372036854775807`), true)
	for _, val := range []string{"9223372036854775808", "1.5", "1e0", "-01"} {
		check(t, payload(1, `"timeout_seconds":`+val), false)
	}
	for name, n := range map[string]int{"output_schema": 256, "verification_command": 1024} {
		for _, extra := range []string{"", "x"} {
			check(t, payload(1, fmt.Sprintf(`"%s":"\u00a0%s%s\t"`, name, strings.Repeat("é", n/2), extra)), extra == "")
		}
	}
}

func TestDecode_JSON(t *testing.T) {
	for _, s := range []string{
		`"unknown":{"a":[true,false,[],{},1e1000,null,"x"]}`,
		`"budget":{"extra":[1,2,3]}`,
		`"system_prompt":"\uD83D\uDE00\n\t\b\f\r\/\\\""`,
		`"allowed_\u0074ools":["\u0061","a"]`,
		`"SOURCE_SCOPE":null`,
		`"TOOLS_CONSTRAINED":true`,
		`"ſtep_cap":0`,
		`"step_cap":null,"tools_constrained":null`,
	} {
		check(t, payload(1, s), true)
	}
	for _, s := range []string{
		`"unknown":[{},]`,
		`"unknown":{"k":2,}`,
		`"extra":[1 2]`,
		`"unknown":{"k" 2}`,
		`"allowed_tools":[1]`,
		`"tools_constrained":1`,
		`"budget":[]`,
		`"budget":{"MAX_COST_USD":-1}`,
		`"prompt":"\q"`,
		`"system_prompt":"\u000x"`,
		`"STEP_CAP":-1`,
		`"allowed_tools":["graft_\u0063oord"]`,
	} {
		check(t, payload(1, s), false)
	}
	for _, key := range []string{"model", "parent_run_id", "task_id", "tier", "effort", "system_prompt", "approval_posture", "run_id", "parent_session_id", "output_schema", "verification_command", "graft_agent_id"} {
		check(t, payload(1, fmt.Sprintf(`"%s":{}`, key)), false)
	}
	for _, depth := range []int{9999, 10000} {
		check(t, payload(1, `"extra":`+strings.Repeat("[", depth)+strings.Repeat("]", depth)), depth == 9999)
	}
}

// RawURLEncoding ignores CR/LF and unused tail bits. encoding/json accepts
// repeated keys, replaces malformed Unicode, and misses null bounds whose
// casing differs from the raw field check. Kuda fails closed in each case.
func TestDecode_StrictDifferences(t *testing.T) {
	raw := payload(1, "")
	for len(raw)%3 == 0 {
		raw += " "
	}
	s := encode(raw)
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	noncanonical := s[:len(s)-1] + string(alphabet[strings.IndexByte(alphabet, s[len(s)-1])+1])
	for _, input := range []string{
		s[:3] + "\r\n" + s[3:], noncanonical,
		encode(payload(1, `"step_cap":1,"STEP_CAP":2`)),
		encode(payload(1, `"budget":{"max_cost_usd":1,"max_cost_usd":2}`)),
		encode(payload(1, `"model":"\ud800"`)), encode(payload(1, "\"model\":\"\xff\"")),
		encode(payload(2, `"source_scope":{"files":[{"path":"a","START_LINE":null}]}`)),
	} {
		if got := (Decoder{}).Decode(input); got.Invalid || !got.Present {
			t.Fatal(input, got)
		}
		if got := (Decoder{UseKuda: true}).Decode(input); !got.Invalid || !got.Present {
			t.Fatal(input, got)
		}
	}
}

func TestDecode_Randomized(t *testing.T) {
	r := rand.New(rand.NewSource(23))
	pick := func(options ...string) string { return options[r.Intn(len(options))] }
	valid := 0
	for i := 0; i < 3000; i++ {
		v := 1 + r.Intn(4)
		obj := map[string]any{
			"schema_version": prefix + fmt.Sprint(v),
			"step_cap":       r.Intn(100),
			"model":          pick("µ", "a", "😀", "a\n\t", "\x00"),
			"budget":         map[string]any{"max_cost_usd": r.Float64() * 100, "max_tool_calls": r.Intn(100)},
		}
		if v >= 3 {
			obj["run_id"] = fmt.Sprint(i)
			obj["parent_session_id"] = "s"
			obj["graft_agent_id"] = "a"
		}
		if v == 3 {
			obj["allowed_tools"] = []string{"graft_coord", pick("read_file", " edit_file ", "search_text")}
			obj["tools_constrained"] = true
		} else if r.Intn(2) == 0 {
			obj["allowed_tools"] = []string{pick("", "a", "b", "a ", "µ"), "a"}
			obj["tools_constrained"] = r.Intn(2) == 0
		}
		if v == 2 || v == 4 {
			file := map[string]any{
				"path":       pick("x/y", "a/../b", "p//q", "é.go"),
				"start_line": 1, "end_line": r.Intn(99) + 1,
			}
			obj["source_scope"] = map[string]any{"files": []any{file}}
		}
		switch r.Intn(10) {
		case 0:
			delete(obj, pick("schema_version", "source_scope", "run_id", "allowed_tools"))
		case 1:
			obj["budget"] = map[string]any{pick("max_tool_calls", "max_model_requests", "max_elapsed_seconds", "max_cost_usd"): -1}
		case 2:
			obj["allowed_tools"] = []string{pick("graft_coord", "edit_file", "run_shell", " ")}
		case 3:
			obj["source_scope"] = map[string]any{"files": []any{map[string]any{"path": pick("..", "x/", "/x", "a", "./a", "C:x")}}}
		case 4:
			obj["graft_resources"] = []string{pick("a", "", "\u3000")}
		case 5:
			obj["output_schema"] = strings.Repeat("é", r.Intn(260))
		}
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		switch r.Intn(6) {
		case 0:
			b = b[:1+r.Intn(len(b)-1)]
		case 1:
			j := r.Intn(len(b))
			if b[j] < 128 {
				b[j] = "[]!0 ,\n"[r.Intn(7)]
			}
		}
		if got := compare(t, encode(string(b))); !got.Present {
			t.Fatal("mutation lost presence", i)
		} else if !got.Invalid {
			valid++
		}
	}
	if valid < 500 || valid > 2500 {
		t.Fatal(valid)
	}
	t.Logf("3000 comparisons, %d accepted", valid)
}
