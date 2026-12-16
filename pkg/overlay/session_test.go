package overlay

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func mustWriteOverlayTestFile(t *testing.T, path string, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func runWrappedOverlayCommand(t *testing.T, s *Session, script string) (string, error) {
	t.Helper()
	bin, args, cwd := s.WrapCommand("sh", []string{"-c", script})
	cmd := exec.Command(bin, args...)
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func findOverlayChange(t *testing.T, changes []FileChange, rel string) *FileChange {
	t.Helper()
	for i := range changes {
		if changes[i].RelPath == rel {
			return &changes[i]
		}
	}
	t.Fatalf("change %q not found in %+v", rel, changes)
	return nil
}

func readOverlayTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDetectBwrap(t *testing.T) {
	got := DetectBwrap()
	if _, err := exec.LookPath("bwrap"); err != nil && got {
		t.Fatalf("DetectBwrap returned true but bwrap is not in PATH")
	}
	if !Available() {
		t.Fatal("Available should always report true (snapshot fallback)")
	}
	// Idempotent / cached.
	if again := DetectBwrap(); again != got {
		t.Fatalf("DetectBwrap not stable: %v then %v", got, again)
	}
}

func TestDetectFuseOverlayFS(t *testing.T) {
	got := DetectFuseOverlayFS()
	if got {
		if _, err := exec.LookPath("fuse-overlayfs"); err != nil {
			t.Fatalf("DetectFuseOverlayFS returned true but fuse-overlayfs is not in PATH")
		}
		if _, err := exec.LookPath("fusermount3"); err != nil {
			if _, err2 := exec.LookPath("fusermount"); err2 != nil {
				t.Fatalf("DetectFuseOverlayFS returned true but no fusermount binary in PATH")
			}
		}
	}
}

func TestValidateRelPath(t *testing.T) {
	tests := []struct {
		name    string
		rel     string
		wantErr bool
	}{
		{name: "root file", rel: "file.go"},
		{name: "nested file", rel: "a/b/file.go"},
		{name: "deep file", rel: "a/b/c/d.txt"},
		{name: "hidden segment allowed", rel: "a/.hidden/file.txt"},
		{name: "hidden file", rel: ".hidden"},
		{name: "empty", rel: "", wantErr: true},
		{name: "dot", rel: ".", wantErr: true},
		{name: "dotdot alone", rel: "..", wantErr: true},
		{name: "leading dotdot", rel: "../escape.txt", wantErr: true},
		{name: "inner dotdot", rel: "a/../b.txt", wantErr: true},
		{name: "trailing dotdot segment", rel: "a/b/../../c.txt", wantErr: true},
		{name: "absolute", rel: "/abs/path.txt", wantErr: true},
		{name: "absolute root", rel: "/", wantErr: true},
		{name: "backslash", rel: `a\b.txt`, wantErr: true},
		{name: "windows separator nested", rel: `a\b\c.txt`, wantErr: true},
		{name: "git segment", rel: ".git/config", wantErr: true},
		{name: "nested git segment", rel: "a/.git/config", wantErr: true},
		{name: "graft segment", rel: ".graft/state", wantErr: true},
		{name: "buckley segment", rel: ".buckley/cache/x", wantErr: true},
		{name: "unclean leading dot slash", rel: "./a.txt", wantErr: true},
		{name: "unclean double slash", rel: "a//b.txt", wantErr: true},
		{name: "unclean dot segment", rel: "a/./b.txt", wantErr: true},
		{name: "trailing slash", rel: "a/", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateRelPath(tt.rel)
			if tt.wantErr && err == nil {
				t.Fatalf("ValidateRelPath(%q) = nil, want error", tt.rel)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("ValidateRelPath(%q) = %v, want nil", tt.rel, err)
			}
		})
	}

	t.Run("decl suffix stripped in PrepareSession", func(t *testing.T) {
		root := t.TempDir()
		mustWriteOverlayTestFile(t, filepath.Join(root, "a.txt"), "hello\n", 0o644)

		s, err := PrepareSession(root, []string{"a.txt::decl:MyFunc", "a.txt", "a.txt::decl:Other"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })

		if len(s.claimedFiles) != 1 || s.claimedFiles[0] != "a.txt" {
			t.Fatalf("claimedFiles = %v, want [a.txt]", s.claimedFiles)
		}
	})

	t.Run("decl suffix with invalid base rejected in PrepareSession", func(t *testing.T) {
		root := t.TempDir()
		if _, err := PrepareSession(root, []string{"../escape.txt::decl:Foo"}); err == nil {
			t.Fatal("PrepareSession with ../ claim = nil error, want error")
		}
		if _, err := PrepareSession(root, []string{".git/config::decl:Foo"}); err == nil {
			t.Fatal("PrepareSession with .git claim = nil error, want error")
		}
	})
}

func TestSession_BwrapIsolatesClaimedAndProtectsUnclaimed(t *testing.T) {
	if !DetectBwrap() {
		t.Skip("bwrap not available in this environment")
	}
	root := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, "a.txt"), "original a\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "b.txt"), "original b\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "sub", "c.txt"), "original c\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "sub", "d.txt"), "original d\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "other", "e.txt"), "original e\n", 0o644)

	s, err := PrepareSession(root, []string{"a.txt", "sub/c.txt", "sub/new.txt"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if s.Backend() != BackendBwrapDirs {
		t.Fatalf("Backend() = %q, want %q", s.Backend(), BackendBwrapDirs)
	}

	// Reading unclaimed files through the sandbox works.
	out, err := runWrappedOverlayCommand(t, s, "cat b.txt sub/d.txt other/e.txt")
	if err != nil {
		t.Fatalf("cat unclaimed via WrapCommand: %v\n%s", err, out)
	}
	if !strings.Contains(out, "original b") || !strings.Contains(out, "original d") || !strings.Contains(out, "original e") {
		t.Fatalf("unexpected cat output: %q", out)
	}

	// O_TRUNC edit of a claimed root file.
	out, err = runWrappedOverlayCommand(t, s, "printf 'edited a\\n' > a.txt && cat a.txt")
	if err != nil {
		t.Fatalf("O_TRUNC edit claimed a.txt: %v\n%s", err, out)
	}
	if !strings.Contains(out, "edited a") {
		t.Fatalf("unexpected output after edit: %q", out)
	}

	// Atomic temp+rename edit of a claimed nested file.
	out, err = runWrappedOverlayCommand(t, s, "printf 'atomic c\\n' > sub/.tmp-c.txt && mv sub/.tmp-c.txt sub/c.txt && cat sub/c.txt")
	if err != nil {
		t.Fatalf("atomic edit claimed sub/c.txt: %v\n%s", err, out)
	}
	if !strings.Contains(out, "atomic c") {
		t.Fatalf("unexpected output after atomic edit: %q", out)
	}

	// Creating a new claimed file.
	out, err = runWrappedOverlayCommand(t, s, "printf 'brand new\\n' > sub/new.txt && cat sub/new.txt")
	if err != nil {
		t.Fatalf("create claimed sub/new.txt: %v\n%s", err, out)
	}
	if !strings.Contains(out, "brand new") {
		t.Fatalf("unexpected output after create: %q", out)
	}

	// Host tree stays untouched.
	if got := readOverlayTestFile(t, filepath.Join(root, "a.txt")); got != "original a\n" {
		t.Fatalf("host a.txt = %q, want original", got)
	}
	if got := readOverlayTestFile(t, filepath.Join(root, "sub", "c.txt")); got != "original c\n" {
		t.Fatalf("host sub/c.txt = %q, want original", got)
	}
	if _, err := os.Stat(filepath.Join(root, "sub", "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("host sub/new.txt should not exist, stat err = %v", err)
	}

	// Writing to unclaimed siblings fails (EROFS) inside the sandbox.
	for _, script := range []string{
		"printf 'hacked\\n' > b.txt",
		"printf 'hacked\\n' > sub/d.txt",
		"printf 'hacked\\n' > other/e.txt",
		"printf 'hacked\\n' > other/new.txt",
	} {
		out, err := runWrappedOverlayCommand(t, s, script)
		if err == nil {
			t.Fatalf("writing unclaimed path via %q succeeded, want failure\n%s", script, out)
		}
	}
	if got := readOverlayTestFile(t, filepath.Join(root, "b.txt")); got != "original b\n" {
		t.Fatalf("host b.txt = %q, want original", got)
	}
	if got := readOverlayTestFile(t, filepath.Join(root, "sub", "d.txt")); got != "original d\n" {
		t.Fatalf("host sub/d.txt = %q, want original", got)
	}
	if got := readOverlayTestFile(t, filepath.Join(root, "other", "e.txt")); got != "original e\n" {
		t.Fatalf("host other/e.txt = %q, want original", got)
	}

	changes, err := s.Changes()
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 3 {
		t.Fatalf("Changes() = %+v, want 3 changes", changes)
	}
	// Sorted by RelPath.
	if changes[0].RelPath != "a.txt" || changes[1].RelPath != "sub/c.txt" || changes[2].RelPath != "sub/new.txt" {
		t.Fatalf("Changes() order = %+v", changes)
	}

	aChange := findOverlayChange(t, changes, "a.txt")
	if !aChange.BaseExists || string(aChange.Base) != "original a\n" || string(aChange.After) != "edited a\n" || aChange.Deleted {
		t.Fatalf("a.txt change = %+v", aChange)
	}
	cChange := findOverlayChange(t, changes, "sub/c.txt")
	if !cChange.BaseExists || string(cChange.Base) != "original c\n" || string(cChange.After) != "atomic c\n" {
		t.Fatalf("sub/c.txt change = %+v", cChange)
	}
	newChange := findOverlayChange(t, changes, "sub/new.txt")
	if newChange.BaseExists || string(newChange.After) != "brand new\n" || newChange.Deleted {
		t.Fatalf("sub/new.txt change = %+v", newChange)
	}
}

func TestSession_SnapshotFallback(t *testing.T) {
	oldForce := forceBackend
	forceBackend = BackendSnapshotDir
	t.Cleanup(func() { forceBackend = oldForce })

	root := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, "a.txt"), "original a\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "b.txt"), "original b\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "sub", "c.txt"), "original c\n", 0o644)

	newSession := func() *Session {
		s, err := PrepareSession(root, []string{"a.txt", "sub/c.txt"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}

	t.Run("isolates edits and tracks changes", func(t *testing.T) {
		s := newSession()
		if s.Backend() != BackendSnapshotDir {
			t.Fatalf("Backend() = %q, want %q", s.Backend(), BackendSnapshotDir)
		}
		if s.Root() != s.snapshotTree {
			t.Fatalf("Root() = %q, want snapshot tree %q", s.Root(), s.snapshotTree)
		}

		bin, args, cwd := s.WrapCommand("sh", []string{"-c", "printf 'edited a\\n' > a.txt && cat a.txt && cat b.txt"})
		if bin != "sh" || cwd != s.snapshotTree {
			t.Fatalf("WrapCommand snapshot = (%q, %q), want (sh, %q)", bin, cwd, s.snapshotTree)
		}
		cmd := exec.Command(bin, args...)
		cmd.Dir = cwd
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("wrapped snapshot edit: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "edited a") || !strings.Contains(string(out), "original b") {
			t.Fatalf("unexpected snapshot output: %q", out)
		}

		if got := readOverlayTestFile(t, filepath.Join(root, "a.txt")); got != "original a\n" {
			t.Fatalf("host a.txt = %q, want original", got)
		}

		changes, err := s.Changes()
		if err != nil {
			t.Fatal(err)
		}
		if len(changes) != 1 {
			t.Fatalf("Changes() = %+v, want 1 change", changes)
		}
		ch := findOverlayChange(t, changes, "a.txt")
		if !ch.BaseExists || string(ch.Base) != "original a\n" || string(ch.After) != "edited a\n" {
			t.Fatalf("a.txt change = %+v", ch)
		}
	})

	t.Run("tracks claimed deletion", func(t *testing.T) {
		s := newSession()
		if err := os.Remove(filepath.Join(s.snapshotTree, "a.txt")); err != nil {
			t.Fatal(err)
		}
		changes, err := s.Changes()
		if err != nil {
			t.Fatal(err)
		}
		ch := findOverlayChange(t, changes, "a.txt")
		if !ch.Deleted || !ch.BaseExists || string(ch.Base) != "original a\n" {
			t.Fatalf("deleted a.txt change = %+v", ch)
		}
		if got := readOverlayTestFile(t, filepath.Join(root, "a.txt")); got != "original a\n" {
			t.Fatalf("host a.txt = %q, want original", got)
		}
	})

	t.Run("fails closed on unclaimed edit", func(t *testing.T) {
		s := newSession()
		if err := os.WriteFile(filepath.Join(s.snapshotTree, "b.txt"), []byte("hacked\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := s.Changes()
		if err == nil {
			t.Fatal("Changes() with unclaimed edit = nil error, want fail-closed error")
		}
		if !strings.Contains(err.Error(), `overlay modified unclaimed path "b.txt"`) {
			t.Fatalf("Changes() error = %v, want unclaimed path error for b.txt", err)
		}
	})

	t.Run("fails closed on unclaimed creation", func(t *testing.T) {
		s := newSession()
		mustWriteOverlayTestFile(t, filepath.Join(s.snapshotTree, "sneaky.txt"), "sneaky\n", 0o644)
		_, err := s.Changes()
		if err == nil {
			t.Fatal("Changes() with unclaimed creation = nil error, want fail-closed error")
		}
		if !strings.Contains(err.Error(), `overlay modified unclaimed path "sneaky.txt"`) {
			t.Fatalf("Changes() error = %v, want unclaimed path error for sneaky.txt", err)
		}
	})

	t.Run("close is idempotent", func(t *testing.T) {
		s, err := PrepareSession(root, []string{"a.txt"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("second Close() = %v, want nil", err)
		}
		if _, err := os.Stat(s.scratchDir); !os.IsNotExist(err) {
			t.Fatalf("scratch dir %q should be removed, stat err = %v", s.scratchDir, err)
		}
	})
}

func TestPrepareCombinedSession(t *testing.T) {
	root := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, "mod.txt"), "before\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "del.txt"), "gone\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "keep.txt"), "keep\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "sub", "inner.txt"), "inner\n", 0o644)

	changes := []FileChange{
		{RelPath: "mod.txt", After: []byte("after\n"), AfterMode: 0o644},
		{RelPath: "new.txt", After: []byte("brand new\n"), AfterMode: 0o644},
		{RelPath: "sub/deep/new2.txt", After: []byte("deep new\n"), AfterMode: 0o644},
		{RelPath: "del.txt", Deleted: true},
	}

	s, err := PrepareCombinedSession(root, changes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	// The combined (overlaid) view sees modified, new, and deleted
	// files, while unclaimed files remain readable.
	script := "cat mod.txt && cat new.txt && cat sub/deep/new2.txt && cat keep.txt && test ! -e del.txt"
	out, err := runWrappedOverlayCommand(t, s, script)
	if err != nil {
		t.Fatalf("wrapped combined read: %v\n%s", err, out)
	}
	for _, want := range []string{"after\n", "brand new\n", "deep new\n", "keep\n"} {
		if !strings.Contains(out, strings.TrimSpace(want)) {
			t.Fatalf("combined output %q missing %q", out, want)
		}
	}
	if strings.Contains(out, "gone") || strings.Contains(out, "before") {
		t.Fatalf("combined output leaked host contents: %q", out)
	}

	// Host tree stays untouched.
	if got := readOverlayTestFile(t, filepath.Join(root, "mod.txt")); got != "before\n" {
		t.Fatalf("host mod.txt = %q, want before", got)
	}
	if got := readOverlayTestFile(t, filepath.Join(root, "del.txt")); got != "gone\n" {
		t.Fatalf("host del.txt = %q, want gone (still present)", got)
	}
	if _, err := os.Stat(filepath.Join(root, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("host new.txt should not exist, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "sub", "deep", "new2.txt")); !os.IsNotExist(err) {
		t.Fatalf("host sub/deep/new2.txt should not exist, stat err = %v", err)
	}

	got, err := s.Changes()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("Changes() = %+v, want 4 changes", got)
	}

	modChange := findOverlayChange(t, got, "mod.txt")
	if !modChange.BaseExists || string(modChange.Base) != "before\n" || string(modChange.After) != "after\n" || modChange.Deleted {
		t.Fatalf("mod.txt change = %+v", modChange)
	}
	newChange := findOverlayChange(t, got, "new.txt")
	if newChange.BaseExists || string(newChange.After) != "brand new\n" {
		t.Fatalf("new.txt change = %+v", newChange)
	}
	deepChange := findOverlayChange(t, got, "sub/deep/new2.txt")
	if deepChange.BaseExists || string(deepChange.After) != "deep new\n" {
		t.Fatalf("sub/deep/new2.txt change = %+v", deepChange)
	}
	delChange := findOverlayChange(t, got, "del.txt")
	if !delChange.Deleted || !delChange.BaseExists || string(delChange.Base) != "gone\n" {
		t.Fatalf("del.txt change = %+v", delChange)
	}
}

func TestPrepareSessionWithSeed_BwrapAndSnapshot(t *testing.T) {
	tests := []struct {
		name  string
		bwrap bool
	}{
		{name: "snapshot"},
		{name: "bwrap", bwrap: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.bwrap {
				if !DetectBwrap() {
					t.Skip("bwrap not available")
				}
			} else {
				prev := forceSnapshotBackend
				forceSnapshotBackend = true
				t.Cleanup(func() { forceSnapshotBackend = prev })
			}

			root := t.TempDir()
			mustWriteOverlayTestFile(t, filepath.Join(root, "unclaimed_mod.txt"), "host old\n", 0o644)
			mustWriteOverlayTestFile(t, filepath.Join(root, "gone.txt"), "delete me\n", 0o644)
			mustWriteOverlayTestFile(t, filepath.Join(root, "target.txt"), "target base\n", 0o644)

			seed := []FileChange{
				{
					RelPath:    "unclaimed_mod.txt",
					Base:       []byte("host old\n"),
					BaseExists: true,
					After:      []byte("seeded upstream\n"),
				},
				{
					RelPath:    "new_dir/created.txt",
					BaseExists: false,
					After:      []byte("brand new upstream\n"),
				},
				{
					RelPath:    "gone.txt",
					Base:       []byte("delete me\n"),
					BaseExists: true,
					Deleted:    true,
				},
				{
					RelPath:    "target.txt",
					Base:       []byte("target base\n"),
					BaseExists: true,
					After:      []byte("target v1\n"),
				},
			}

			s, err := PrepareSessionWithSeed(root, []string{"target.txt"}, seed)
			if err != nil {
				t.Fatal(err)
			}

			script := `
test "$(cat unclaimed_mod.txt)" = "seeded upstream" || { echo "unclaimed_mod.txt: got $(cat unclaimed_mod.txt 2>/dev/null)"; exit 1; }
test "$(cat new_dir/created.txt)" = "brand new upstream" || { echo "new_dir/created.txt: got $(cat new_dir/created.txt 2>/dev/null)"; exit 1; }
! test -e gone.txt || { echo "gone.txt should not exist"; exit 1; }
`
			if tc.bwrap {
				script += `
! (echo fail >> unclaimed_mod.txt 2>/dev/null) || { echo "write to unclaimed_mod.txt should fail under bwrap"; exit 1; }
! (echo fail >> new_dir/created.txt 2>/dev/null) || { echo "write to new_dir/created.txt should fail under bwrap"; exit 1; }
`
			}
			script += `printf "target v2\n" > target.txt` + "\n"

			out, err := runWrappedOverlayCommand(t, s, script)
			if err != nil {
				t.Fatalf("wrapped command failed: %v\noutput:\n%s", err, out)
			}

			changes, err := s.Changes()
			if err != nil {
				t.Fatal(err)
			}
			if len(changes) != 1 {
				t.Fatalf("Changes() = %+v, want only 1 change (target.txt)", changes)
			}
			ch := findOverlayChange(t, changes, "target.txt")
			if !ch.BaseExists || string(ch.Base) != "target v1\n" || string(ch.After) != "target v2\n" || ch.Deleted {
				t.Fatalf("target.txt change = %+v, want BaseExists with Base %q and After %q", ch, "target v1\n", "target v2\n")
			}

			// Host tree stays completely untouched.
			if got := readOverlayTestFile(t, filepath.Join(root, "unclaimed_mod.txt")); got != "host old\n" {
				t.Fatalf("host unclaimed_mod.txt = %q, want %q", got, "host old\n")
			}
			if got := readOverlayTestFile(t, filepath.Join(root, "gone.txt")); got != "delete me\n" {
				t.Fatalf("host gone.txt = %q, want %q", got, "delete me\n")
			}
			if _, err := os.Stat(filepath.Join(root, "new_dir", "created.txt")); !os.IsNotExist(err) {
				t.Fatalf("host new_dir/created.txt should not exist, stat err = %v", err)
			}
			if got := readOverlayTestFile(t, filepath.Join(root, "target.txt")); got != "target base\n" {
				t.Fatalf("host target.txt = %q, want %q", got, "target base\n")
			}
		})
	}
}

func TestSession_ResolveHostPath_IsolationAndReadOnlyBoundary(t *testing.T) {
	root := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, "sub", "claimed.txt"), "original claimed\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "other.txt"), "original other\n", 0o644)

	// buildBwrapDirs layers each claimed directory into a shadow dir;
	// mirror that layout so the read-only boundary is deterministic
	// without depending on host bwrap availability.
	shadowDir := filepath.Join(t.TempDir(), "sub")
	mustWriteOverlayTestFile(t, filepath.Join(shadowDir, "claimed.txt"), "original claimed\n", 0o644)
	s := &Session{
		absRoot:      root,
		backend:      BackendBwrapDirs,
		claimedFiles: []string{"sub/claimed.txt"},
		claimedSet:   map[string]bool{"sub/claimed.txt": true},
		shadowDirs: []shadowDirSpec{{
			relDir:    "sub",
			hostDir:   filepath.Join(root, "sub"),
			shadowDir: shadowDir,
		}},
	}

	claimedPath, writable, err := s.ResolveHostPath("sub/claimed.txt")
	if err != nil {
		t.Fatalf("ResolveHostPath claimed: %v", err)
	}
	if !writable {
		t.Fatalf("ResolveHostPath claimed writable = false, want true")
	}
	if want := filepath.Join(shadowDir, "claimed.txt"); claimedPath != want {
		t.Fatalf("ResolveHostPath claimed = %q, want %q", claimedPath, want)
	}
	declPath, writable, err := s.ResolveHostPath("sub/claimed.txt::decl:Example")
	if err != nil || !writable || declPath != claimedPath {
		t.Fatalf("ResolveHostPath decl suffix = (%q, %v, %v), want (%q, true, nil)", declPath, writable, err, claimedPath)
	}

	otherPath, writable, err := s.ResolveHostPath("other.txt")
	if err != nil {
		t.Fatalf("ResolveHostPath unclaimed: %v", err)
	}
	if writable {
		t.Fatalf("ResolveHostPath unclaimed writable = true, want false")
	}
	if want := filepath.Join(root, "other.txt"); otherPath != want {
		t.Fatalf("ResolveHostPath unclaimed = %q, want live path %q", otherPath, want)
	}
	if _, writable, err := s.ResolveHostPath("sub2/file.txt"); err != nil || writable {
		t.Fatalf("ResolveHostPath sub2 = writable %v err %v, want false, nil", writable, err)
	}

	data, err := s.ReadFile("other.txt")
	if err != nil {
		t.Fatalf("ReadFile unclaimed: %v", err)
	}
	if string(data) != "original other\n" {
		t.Fatalf("ReadFile unclaimed = %q, want original", data)
	}

	if err := s.WriteFile("sub/claimed.txt", []byte("edited claimed\n"), 0o644); err != nil {
		t.Fatalf("WriteFile claimed: %v", err)
	}
	if got := readOverlayTestFile(t, filepath.Join(root, "sub", "claimed.txt")); got != "original claimed\n" {
		t.Fatalf("host claimed.txt = %q, want original unchanged", got)
	}
	if got := readOverlayTestFile(t, claimedPath); got != "edited claimed\n" {
		t.Fatalf("shadow claimed.txt = %q, want edited", got)
	}
	data, err = s.ReadFile("sub/claimed.txt")
	if err != nil || string(data) != "edited claimed\n" {
		t.Fatalf("ReadFile claimed after write = (%q, %v), want edited", data, err)
	}

	if err := s.WriteFile("sub/nested/new.txt", []byte("new claimed\n"), 0); err != nil {
		t.Fatalf("WriteFile new claimed: %v", err)
	}
	info, err := os.Stat(filepath.Join(shadowDir, "nested", "new.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("new claimed mode = %o, want 0644 default", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(root, "sub", "nested", "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("host sub/nested/new.txt should not exist, stat err = %v", err)
	}

	if err := s.WriteFile("other.txt", []byte("hacked\n"), 0o644); err == nil {
		t.Fatal("WriteFile unclaimed = nil error, want read-only rejection")
	} else if !strings.Contains(err.Error(), "outside claimed resources") {
		t.Fatalf("WriteFile unclaimed error = %v, want outside claimed resources", err)
	}
	if got := readOverlayTestFile(t, filepath.Join(root, "other.txt")); got != "original other\n" {
		t.Fatalf("host other.txt = %q, want original unchanged", got)
	}
	if err := s.WriteFile("outside/new.txt", []byte("hacked\n"), 0o644); err == nil {
		t.Fatal("WriteFile unclaimed new path = nil error, want rejection")
	}
	if _, err := os.Stat(filepath.Join(root, "outside", "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("host outside/new.txt should not exist, stat err = %v", err)
	}

	if _, _, err := s.ResolveHostPath("../escape.txt"); err == nil {
		t.Fatal("ResolveHostPath ../escape.txt = nil error, want validation error")
	}
	if err := s.WriteFile("../escape.txt", []byte("hacked\n"), 0o644); err == nil {
		t.Fatal("WriteFile ../escape.txt = nil error, want validation error")
	}
	var nilSession *Session
	if _, _, err := nilSession.ResolveHostPath("sub/claimed.txt"); err == nil {
		t.Fatal("nil ResolveHostPath = nil error, want error")
	}
	if _, err := nilSession.ReadFile("sub/claimed.txt"); err == nil {
		t.Fatal("nil ReadFile = nil error, want error")
	}
	if err := nilSession.WriteFile("sub/claimed.txt", []byte("x\n"), 0o644); err == nil {
		t.Fatal("nil WriteFile = nil error, want error")
	}

	prevForce := forceSnapshotBackend
	forceSnapshotBackend = true
	t.Cleanup(func() { forceSnapshotBackend = prevForce })
	snapshotSession, err := PrepareSession(root, []string{"sub/claimed.txt"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snapshotSession.Close() })
	snapPath, writable, err := snapshotSession.ResolveHostPath("sub/claimed.txt")
	if err != nil || !writable {
		t.Fatalf("snapshot ResolveHostPath = writable %v err %v, want true, nil", writable, err)
	}
	if want := filepath.Join(snapshotSession.snapshotTree, "sub", "claimed.txt"); snapPath != want {
		t.Fatalf("snapshot ResolveHostPath = %q, want %q", snapPath, want)
	}
	if err := snapshotSession.WriteFile("sub/claimed.txt", []byte("snapshot edit\n"), 0o644); err != nil {
		t.Fatalf("snapshot WriteFile claimed: %v", err)
	}
	if got := readOverlayTestFile(t, filepath.Join(root, "sub", "claimed.txt")); got != "original claimed\n" {
		t.Fatalf("host claimed.txt after snapshot write = %q, want original unchanged", got)
	}
	data, err = snapshotSession.ReadFile("sub/claimed.txt")
	if err != nil || string(data) != "snapshot edit\n" {
		t.Fatalf("snapshot ReadFile claimed = (%q, %v), want snapshot edit", data, err)
	}
}

func TestSession_WrapCommandCachesPrefixAndResolvesSeededReadOnly(t *testing.T) {
	root := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, "sub", "claimed.txt"), "original claimed\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "other.txt"), "original other\n", 0o644)

	scratchDir := t.TempDir()
	seededRel := "seeded.txt"
	seededPath := filepath.Join(scratchDir, "seeds", dirKey(seededRel))
	mustWriteOverlayTestFile(t, seededPath, "seeded bytes\n", 0o644)

	shadowDir := filepath.Join(t.TempDir(), "sub")
	mustWriteOverlayTestFile(t, filepath.Join(shadowDir, "claimed.txt"), "original claimed\n", 0o644)

	s := &Session{
		absRoot:           root,
		scratchDir:        scratchDir,
		backend:           BackendBwrapDirs,
		bwrapPath:         "bwrap",
		claimedFiles:      []string{"sub/claimed.txt"},
		claimedSet:        map[string]bool{"sub/claimed.txt": true},
		seededReadOnlySet: map[string]bool{seededRel: true},
		shadowDirs: []shadowDirSpec{{
			relDir:    "sub",
			hostDir:   filepath.Join(root, "sub"),
			shadowDir: shadowDir,
		}},
	}

	// Seeded read-only files live under "seeds" (matching buildBwrapDirs)
	// and remain readable through the session.
	resolved, writable, err := s.ResolveHostPath(seededRel)
	if err != nil {
		t.Fatalf("ResolveHostPath seeded: %v", err)
	}
	if writable {
		t.Fatalf("ResolveHostPath seeded writable = true, want false")
	}
	if want := filepath.Join(s.scratchDir, "seeds", dirKey(seededRel)); resolved != want {
		t.Fatalf("ResolveHostPath seeded = %q, want %q", resolved, want)
	}
	if got := readOverlayTestFile(t, resolved); got != "seeded bytes\n" {
		t.Fatalf("seeded file at resolved path = %q, want %q", got, "seeded bytes\n")
	}
	data, err := s.ReadFile(seededRel)
	if err != nil {
		t.Fatalf("ReadFile seeded: %v", err)
	}
	if string(data) != "seeded bytes\n" {
		t.Fatalf("ReadFile seeded = %q, want %q", data, "seeded bytes\n")
	}

	// Repeated WrapCommand calls reuse the cached bwrap prefix verbatim
	// and append only the distinct command and its args.
	bin1, args1, cwd1 := s.WrapCommand("echo", []string{"first"})
	bin2, args2, cwd2 := s.WrapCommand("sh", []string{"-c", "true"})
	if bin1 != "bwrap" || bin2 != "bwrap" {
		t.Fatalf("WrapCommand bin = (%q, %q), want bwrap", bin1, bin2)
	}
	if cwd1 != root || cwd2 != root {
		t.Fatalf("WrapCommand cwd = (%q, %q), want %q", cwd1, cwd2, root)
	}
	if s.cachedBwrapPrefix == nil {
		t.Fatal("cachedBwrapPrefix = nil after WrapCommand, want populated prefix")
	}
	prefix := s.cachedBwrapPrefix
	if n := len(prefix); n < 3 || prefix[n-3] != "--chdir" || prefix[n-2] != root || prefix[n-1] != "--" {
		t.Fatalf("cachedBwrapPrefix = %q, want suffix [--chdir %q --]", prefix, root)
	}
	if len(args1) != len(prefix)+2 || !slices.Equal(args1[:len(prefix)], prefix) || !slices.Equal(args1[len(prefix):], []string{"echo", "first"}) {
		t.Fatalf("first WrapCommand args = %q, want prefix %q + [echo first]", args1, prefix)
	}
	if len(args2) != len(prefix)+3 || !slices.Equal(args2[:len(prefix)], prefix) || !slices.Equal(args2[len(prefix):], []string{"sh", "-c", "true"}) {
		t.Fatalf("second WrapCommand args = %q, want prefix %q + [sh -c true]", args2, prefix)
	}

	// Mutating a returned slice must not corrupt the cached prefix.
	args1[0] = "mutated"
	_, args3, _ := s.WrapCommand("true", nil)
	if !slices.Equal(s.cachedBwrapPrefix, prefix) {
		t.Fatalf("cachedBwrapPrefix after mutation = %q, want %q", s.cachedBwrapPrefix, prefix)
	}
	if len(args3) != len(prefix)+1 || !slices.Equal(args3[:len(prefix)], prefix) || args3[len(prefix)] != "true" {
		t.Fatalf("third WrapCommand args = %q, want prefix %q + [true]", args3, prefix)
	}
}

func TestSession_ClosedRejectsResolveAndWrapConcurrently(t *testing.T) {
	oldForce := forceBackend
	forceBackend = BackendSnapshotDir
	t.Cleanup(func() { forceBackend = oldForce })

	root := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, "a.txt"), "original a\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "b.txt"), "original b\n", 0o644)

	s, err := PrepareSession(root, []string{"a.txt"})
	if err != nil {
		t.Fatal(err)
	}

	// Pre-close sanity: resolution and wrapping work normally.
	if p, writable, err := s.ResolveHostPath("a.txt"); err != nil || !writable || p != filepath.Join(s.snapshotTree, "a.txt") {
		t.Fatalf("ResolveHostPath before Close = (%q, %v, %v)", p, writable, err)
	}
	if bin, _, cwd := s.WrapCommand("echo", []string{"hi"}); bin != "echo" || cwd != s.snapshotTree {
		t.Fatalf("WrapCommand before Close = (%q, cwd %q), want (echo, snapshot tree)", bin, cwd)
	}

	// Hammer ResolveHostPath/WrapCommand from many goroutines while
	// Close lands. Under -race this proves no unsynchronised access
	// to closed/cached state; every observation must be either the
	// pre-close result or the explicit closed result.
	const workers = 8
	stop := make(chan struct{})
	started := make(chan struct{}, workers)
	errCh := make(chan string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- struct{}{}
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, _, err := s.ResolveHostPath("a.txt"); err != nil && !errors.Is(err, errSessionClosed) {
					errCh <- "ResolveHostPath error: " + err.Error()
					return
				}
				bin, args, _ := s.WrapCommand("echo", []string{"hi"})
				switch {
				case bin == "echo":
					if len(args) != 1 || args[0] != "hi" {
						errCh <- "WrapCommand pre-close args mismatch"
						return
					}
				case bin == "false":
					if len(args) != 1 || args[0] != "overlay: session closed" {
						errCh <- "WrapCommand closed args mismatch"
						return
					}
				default:
					errCh <- "WrapCommand unexpected bin " + bin
					return
				}
			}
		}()
	}
	for i := 0; i < workers; i++ {
		<-started
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	close(stop)
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}

	// Deterministic post-close behaviour.
	if _, _, err := s.ResolveHostPath("a.txt"); !errors.Is(err, errSessionClosed) {
		t.Errorf("ResolveHostPath after Close err = %v, want errSessionClosed", err)
	}
	if _, err := s.ReadFile("a.txt"); !errors.Is(err, errSessionClosed) {
		t.Errorf("ReadFile after Close err = %v, want errSessionClosed", err)
	}
	bin, args, cwd := s.WrapCommand("echo", []string{"hi"})
	if bin != "false" || len(args) != 1 || args[0] != "overlay: session closed" || cwd != "" {
		t.Errorf("WrapCommand after Close = (%q, %q, %q), want closed failure", bin, args, cwd)
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close = %v, want nil (idempotent)", err)
	}
}

