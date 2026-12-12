package hyphae

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

type recordingRunner struct {
	calls         [][]string
	spaces        string
	show          string
	pulse         string
	captured      string
	outPath       string
	templateSpace string
}

func (r *recordingRunner) run(_ context.Context, _ string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string(nil), args...))
	if len(args) >= 2 && args[0] == "spaces" && args[1] == "list" {
		return []byte(r.spaces), nil
	}
	if len(args) > 0 && args[0] == "pulse" {
		return []byte(r.pulse), nil
	}
	if len(args) > 0 && args[0] == "show" {
		return []byte(r.show), nil
	}
	if len(args) > 1 && args[0] == "spore" && args[1] == "new" {
		for i, a := range args {
			if a == "--out" && i+1 < len(args) {
				r.outPath = args[i+1]
			}
		}
		tspace := r.templateSpace
		if tspace == "" {
			tspace = "hypha://m31labs/buckley"
		}
		tmpl := "---\nspace: " + tspace + "\nproposed_writes:\n    - body: |\n        ---\n        space: " + tspace + "\n        ---\n\n        # Test\n\n        Describe the proposal and cite its sources.\n      kind: create_file\n---\n\n# Test\n\nExplain what should change and why.\n"
		if err := os.WriteFile(r.outPath, []byte(tmpl), 0o600); err != nil {
			return nil, err
		}
		return []byte("created"), nil
	}
	if len(args) > 1 && args[0] == "spore" && args[1] == "submit" {
		b, err := os.ReadFile(args[2])
		if err != nil {
			return nil, err
		}
		r.captured = string(b)
		return []byte("submitted"), nil
	}
	return nil, fmt.Errorf("unexpected args %v", args)
}

func workerSpaces() string {
	return `{"data":[{"URI":"hypha://m31labs/buckley","Path":"/tmp/buckley"}]}`
}
func workerDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "buckley")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}
func workerCall(t *testing.T, r *recordingRunner, dir, identity, action, value string) (string, error) {
	t.Helper()
	return workerAction(context.Background(), dir, "hypha://m31labs/buckley", identity, action, value, executableStub(t), r.run)
}

func TestWorkerAction_Pulse(t *testing.T) {
	r := &recordingRunner{spaces: workerSpaces(), pulse: strings.Repeat("\u00e9", 4000)}
	out, err := workerCall(t, r, workerDir(t), "", "pulse", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 2 || strings.Join(r.calls[1], " ") != "pulse --space hypha://m31labs/buckley --window 30d --format text" {
		t.Fatalf("calls=%v", r.calls)
	}
	if len(out) > 6000 || !utf8.ValidString(out) {
		t.Fatalf("len=%d valid=%v", len(out), utf8.ValidString(out))
	}
}

func TestWorkerAction_MissingOrAmbiguousNoExtraCalls(t *testing.T) {
	for name, spaces := range map[string]string{
		"missing":   `{"data":[]}`,
		"ambiguous": `{"data":[{"URI":"hypha://a/buckley","Path":"/a"},{"URI":"hypha://b/buckley","Path":"/b"}]}`,
		"otherpin":  workerSpaces(),
	} {
		r := &recordingRunner{spaces: spaces}
		pin := ""
		if name == "otherpin" {
			pin = "hypha://m31labs/other"
		}
		_, err := workerAction(context.Background(), workerDir(t), pin, "", "pulse", "", executableStub(t), r.run)
		if err == nil {
			t.Fatalf("%s: want error", name)
		}
		if len(r.calls) != 1 || r.calls[0][0] != "spaces" {
			t.Fatalf("%s calls=%v", name, r.calls)
		}
		if name != "otherpin" {
			rr := &recordingRunner{spaces: spaces}
			if _, err := workerAction(context.Background(), workerDir(t), "", "identity://org/user", "report", "x", executableStub(t), rr.run); err == nil {
				t.Fatalf("%s: report want error", name)
			}
			for _, c := range rr.calls {
				if len(c) > 1 && c[0] == "spore" && c[1] == "submit" {
					t.Fatalf("%s: report submitted %v", name, rr.calls)
				}
			}
			if rr.captured != "" {
				t.Fatalf("%s: report captured", name)
			}
		}
	}
}

func TestWorkerAction_Show(t *testing.T) {
	show := `{"data":{"id":"initiative.a","space_id":"m31labs/buckley","title":"Initiative A","summary":"Summary A","status":"active"}}`
	r := &recordingRunner{spaces: workerSpaces(), show: show}
	out, err := workerCall(t, r, workerDir(t), "", "show", "initiative.a")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.calls[1], " ") != "show hypha://m31labs/buckley/object/initiative.a --format json" {
		t.Fatalf("calls=%v", r.calls)
	}
	for _, want := range []string{"initiative.a", "Initiative A", "Summary A", "active"} {
		if !strings.Contains(out, want) {
			t.Fatalf("out %q lacks %q", out, want)
		}
	}
	r2 := &recordingRunner{spaces: workerSpaces(), show: strings.Replace(show, "m31labs/buckley", "other/buckley", 1)}
	if _, err := workerCall(t, r2, workerDir(t), "", "show", "initiative.a"); err == nil {
		t.Fatal("other space accepted")
	}
	r3 := &recordingRunner{spaces: workerSpaces(), show: show}
	if _, err := workerCall(t, r3, workerDir(t), "", "show", "../secret"); err == nil {
		t.Fatal("invalid path accepted")
	}
	if len(r3.calls) != 1 {
		t.Fatalf("invalid path calls=%v", r3.calls)
	}
}

