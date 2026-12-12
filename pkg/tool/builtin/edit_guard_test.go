package builtin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeEditGuard struct {
	lockErr       error
	unlockErr     error
	validateErr   error
	lockedPath    string
	validatedPath string
	before        string
	after         string
	unlocks       int
	readsAtLock   string
	path          string
	onFirstLock   func()
}

func (g *fakeEditGuard) LockEdit(absPath string) (func() error, error) {
	g.lockedPath = absPath
	if g.path != "" {
		b, _ := os.ReadFile(g.path)
		g.readsAtLock = string(b)
	}
	if g.lockErr != nil {
		return nil, g.lockErr
	}
	if g.onFirstLock != nil {
		fn := g.onFirstLock
		g.onFirstLock = nil
		fn()
	}
	return func() error { g.unlocks++; return g.unlockErr }, nil
}

func (g *fakeEditGuard) ValidateEdit(absPath, before, after string) error {
	g.validatedPath = absPath
	g.before = before
	g.after = after
	return g.validateErr
}

func TestEditFileTool_GuardLocksValidatesAndUnlocks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &fakeEditGuard{path: path}
	tool := &EditFileTool{Guard: g}
	tool.workDir = dir
	res, err := tool.Execute(map[string]any{"path": path, "old_string": "hello", "new_string": "goodbye"})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected success, got %+v", res)
	}
	if g.lockedPath != path || g.validatedPath != path {
		t.Fatalf("guard paths locked=%q validated=%q want %q", g.lockedPath, g.validatedPath, path)
	}
	if g.before != "hello\n" || g.after != "goodbye\n" {
		t.Fatalf("validate before=%q after=%q", g.before, g.after)
	}
	if g.unlocks != 1 {
		t.Fatalf("unlocks=%d want 1", g.unlocks)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "goodbye\n" {
		t.Fatalf("content=%q", b)
	}
}

func TestEditFileTool_GuardValidateRejectsPreviewAndWrite(t *testing.T) {
	for _, showPreview := range []bool{false, true} {
		dir := t.TempDir()
		path := filepath.Join(dir, "a.txt")
		if err := os.WriteFile(path, []byte("hello\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		g := &fakeEditGuard{validateErr: errors.New("rejected")}
		tool := &EditFileTool{Guard: g, ShowDiffPreview: showPreview}
		tool.workDir = dir
		res, err := tool.Execute(map[string]any{"path": path, "old_string": "hello", "new_string": "goodbye"})
		if err != nil {
			t.Fatalf("Execute error: %v", err)
		}
		if res.Success || !strings.Contains(res.Error, "rejected") {
			t.Fatalf("preview=%v expected rejection, got %+v", showPreview, res)
		}
		if g.unlocks != 1 {
			t.Fatalf("preview=%v unlocks=%d want 1", showPreview, g.unlocks)
		}
		b, _ := os.ReadFile(path)
		if string(b) != "hello\n" {
			t.Fatalf("preview=%v content changed to %q", showPreview, b)
		}
	}
}

func TestEditFileTool_GuardLockErrorSkipsEditAndUnlockErrorPreservesResult(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &fakeEditGuard{lockErr: errors.New("locked")}
	tool := &EditFileTool{Guard: g}
	tool.workDir = dir
	res, err := tool.Execute(map[string]any{"path": path, "old_string": "hello", "new_string": "goodbye"})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if res.Success || !strings.Contains(res.Error, "locked") {
		t.Fatalf("expected lock failure, got %+v", res)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "hello\n" {
		t.Fatalf("content changed to %q", b)
	}

	g2 := &fakeEditGuard{unlockErr: errors.New("unlock failed")}
	tool2 := &EditFileTool{Guard: g2}
	tool2.workDir = dir
	res, err = tool2.Execute(map[string]any{"path": path, "old_string": "hello", "new_string": "goodbye"})
	if err == nil || !strings.Contains(err.Error(), "unlock failed") {
		t.Fatalf("expected unlock err, got %v", err)
	}
	if res == nil || !res.Success {
		t.Fatalf("expected preserved successful result, got %+v", res)
	}
	b, _ = os.ReadFile(path)
	if string(b) != "goodbye\n" {
		t.Fatalf("content=%q", b)
	}
}

func TestEditFileTool_GuardHumanSaveOnFirstLockPreservesOtherEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("hello\nworld\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &fakeEditGuard{path: path, onFirstLock: func() {
		_ = os.WriteFile(path, []byte("hello\nworld\nhuman\n"), 0o644)
	}}
	tool := &EditFileTool{Guard: g}
	tool.workDir = dir
	res, err := tool.Execute(map[string]any{"path": path, "old_string": "hello", "new_string": "goodbye"})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected success, got %+v", res)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "goodbye\nworld\nhuman\n" {
		t.Fatalf("content=%q want human edit preserved", b)
	}
	if g.before != "hello\nworld\nhuman\n" || g.after != "goodbye\nworld\nhuman\n" {
		t.Fatalf("validate before=%q after=%q", g.before, g.after)
	}
	if g.unlocks != 1 {
		t.Fatalf("unlocks=%d want 1 (recompute under lock)", g.unlocks)
	}
}