func TestSession_WrapCommandConcurrentWithCloseBwrapDirs(t *testing.T) {
	root := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, "sub", "claimed.txt"), "original claimed\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "other.txt"), "original other\n", 0o644)
	shadowDir := filepath.Join(t.TempDir(), "sub")
	mustWriteOverlayTestFile(t, filepath.Join(shadowDir, "claimed.txt"), "original claimed\n", 0o644)

	s := &Session{
		absRoot:      root,
		scratchDir:   t.TempDir(),
		backend:      BackendBwrapDirs,
		bwrapPath:    "bwrap",
		claimedFiles: []string{"sub/claimed.txt"},
		claimedSet:   map[string]bool{"sub/claimed.txt": true},
		shadowDirs: []shadowDirSpec{{
			relDir:    "sub",
			hostDir:   filepath.Join(root, "sub"),
			shadowDir: shadowDir,
		}},
	}

	// Concurrent WrapCommand calls race to populate the cached bwrap
	// prefix while Close lands; results must be either the bwrap
	// prefix or the explicit closed failure, never a torn mix.
	const workers = 8
	stop := make(chan struct{})
	started := make(chan struct{}, workers)
	errCh := make(chan string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- struct{}{}
			for {
				select {
				case <-stop:
					return
				default:
				}
				bin, args, _ := s.WrapCommand("echo", []string{"hi"})
				switch bin {
				case "bwrap":
					if len(args) < 2 || args[len(args)-2] != "echo" || args[len(args)-1] != "hi" {
						errCh <- "WrapCommand bwrap args mismatch"
						return
					}
				case "false":
					if len(args) != 1 || args[0] != "overlay: session closed" {
						errCh <- "WrapCommand closed args mismatch"
						return
					}
				default:
					errCh <- "WrapCommand unexpected bin " + bin
					return
				}
			}
		}()
	}
	for i := 0; i < workers; i++ {
		<-started
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	close(stop)
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}

	if bin, args, _ := s.WrapCommand("echo", []string{"hi"}); bin != "false" || len(args) != 1 || args[0] != "overlay: session closed" {
		t.Errorf("WrapCommand after Close = (%q, %q), want closed failure", bin, args)
	}
	if _, _, err := s.ResolveHostPath("sub/claimed.txt"); !errors.Is(err, errSessionClosed) {
		t.Errorf("ResolveHostPath after Close err = %v, want errSessionClosed", err)
	}
}

