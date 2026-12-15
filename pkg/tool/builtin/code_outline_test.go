package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/encoding/toon"
	"m31labs.dev/buckley/pkg/overlay"
)

func outlineReply() string {
	return `{"format_version":1,"path":" file.go","language":"go","source_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","source_bytes":80,"coverage":{"definition_kinds":["function"],"tree_has_error":false,"query_truncated":false},"total_symbols":1,"offset":0,"symbols":[{"kind":"function","name":"Read","start_line":2,"end_line":4,"depth":0,"parent_index":-1}]}`
}

func TestCodeOutlineTool_LiteralScopeAndStructuredOutput(t *testing.T) {
	root := t.TempDir()
	record := filepath.Join(t.TempDir(), "args")
	if err := os.WriteFile(filepath.Join(root, " file.go"), []byte("package p\n"), 0600); err != nil {
		t.Fatal(err)
	}
	newCanopyStub(t, "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$OUTLINE_ARGS\"\ncat <<'REPLY'\n"+outlineReply()+"\nREPLY\n")
	tool := &CodeOutlineTool{}
	tool.SetWorkDir(root)
	tool.SetEnv(map[string]string{"OUTLINE_ARGS": record})
	result, err := tool.Execute(map[string]any{"path": " file.go", "limit": 1000, "cursor": "opaque-cursor"})
	if err != nil || !result.Success {
		t.Fatalf("outline: %+v %v", result, err)
	}
	args, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	want := "search\noutline\n--json\n--limit\n100\n--cursor\nopaque-cursor\n--\n file.go\n"
	if string(args) != want {
		t.Fatalf("argv=%q want=%q", args, want)
	}
	if result.Data["language"] != "go" || result.Data["symbols"].([]any)[0].(map[string]any)["name"] != "Read" || result.Data["output"] != nil || result.DisplayData != nil {
		t.Fatalf("lost structured evidence or duplicated payload: %+v", result)
	}
	raw, _ := json.Marshal(result)
	t.Logf("structured_json_bytes=%d symbol=Read start_line=2 end_line=4 literal_path_preserved=true clamped_limit=100 duplicate_output=false", len(raw))
	for _, path := range []string{"../outside.go", filepath.Join(t.TempDir(), "outside.go")} {
		r, err := tool.Execute(map[string]any{"path": path})
		if err != nil || r.Success || !strings.Contains(r.Error, "escapes") {
			t.Fatalf("outside path accepted: %+v %v", r, err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.go")
	if err := os.WriteFile(outside, []byte("package outside\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.go")); err == nil {
		r, _ := tool.Execute(map[string]any{"path": "escape.go"})
		if r.Success {
			t.Fatal("symlink escape accepted")
		}
	}
}
func TestCodeOutlineTool_ProtocolFailures(t *testing.T) {
	for _, tc := range []struct{ name, script, want string }{
		{"invalid_json", "#!/bin/sh\nprintf 'not json'\n", "invalid outline JSON"},
		{"old_format", "#!/bin/sh\nprintf '{\"format_version\":2,\"symbols\":[]}'\n", "unsupported Canopy outline format"},
		{"invalid_row", "#!/bin/sh\nprintf '{\"format_version\":1,\"symbols\":[3]}'\n", "invalid symbol row"},
		{"missing_rows", "#!/bin/sh\nprintf '{\"format_version\":1}'\n", "missing symbol rows"},
		{"unsupported_cli", "#!/bin/sh\nprintf 'unknown command outline' >&2\nexit 1\n", "update the Canopy CLI"},
		{"unsupported_cli_unknown_json_flag", "#!/bin/sh\nprintf 'Error: unknown flag: --json' >&2\nexit 1\n", "update the Canopy CLI"},
		{"oversized", "#!/bin/sh\nhead -c 20000 /dev/zero | tr '\\000' x\n", "exceeded the capture budget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newCanopyStub(t, tc.script)
			tool := &CodeOutlineTool{}
			tool.SetWorkDir(t.TempDir())
			result, err := tool.Execute(map[string]any{"path": "source.go"})
			if err != nil || result.Success || !strings.Contains(result.Error, tc.want) {
				t.Fatalf("failure response: %+v %v", result, err)
			}
		})
	}
}
func TestCodeOutlineTool_ContextCancellation(t *testing.T) {
	newCanopyStub(t, "#!/bin/sh\nsleep 60\n")
	tool := &CodeOutlineTool{}
	tool.SetWorkDir(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := tool.ExecuteWithContext(ctx, map[string]any{"path": "source.go"})
	if err != nil || result.Success || !strings.Contains(result.Error, "context canceled") {
		t.Fatalf("cancellation lost: %+v %v", result, err)
	}
}

func TestCodeOutlineTool_UniformOptionalColumnsPackAsTable(t *testing.T) {
	var reply map[string]any
	if err := json.Unmarshal([]byte(outlineReply()), &reply); err != nil {
		t.Fatal(err)
	}
	first := reply["symbols"].([]any)[0].(map[string]any)
	first["owner"] = "Service"
	second := map[string]any{}
	for key, value := range first {
		if key != "owner" {
			second[key] = value
		}
	}
	second["name"] = "Other"
	reply["symbols"] = []any{first, second}
	reply["total_symbols"] = 2
	raw, _ := json.Marshal(reply)
	newCanopyStub(t, "#!/bin/sh\ncat <<'REPLY'\n"+string(raw)+"\nREPLY\n")
	operation := &CodeOutlineTool{}
	operation.SetWorkDir(t.TempDir())
	result, err := operation.Execute(map[string]any{"path": "source.go"})
	if err != nil || !result.Success {
		t.Fatalf("outline: %+v %v", result, err)
	}
	rows := result.Data["symbols"].([]any)
	if rows[0].(map[string]any)["owner"] != "Service" || rows[1].(map[string]any)["owner"] != "" {
		t.Fatal("owner semantics changed")
	}
	encoded, err := toon.New(true).MarshalString(result)
	if err != nil || !strings.Contains(encoded, "symbols[2]{") {
		t.Fatalf("symbol rows did not pack as a table: %q %v", encoded, err)
	}
	t.Logf("mixed_owner_rows=2 tabular_toon=true owner_semantics_preserved=true encoded_bytes=%d", len(encoded))
}

func TestCodeOutlineTool_InProcessFallbackAndOverlaySession(t *testing.T) {
	// Hide canopy from PATH and keep CANOPY_BIN unset to verify native AST fallback.
	t.Setenv("CANOPY_BIN", "")
	t.Setenv("PATH", t.TempDir())

	root := t.TempDir()
	src := "package p\n\ntype Engine struct{}\n\nfunc (e *Engine) Run(x int) int {\n\treturn x + 1\n}\n"
	if err := os.WriteFile(filepath.Join(root, "engine.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	op := &CodeOutlineTool{}
	op.SetWorkDir(root)
	res, err := op.Execute(map[string]any{"path": "engine.go"})
	if err != nil || !res.Success {
		t.Fatalf("fallback outline failed: res=%+v err=%v", res, err)
	}
	rows, ok := res.Data["symbols"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("unexpected fallback symbols: %+v", res.Data)
	}
	if rows[1].(map[string]any)["name"] != "Run" || rows[1].(map[string]any)["owner"] != "Engine" {
		t.Fatalf("unexpected method row: %+v", rows[1])
	}

	// Outdated canopy CLI returning unknown flag on an existing file also falls back cleanly.
	newCanopyStub(t, "#!/bin/sh\nprintf 'Error: unknown flag: --json\\n' >&2\nexit 1\n")
	resStub, err := op.Execute(map[string]any{"path": "engine.go"})
	if err != nil || !resStub.Success {
		t.Fatalf("outdated CLI fallback failed: res=%+v err=%v", resStub, err)
	}
	if len(resStub.Data["symbols"].([]any)) != 2 {
		t.Fatalf("unexpected outdated CLI fallback rows: %+v", resStub.Data)
	}

	// Overlay session reflects unmerged overlay edits immediately.
	sess, err := overlay.PrepareSession(root, []string{"engine.go"})
	if err != nil {
		t.Fatalf("overlay.PrepareSession: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	hostPath, _, err := sess.ResolveHostPath("engine.go")
	if err != nil {
		t.Fatalf("ResolveHostPath: %v", err)
	}
	if err := os.WriteFile(hostPath, []byte(src+"\nfunc AddedInOverlay() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	op.SetOverlaySession(sess)
	ovRes, err := op.Execute(map[string]any{"path": "engine.go"})
	if err != nil || !ovRes.Success {
		t.Fatalf("overlay outline failed: res=%+v err=%v", ovRes, err)
	}
	ovRows := ovRes.Data["symbols"].([]any)
	if len(ovRows) != 3 || ovRows[2].(map[string]any)["name"] != "AddedInOverlay" {
		t.Fatalf("expected AddedInOverlay in overlay outline, got %+v", ovRows)
	}

	// Even when CANOPY_BIN points to a working external CLI returning bogus symbols,
	// overlay sessions stay routed in-process against the overlay file.
	newCanopyStub(t, "#!/bin/sh\nprintf '{\"format_version\":1,\"symbols\":[{\"kind\":\"function\",\"name\":\"MainDiskOnly\",\"start_line\":1,\"end_line\":1,\"depth\":0,\"parent_index\":-1}]}'\n")
	ovStubRes, err := op.Execute(map[string]any{"path": "engine.go"})
	if err != nil || !ovStubRes.Success {
		t.Fatalf("overlay outline with CANOPY_BIN failed: res=%+v err=%v", ovStubRes, err)
	}
	ovStubRows := ovStubRes.Data["symbols"].([]any)
	if len(ovStubRows) != 3 || ovStubRows[2].(map[string]any)["name"] != "AddedInOverlay" {
		t.Fatalf("expected overlay symbols even with CANOPY_BIN set, got %+v", ovStubRows)
	}
}
