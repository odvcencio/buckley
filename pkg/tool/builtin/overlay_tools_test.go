package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/overlay"
)

func TestOverlayTools_DeclAndReadSessionIsolation(t *testing.T) {
	root := t.TempDir()
	claimedDir := filepath.Join(root, "pkg", "a")
	unclaimedDir := filepath.Join(root, "pkg", "b")
	if err := os.MkdirAll(claimedDir, 0o755); err != nil {
		t.Fatalf("mkdir claimed: %v", err)
	}
	if err := os.MkdirAll(unclaimedDir, 0o755); err != nil {
		t.Fatalf("mkdir unclaimed: %v", err)
	}

	claimedFile := filepath.Join(claimedDir, "a.go")
	unclaimedFile := filepath.Join(unclaimedDir, "b.go")
	origA := "package a\n\nfunc Hello() string {\n\treturn \"old\"\n}\n"
	origB := "package b\n\nfunc Untouched() string {\n\treturn \"b\"\n}\n"
	if err := os.WriteFile(claimedFile, []byte(origA), 0o644); err != nil {
		t.Fatalf("write a.go: %v", err)
	}
	if err := os.WriteFile(unclaimedFile, []byte(origB), 0o644); err != nil {
		t.Fatalf("write b.go: %v", err)
	}

	sess, err := overlay.PrepareSession(root, []string{"pkg/a/a.go::decl:Hello"})
	if err != nil {
		t.Fatalf("PrepareSession: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	editDecl := &EditDeclTool{}
	editDecl.SetWorkDir(root)
	editDecl.SetOverlaySession(sess)

	res, err := editDecl.Execute(map[string]any{
		"path":        "pkg/a/a.go",
		"symbol":      "Hello",
		"replacement": "func Hello() string {\n\treturn \"shadow\"\n}",
	})
	if err != nil {
		t.Fatalf("EditDeclTool error: %v", err)
	}
	if !res.Success {
		t.Fatalf("EditDeclTool failed: %s", res.Error)
	}

	// Live disk must remain untouched.
	liveAfter, err := os.ReadFile(claimedFile)
	if err != nil {
		t.Fatalf("read live a.go: %v", err)
	}
	if string(liveAfter) != origA {
		t.Fatalf("live disk modified unexpectedly:\n%s", string(liveAfter))
	}

	// Session ReadDeclTool & ReadFileTool must observe shadow edit.
	readDecl := &ReadDeclTool{}
	readDecl.SetWorkDir(root)
	readDecl.SetOverlaySession(sess)
	dRes, err := readDecl.Execute(map[string]any{
		"path":   "pkg/a/a.go",
		"symbol": "Hello",
	})
	if err != nil || !dRes.Success {
		t.Fatalf("ReadDeclTool failed: err=%v res=%#v", err, dRes)
	}
	if got, _ := dRes.Data["content"].(string); !strings.Contains(got, `"shadow"`) {
		t.Fatalf("ReadDeclTool content = %q, want shadow", got)
	}

	readFile := &ReadFileTool{}
	readFile.SetWorkDir(root)
	readFile.SetOverlaySession(sess)
	fRes, err := readFile.Execute(map[string]any{"path": "pkg/a/a.go"})
	if err != nil || !fRes.Success {
		t.Fatalf("ReadFileTool failed: err=%v res=%#v", err, fRes)
	}
	if got, _ := fRes.Data["content"].(string); !strings.Contains(got, `"shadow"`) {
		t.Fatalf("ReadFileTool content = %q, want shadow", got)
	}

	// BatchEditDeclsTool routes through session.
	batchDecl := &BatchEditDeclsTool{}
	batchDecl.SetWorkDir(root)
	batchDecl.SetOverlaySession(sess)
	bRes, err := batchDecl.Execute(map[string]any{
		"edits": []any{
			map[string]any{
				"path":        "pkg/a/a.go",
				"symbol":      "Hello",
				"replacement": "func Hello() string {\n\treturn \"batch-shadow\"\n}",
			},
		},
	})
	if err != nil || !bRes.Success {
		t.Fatalf("BatchEditDeclsTool failed: err=%v res=%#v", err, bRes)
	}
	fRes, err = readFile.Execute(map[string]any{"path": "pkg/a/a.go"})
	if err != nil || !fRes.Success {
		t.Fatalf("ReadFileTool after batch failed: err=%v res=%#v", err, fRes)
	}
	if got, _ := fRes.Data["content"].(string); !strings.Contains(got, `"batch-shadow"`) {
		t.Fatalf("ReadFileTool after batch = %q, want batch-shadow", got)
	}

	// Unclaimed file must remain readable (live bytes, never 0-byte stubs).
	rbRes, err := readDecl.Execute(map[string]any{"path": "pkg/b/b.go", "symbol": "Untouched"})
	if err != nil || !rbRes.Success {
		t.Fatalf("ReadDeclTool unclaimed failed: err=%v res=%#v", err, rbRes)
	}
	if got, _ := rbRes.Data["content"].(string); !strings.Contains(got, `return "b"`) {
		t.Fatalf("ReadDeclTool unclaimed content = %q, want live content", got)
	}
	fbRes, err := readFile.Execute(map[string]any{"path": "pkg/b/b.go"})
	if err != nil || !fbRes.Success {
		t.Fatalf("ReadFileTool unclaimed failed: err=%v res=%#v", err, fbRes)
	}
	if got, _ := fbRes.Data["content"].(string); !strings.Contains(got, "Untouched") {
		t.Fatalf("ReadFileTool unclaimed content = %q, want live content", got)
	}

	// Unclaimed file write enforcement: BwrapDirs rejects at tool resolution,
	// SnapshotDir / FuseBwrap reject fail-closed at Changes().
	uRes, err := editDecl.Execute(map[string]any{
		"path":        "pkg/b/b.go",
		"symbol":      "Untouched",
		"replacement": "func Untouched() string {\n\treturn \"hacked\"\n}",
	})
	if err != nil {
		t.Fatalf("EditDeclTool unclaimed error: %v", err)
	}
	if sess.Backend() == overlay.BackendBwrapDirs {
		if uRes.Success {
			t.Fatalf("expected EditDeclTool on unclaimed dir to fail under %s", sess.Backend())
		}
		if !strings.Contains(uRes.Error, "outside claimed resources") {
			t.Fatalf("unexpected unclaimed error: %q (backend=%s)", uRes.Error, sess.Backend())
		}
	} else if uRes.Success {
		if _, chErr := sess.Changes(); chErr == nil {
			t.Fatalf("expected %s Changes() to fail closed on unclaimed edit", sess.Backend())
		}
	}
}

func TestOverlayMutation_ToolsRouteThroughSession(t *testing.T) {
	root := t.TempDir()
	claimedDir := filepath.Join(root, "claimed")
	unclaimedDir := filepath.Join(root, "unclaimed")
	if err := os.MkdirAll(claimedDir, 0o755); err != nil {
		t.Fatalf("mkdir claimed: %v", err)
	}
	if err := os.MkdirAll(unclaimedDir, 0o755); err != nil {
		t.Fatalf("mkdir unclaimed: %v", err)
	}
	target := filepath.Join(claimedDir, "doc.txt")
	unclaimed := filepath.Join(unclaimedDir, "other.txt")
	const orig = "line1\nline2\nline3\n"
	if err := os.WriteFile(target, []byte(orig), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.WriteFile(unclaimed, []byte("keep\n"), 0o644); err != nil {
		t.Fatalf("write unclaimed: %v", err)
	}

	sess, err := overlay.PrepareSession(root, []string{"claimed/doc.txt"})
	if err != nil {
		t.Fatalf("PrepareSession: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	writeTool := &WriteFileTool{}
	writeTool.SetWorkDir(root)
	writeTool.SetOverlaySession(sess)

	editTool := &EditFileTool{}
	editTool.SetWorkDir(root)
	editTool.SetOverlaySession(sess)

	insertTool := &InsertTextTool{}
	insertTool.SetWorkDir(root)
	insertTool.SetOverlaySession(sess)

	deleteTool := &DeleteLinesTool{}
	deleteTool.SetWorkDir(root)
	deleteTool.SetOverlaySession(sess)

	searchTool := &SearchReplaceTool{}
	searchTool.SetWorkDir(root)
	searchTool.SetOverlaySession(sess)

	readTool := &ReadFileTool{}
	readTool.SetWorkDir(root)
	readTool.SetOverlaySession(sess)

	// 1. WriteFileTool
	if res, err := writeTool.Execute(map[string]any{"path": "claimed/doc.txt", "content": "alpha\nbeta\ngamma\n"}); err != nil || !res.Success {
		t.Fatalf("WriteFileTool failed: err=%v res=%#v", err, res)
	}
	// 2. EditFileTool
	if res, err := editTool.Execute(map[string]any{"path": "claimed/doc.txt", "old_string": "beta", "new_string": "BETA"}); err != nil || !res.Success {
		t.Fatalf("EditFileTool failed: err=%v res=%#v", err, res)
	}
	// 3. InsertTextTool
	if res, err := insertTool.Execute(map[string]any{"path": "claimed/doc.txt", "line": 2, "text": "INSERTED"}); err != nil || !res.Success {
		t.Fatalf("InsertTextTool failed: err=%v res=%#v", err, res)
	}
	// 4. DeleteLinesTool
	if res, err := deleteTool.Execute(map[string]any{"path": "claimed/doc.txt", "start_line": 4, "end_line": 4}); err != nil || !res.Success {
		t.Fatalf("DeleteLinesTool failed: err=%v res=%#v", err, res)
	}
	// 5. SearchReplaceTool
	if res, err := searchTool.Execute(map[string]any{"path": "claimed/doc.txt", "search": "BETA", "replace": "DELTA"}); err != nil || !res.Success {
		t.Fatalf("SearchReplaceTool failed: err=%v res=%#v", err, res)
	}

	// Verify live disk untouched.
	live, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read live target: %v", err)
	}
	if string(live) != orig {
		t.Fatalf("live disk changed:\ngot:\n%s\nwant:\n%s", string(live), orig)
	}

	// Verify shadow content via ReadFileTool.
	rRes, err := readTool.Execute(map[string]any{"path": "claimed/doc.txt"})
	if err != nil || !rRes.Success {
		t.Fatalf("ReadFileTool failed: err=%v res=%#v", err, rRes)
	}
	content, _ := rRes.Data["content"].(string)
	if !strings.Contains(content, "INSERTED") || !strings.Contains(content, "DELTA") {
		t.Fatalf("unexpected shadow content:\n%s", content)
	}

	// Unclaimed write refused under BwrapDirs.
	if sess.Backend() == overlay.BackendBwrapDirs {
		res, err := writeTool.Execute(map[string]any{"path": "unclaimed/other.txt", "content": "nope"})
		if err != nil {
			t.Fatalf("WriteFileTool unclaimed err: %v", err)
		}
		if res.Success || !strings.Contains(res.Error, "outside claimed resources") {
			t.Fatalf("expected unclaimed refusal, got res=%#v", res)
		}
	}
}