func TestWorkerAction_ReportMismatchedTemplateSpaceNoSubmit(t *testing.T) {
	r := &recordingRunner{spaces: workerSpaces(), templateSpace: "hypha://other/buckley"}
	if _, err := workerCall(t, r, workerDir(t), "identity://org/user", "report", "line1"); err == nil {
		t.Fatal("mismatched template space accepted")
	}
	if r.captured != "" {
		t.Fatal("submitted mismatched template")
	}
	for _, c := range r.calls {
		if len(c) > 1 && c[0] == "spore" && c[1] == "submit" {
			t.Fatalf("submit called %v", r.calls)
		}
	}
}

func TestWorkerAction_ReportSecretNoSubmit(t *testing.T) {
	secret := "api_key=" + strings.Repeat("x", 36)
	for _, tc := range []struct {
		name  string
		pulse string
		val   string
	}{
		{"report", "", secret},
		{"pulse", secret, ""},
	} {
		r := &recordingRunner{spaces: workerSpaces(), pulse: tc.pulse}
		if _, err := workerCall(t, r, workerDir(t), "identity://org/user", tc.name, tc.val); err == nil && tc.name == "report" {
			t.Fatal("secret report accepted")
		} else if err == nil {
			t.Fatal("secret output accepted")
		}
		if r.captured != "" {
			t.Fatalf("%s: captured submission", tc.name)
		}
		for _, c := range r.calls {
			if len(c) > 1 && c[0] == "spore" && (c[1] == "new" || c[1] == "submit") {
				t.Fatalf("%s: spore called %v", tc.name, r.calls)
			}
		}
	}
}

func TestWorkerAction_Report(t *testing.T) {
	dir := workerDir(t)
	r := &recordingRunner{spaces: workerSpaces()}
	value := "line1\n  injected: yes\nline3"
	out, err := workerCall(t, r, dir, "identity://org/user", "report", value)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "submitted") {
		t.Fatalf("out=%q", out)
	}
	if len(r.calls) != 3 {
		t.Fatalf("calls=%v", r.calls)
	}
	if strings.Join(r.calls[1], " ") != "spore new --space hypha://m31labs/buckley --kind report --title Buckley subagent report --out "+r.outPath {
		t.Fatalf("spore call=%v", r.calls[1])
	}
	if strings.Join(r.calls[2], " ") != "spore submit "+r.outPath+" --sign --as identity://org/user --format text" {
		t.Fatalf("submit=%v", r.calls[2])
	}
	s := r.captured
	if s == "" {
		t.Fatal("no captured submission")
	}
	if strings.Contains(s, "Describe the proposal and cite its sources.") {
		t.Fatal("placeholder remains")
	}
	if strings.Contains(s, "Explain what should change and why.") {
		t.Fatal("trailing placeholder remains")
	}
	if !strings.Contains(s, "        line1\n          injected: yes\n        line3") {
		t.Fatalf("not indented:\n%s", s)
	}
	if _, err := os.Stat(r.outPath); !os.IsNotExist(err) {
		t.Fatalf("cleanup err=%v path=%s", err, r.outPath)
	}
	// Identity and control-char validation happen before submit.
	for _, tc := range []struct{ id, val string }{{"", "x"}, {"org/user", "x"}, {"identity://org/user", "bad\x00value"}, {"identity://org/user", "bad\x1fvalue"}} {
		rr := &recordingRunner{spaces: workerSpaces()}
		if _, err := workerCall(t, rr, dir, tc.id, "report", tc.val); err == nil {
			t.Fatalf("accepted id=%q val=%q", tc.id, tc.val)
		}
		for _, c := range rr.calls {
			if len(c) > 1 && c[0] == "spore" && c[1] == "submit" {
				t.Fatalf("submit called %v", rr.calls)
			}
		}
	}
}