func TestSession_SnapshotInPlaceEditsNeverMutateLiveFiles(t *testing.T) {
	oldForce := forceBackend
	forceBackend = BackendSnapshotDir
	t.Cleanup(func() { forceBackend = oldForce })

	root := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, "claimed.txt"), "original claimed\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "unclaimed.txt"), "original unclaimed\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "readonly.txt"), "original readonly\n", 0o444)

	s, err := PrepareSession(root, []string{"claimed.txt"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	sameFile := func(liveRel, snapRel string) bool {
		liveInfo, err := os.Stat(filepath.Join(root, liveRel))
		if err != nil {
			t.Fatal(err)
		}
		snapInfo, err := os.Stat(filepath.Join(s.snapshotTree, snapRel))
		if err != nil {
			t.Fatal(err)
		}
		return os.SameFile(liveInfo, snapInfo)
	}
	// Writable paths (claimed or not) must be isolated copies, never
	// hardlinks: an in-place edit truncates the shared inode and
	// would otherwise mutate the live repo file.
	if sameFile("claimed.txt", "claimed.txt") {
		t.Fatal("snapshot claimed.txt is hardlinked to the live file")
	}
	if sameFile("unclaimed.txt", "unclaimed.txt") {
		t.Fatal("snapshot unclaimed.txt is hardlinked to the live file")
	}

	// In-place (O_TRUNC) edits inside the snapshot tree.
	if err := os.WriteFile(filepath.Join(s.snapshotTree, "claimed.txt"), []byte("edited claimed\n"), 0o644); err != nil {
		t.Fatalf("edit snapshot claimed.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.snapshotTree, "unclaimed.txt"), []byte("edited unclaimed\n"), 0o644); err != nil {
		t.Fatalf("edit snapshot unclaimed.txt: %v", err)
	}
	// Read-only snapshot files may reject the edit; either way the
	// live file must be untouched (content and mode).
	_ = os.WriteFile(filepath.Join(s.snapshotTree, "readonly.txt"), []byte("hacked readonly\n"), 0o644)

	if got := readOverlayTestFile(t, filepath.Join(root, "claimed.txt")); got != "original claimed\n" {
		t.Errorf("live claimed.txt = %q, want original (snapshot edit leaked)", got)
	}
	if got := readOverlayTestFile(t, filepath.Join(root, "unclaimed.txt")); got != "original unclaimed\n" {
		t.Errorf("live unclaimed.txt = %q, want original (snapshot edit leaked)", got)
	}
	if got := readOverlayTestFile(t, filepath.Join(root, "readonly.txt")); got != "original readonly\n" {
		t.Errorf("live readonly.txt = %q, want original (snapshot edit leaked)", got)
	}
	if info, err := os.Stat(filepath.Join(root, "readonly.txt")); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o444 {
		t.Errorf("live readonly.txt mode = %v, want 0444 (snapshot chmod leaked)", info.Mode().Perm())
	}

	// The unclaimed edit is still detected fail-closed.
	if _, err := s.Changes(); err == nil || !strings.Contains(err.Error(), "unclaimed.txt") {
		t.Errorf("Changes() err = %v, want fail-closed error for unclaimed.txt", err)
	}
}

func TestSession_SnapshotManifestSharedAndRevalidated(t *testing.T) {
	oldForce := forceBackend
	forceBackend = BackendSnapshotDir
	t.Cleanup(func() { forceBackend = oldForce })

	root := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, "a.txt"), "version one\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "sub", "b.txt"), "original b\n", 0o644)
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}

	m1, err := getSnapshotManifest(canonicalRoot)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := getSnapshotManifest(canonicalRoot)
	if err != nil {
		t.Fatal(err)
	}
	if m1 != m2 {
		t.Fatal("second getSnapshotManifest did not reuse the shared cached manifest")
	}

	// Concurrent snapshot prepares share the manifest walk and each
	// materialises its own isolated tree.
	const workers = 8
	errCh := make(chan string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := PrepareSession(root, []string{"a.txt"})
			if err != nil {
				errCh <- "PrepareSession: " + err.Error()
				return
			}
			defer s.Close()
			data, err := os.ReadFile(filepath.Join(s.snapshotTree, "a.txt"))
			if err != nil {
				errCh <- "read snapshot a.txt: " + err.Error()
				return
			}
			if string(data) != "version one\n" {
				errCh <- "snapshot a.txt = " + string(data)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}

	// Live edits (different size) and creations must invalidate the
	// cached manifest via per-entry stat validation.
	mustWriteOverlayTestFile(t, filepath.Join(root, "a.txt"), "version two is longer\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "new.txt"), "brand new\n", 0o644)
	m3, err := getSnapshotManifest(canonicalRoot)
	if err != nil {
		t.Fatal(err)
	}
	if m3 == m1 {
		t.Fatal("getSnapshotManifest after live edits returned the stale cached manifest")
	}

	s, err := PrepareSession(root, []string{"a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := readOverlayTestFile(t, filepath.Join(s.snapshotTree, "a.txt")); got != "version two is longer\n" {
		t.Errorf("snapshot a.txt after live edit = %q, want revalidated contents", got)
	}
	if got := readOverlayTestFile(t, filepath.Join(s.snapshotTree, "new.txt")); got != "brand new\n" {
		t.Errorf("snapshot new.txt = %q, want newly created live file", got)
	}
}

func TestPrepareSession_GitWorktreeFileDotGit(t *testing.T) {
	root := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, ".git"), "gitdir: /tmp/fake-worktree-git\n", 0o644)
	mustWriteOverlayTestFile(t, filepath.Join(root, "a.txt"), "hello\n", 0o644)

	s, err := PrepareSession(root, []string{"a.txt"})
	if err != nil {
		t.Fatalf("PrepareSession with worktree .git file: %v", err)
	}
	defer s.Close()

	if s.Backend() == BackendBwrapDirs {
		out, cerr := runWrappedOverlayCommand(t, s, "cat .git")
		if cerr != nil {
			t.Fatalf("runWrappedOverlayCommand(cat .git): %v (%s)", cerr, out)
		}
		if out != "gitdir: /tmp/fake-worktree-git\n" {
			t.Fatalf(".git contents inside bwrap = %q", out)
		}
	}
}
