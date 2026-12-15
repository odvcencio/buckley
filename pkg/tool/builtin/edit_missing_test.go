package builtin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditFileTool_RejectionFeedback(t *testing.T) {
	const first = "edit 1: old_string not found in file. Reread the relevant range using read_file with line_numbers:false and copy its decoded content exactly, including whitespace; do not guess indentation or copy line-number prefixes."
	const staged = "edit 2: old_string not found in the staged text after preceding batch edits. The file remains unchanged; reread the original text using read_file with line_numbers:false and account for preceding replacements before retrying."
	const source = "package sample\nfunc run() {\n return 4\n}\n// PRIVATE_SOURCE_CONTENT\n"
	for _, tc := range []struct {
		name, old, want string
		batch           bool
	}{
		{"wrong-indentation", "func run() {\n\treturn 4\n}", first, false},
		{"retained-number-separator", "func run() {\n  return 4\n}", first, false},
		{"serialized-escapes", "func run() {\\n\\treturn 4\\n}", first, false},
		{"number-prefixes", "2: func run() {\n3:  return 4\n4: }", first, false},
		{"no-source-echo", "PRIVATE_SOURCE_CONTENT_NOT_PRESENT", first, false},
		{"removed-by-preceding-edit", "return 4", staged, true},
	} {
		for _, preview := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/preview=%t", tc.name, preview), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "sample.go")
				if err := os.WriteFile(path, []byte(source), 0600); err != nil {
					t.Fatal(err)
				}
				params := map[string]any{"path": path, "old_string": tc.old, "new_string": "replacement"}
				if tc.batch {
					params = map[string]any{"path": path, "edits": []any{
						map[string]any{"old_string": "return 4", "new_string": "return 8"},
						map[string]any{"old_string": tc.old, "new_string": "replacement"},
					}}
				}
				result, err := (&EditFileTool{ShowDiffPreview: preview}).Execute(params)
				if err != nil || result == nil || result.Success || result.NeedsApproval || result.Error != tc.want {
					t.Fatalf("result=%+v err=%v, want %q rejection", result, err, tc.want)
				}
				if strings.Contains(result.Error, "PRIVATE_SOURCE_CONTENT") {
					t.Fatal("error echoed source or supplied text")
				}
				actual, err := os.ReadFile(path)
				if err != nil || string(actual) != source {
					t.Fatalf("rejection changed bytes: %q %v", actual, err)
				}
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatalf("rejection changed mode: %v %v", info, err)
				}
			})
		}
	}
}

func TestEditFileTool_MismatchLocationHints(t *testing.T) {
	const source = "package sample\n\n// SECRET_HEADER\nfunc alpha() int {\n\treturn 1\n}\n\nfunc beta() int {\n\tx := 10\n\ty := 20\n\treturn x + y\n}\n"
	path := filepath.Join(t.TempDir(), "sample.go")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	assertNoSourceLeak := func(res *Result) {
		t.Helper()
		if strings.Contains(res.Error, "SECRET_HEADER") {
			t.Fatalf("error leaked source content: %q", res.Error)
		}
		for k, v := range res.Data {
			if s, ok := v.(string); ok {
				t.Fatalf("mismatch hint key %q unexpectedly carried string value %q", k, s)
			}
		}
	}

	t.Run("whitespace_only_mismatch", func(t *testing.T) {
		res, err := (&EditFileTool{}).Execute(map[string]any{
			"path":       path,
			"old_string": "func beta() int {\n    x := 10\n    y := 20\n    return x + y\n}",
			"new_string": "func beta() int { return 0 }",
		})
		if err != nil || res == nil || res.Success {
			t.Fatalf("expected failure, got res=%+v err=%v", res, err)
		}
		assertNoSourceLeak(res)
		if res.Data["whitespace_only_mismatch"] != true {
			t.Fatalf("expected whitespace_only_mismatch=true, got %+v", res.Data)
		}
		if res.Data["closest_match_start_line"] != 8 || res.Data["closest_match_end_line"] != 12 {
			t.Fatalf("unexpected match lines: %+v", res.Data)
		}
		if res.Data["suggested_read_start_line"] != 6 || res.Data["suggested_read_end_line"] != 12 {
			t.Fatalf("unexpected suggested read range: %+v", res.Data)
		}
	})

	t.Run("fuzzy_partial_match_and_line_prefix_flag", func(t *testing.T) {
		res, err := (&EditFileTool{}).Execute(map[string]any{
			"path":       path,
			"old_string": "8: func beta() int {\n9: \tx := 99\n10: \ty := 20\n11: \treturn x + y\n12: }",
			"new_string": "noop",
		})
		if err != nil || res == nil || res.Success {
			t.Fatalf("expected failure, got res=%+v err=%v", res, err)
		}
		assertNoSourceLeak(res)
		if res.Data["line_number_prefix_detected"] != true {
			t.Fatalf("expected line_number_prefix_detected=true, got %+v", res.Data)
		}
	})

	t.Run("partial_drift_locates_block", func(t *testing.T) {
		res, err := (&EditFileTool{}).Execute(map[string]any{
			"path":       path,
			"old_string": "func beta() int {\n\tx := 999\n\ty := 20\n\treturn x + y\n}",
			"new_string": "noop",
		})
		if err != nil || res == nil || res.Success {
			t.Fatalf("expected failure, got res=%+v err=%v", res, err)
		}
		assertNoSourceLeak(res)
		if res.Data["closest_match_start_line"] != 8 || res.Data["matched_lines"].(int) < 3 {
			t.Fatalf("expected near-match around line 8, got %+v", res.Data)
		}
	})

	t.Run("completely_absent_returns_nil_data", func(t *testing.T) {
		res, err := (&EditFileTool{}).Execute(map[string]any{
			"path":       path,
			"old_string": "totally_unrelated_identifier_nowhere_in_file",
			"new_string": "noop",
		})
		if err != nil || res == nil || res.Success {
			t.Fatalf("expected failure, got res=%+v err=%v", res, err)
		}
		if res.Data != nil {
			t.Fatalf("expected nil Data for unrelated query, got %+v", res.Data)
		}
	})
}
