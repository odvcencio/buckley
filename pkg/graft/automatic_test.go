package graft

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/odvcencio/graft/pkg/repo"
)

func writeFile(t *testing.T, root, name, content string) string {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func claimFor(t *testing.T, root, rel string) ClaimStatus {
	t.Helper()
	st, err := WorkspaceStatus(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range st.Claims {
		if c.File == rel {
			return c
		}
	}
	t.Fatalf("no claim for %q in %+v", rel, st.Claims)
	return ClaimStatus{}
}

func TestAutomatic_LockEditFileFallbackAndLockFilesRollback(t *testing.T) {
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatal(err)
	}
	goBefore := "package sample\n"
	goAfter := goBefore + "\nfunc Added() {}\n"
	goPath := writeFile(t, root, "sample.go", goAfter)
	plainBefore := "hello\n"
	plainAfter := "hello world\n"
	plainPath := writeFile(t, root, "LICENSE", plainAfter)

	w := newTestWorker(t, root, "id", "group")
	for _, tc := range []struct{ path, rel, before, after string }{
		{goPath, "sample.go", goBefore, goAfter},
		{plainPath, "LICENSE", plainBefore, plainAfter},
	} {
		unlock, err := w.LockEdit(tc.path)
		if err != nil {
			t.Fatalf("LockEdit %s: %v", tc.rel, err)
		}
		if err := w.ValidateEdit(tc.path, tc.before, tc.after); err != nil {
			t.Fatalf("ValidateEdit %s: %v", tc.rel, err)
		}
		if err := unlock(); err != nil {
			t.Fatal(err)
		}
		c := claimFor(t, root, tc.rel)
		if c.Level != "file" || c.EntityKey != "file:"+tc.rel {
			t.Fatalf("%s: want file-level fallback, got %+v", tc.rel, c)
		}
	}

	// Explicit worker may only edit its named file.
	writeFile(t, root, "owned.txt", "owned\n")
	otherPath := writeFile(t, root, "other.txt", "other\n")
	exp, err := BeginWorker(root, "exp", "group", []string{"owned.txt"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exp.Close() }()
	if unlock, err := exp.LockEdit(otherPath); err == nil {
		_ = unlock()
		t.Fatal("LockEdit unrelated path: want error for explicit worker")
	}

	// Multi-file rollback: A owns a.txt, B owns z.txt (late, alphabetically last).
	aPath := writeFile(t, root, "a.txt", "a\n")
	bPath := writeFile(t, root, "b.txt", "b\n")
	zPath := writeFile(t, root, "z.txt", "z\n")
	wa := newTestWorker(t, root, "wa", "group")
	wb := newTestWorker(t, root, "wb", "group")
	unlockA, err := wa.LockFiles([]string{aPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := unlockA(); err != nil {
		t.Fatal(err)
	}
	unlockB, err := wb.LockFiles([]string{zPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := unlockB(); err != nil {
		t.Fatal(err)
	}
	if unlock, err := wa.LockFiles([]string{aPath, bPath, zPath}); err == nil {
		_ = unlock()
		t.Fatal("LockFiles with conflicting z.txt: want error")
	}
	st, err := WorkspaceStatus(root)
	if err != nil {
		t.Fatal(err)
	}
	hasA, hasBByA := false, false
	for _, c := range st.Claims {
		if c.File == "a.txt" && c.Agent == wa.ID() {
			hasA = true
		}
		if c.File == "b.txt" && c.Agent == wa.ID() {
			hasBByA = true
		}
	}
	if !hasA {
		t.Fatalf("earlier claim for a.txt by A not preserved: %+v", st.Claims)
	}
	if hasBByA {
		t.Fatalf("b.txt claim by A not rolled back: %+v", st.Claims)
	}
	if c := claimFor(t, root, "z.txt"); c.Agent == wa.ID() {
		t.Fatalf("z.txt should remain blocked by B, got %+v", c)
	}
}
