package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type capturedStdout struct {
	file *os.File
	orig *os.File
}

func captureJournalStdout(t *testing.T) *capturedStdout {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	c := &capturedStdout{file: f, orig: os.Stdout}
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = c.orig
		_ = f.Close()
	})
	return c
}

func (c *capturedStdout) finish(t *testing.T) string {
	t.Helper()
	os.Stdout = c.orig
	if _, err := c.file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(c.file.Name())
	if err != nil {
		t.Fatal(err)
	}
	_ = c.file.Close()
	return string(b)
}

func swarmJournalFixture(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	peerPatchFixture(t)
}

func TestSwarmJournal_RoundTripPreservesHTMLAndPatchesFinal(t *testing.T) {
	swarmJournalFixture(t)
	id := strings.Repeat("a", 32)
	cap1 := captureJournalStdout(t)
	j, err := openSwarmJournal(id)
	if err != nil {
		t.Fatal(err)
	}
	worker := json.RawMessage(`{"index":0,"text":"<script>&\"quotes\"</script> \u2028 caf\u00e9"}`)
	if err := j.emit("worker", worker); err != nil {
		t.Fatal(err)
	}
	final := json.RawMessage(`{"success":true,"error":"","data":{"receipt_count":1,"answer":"done"}}`)
	if err := j.emit("final", final); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	live := cap1.finish(t)
	lines := strings.Split(strings.TrimSpace(live), "\n")
	if len(lines) != 2 {
		t.Fatalf("live stdout lines=%d want 2: %q", len(lines), live)
	}
	for _, line := range lines {
		var rec swarmReceiptLine
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("live line invalid: %v", err)
		}
		sum := sha256.Sum256(rec.Data)
		if rec.ID != id || rec.SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatalf("live line id/hash mismatch: %+v", rec)
		}
	}
	cap2 := captureJournalStdout(t)
	if err := recoverSwarmJournal(id); err != nil {
		t.Fatalf("recoverSwarmJournal: %v", err)
	}
	out := cap2.finish(t)
	var got struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Data    struct {
			Answer  string `json:"answer"`
			Workers []struct {
				Index int    `json:"index"`
				Text  string `json:"text"`
			} `json:"workers"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("recovered output invalid: %v\n%s", err, out)
	}
	if !got.Success || got.Data.Answer != "done" || len(got.Data.Workers) != 1 {
		t.Fatalf("recovered=%+v want success/answer/one worker", got)
	}
	w := got.Data.Workers[0]
	if w.Index != 0 || !strings.Contains(w.Text, "<script>&") || !strings.Contains(w.Text, "café") || !strings.Contains(w.Text, "\u2028") {
		t.Fatalf("worker text=%q", w.Text)
	}
}

func TestSwarmJournal_CannotClobberExistingFile(t *testing.T) {
	swarmJournalFixture(t)
	id := strings.Repeat("b", 32)
	cap1 := captureJournalStdout(t)
	j, err := openSwarmJournal(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.emit("worker", json.RawMessage(`{"index":0,"text":"first"}`)); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	_ = cap1.finish(t)
	path, err := swarmJournalPath(id)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cap2 := captureJournalStdout(t)
	defer cap2.finish(t)
	if _, err := openSwarmJournal(id); err == nil {
		t.Fatal("second openSwarmJournal succeeded, want O_EXCL error")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("journal clobbered:\nbefore %q\nafter %q", before, after)
	}
}

func TestSwarmJournal_BadIDsReject(t *testing.T) {
	swarmJournalFixture(t)
	bad := []string{"", "abc", strings.Repeat("a", 31), strings.Repeat("a", 33), strings.Repeat("A", 32), strings.Repeat("g", 32), "0123456789abcdef0123456789abcde/"}
	for _, id := range bad {
		if err := validateSwarmJournalID(id); err == nil {
			t.Errorf("validateSwarmJournalID(%q) succeeded", id)
		}
		if _, err := openSwarmJournal(id); err == nil {
			t.Errorf("openSwarmJournal(%q) succeeded", id)
		}
		if err := recoverSwarmJournal(id); err == nil {
			t.Errorf("recoverSwarmJournal(%q) succeeded", id)
		}
	}
}

func TestSwarmJournal_WrongProjectRejects(t *testing.T) {
	swarmJournalFixture(t)
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(other)
	id := strings.Repeat("c", 32)
	if _, err := openSwarmJournal(id); err == nil {
		t.Fatal("openSwarmJournal in untrusted project succeeded")
	}
	if err := recoverSwarmJournal(id); err == nil {
		t.Fatal("recoverSwarmJournal in untrusted project succeeded")
	}
}

func TestSwarmJournal_MissingFinalReturnsPartialWithAnswers(t *testing.T) {
	swarmJournalFixture(t)
	id := strings.Repeat("d", 32)
	cap1 := captureJournalStdout(t)
	j, err := openSwarmJournal(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.emit("worker", json.RawMessage(`{"index":1,"text":"partial<answer>&"}`)); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	_ = cap1.finish(t)
	cap2 := captureJournalStdout(t)
	err = recoverSwarmJournal(id)
	out := cap2.finish(t)
	if err == nil || !strings.Contains(err.Error(), "EOF without final") {
		t.Fatalf("recover err=%v want EOF without final", err)
	}
	var got struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Data    struct {
			Workers []struct {
				Index int    `json:"index"`
				Text  string `json:"text"`
			} `json:"workers"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("partial output invalid: %v\n%s", err, out)
	}
	if got.Success || got.Error == "" || len(got.Data.Workers) != 1 || got.Data.Workers[0].Text != "partial<answer>&" {
		t.Fatalf("partial=%+v", got)
	}
}

func TestSwarmJournal_IncompatibleFlagsReject(t *testing.T) {
	swarmJournalFixture(t)
	id := strings.Repeat("e", 32)
	cap1 := captureJournalStdout(t)
	j, err := openSwarmJournal(id)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		kind string
		data json.RawMessage
	}{
		{"bogus", json.RawMessage(`{"index":0}`)},
		{"", json.RawMessage(`{"index":0}`)},
		{"worker", nil},
		{"worker", json.RawMessage(`not-json`)},
		{"final", json.RawMessage(``)},
	}
	for _, tc := range cases {
		if err := j.emit(tc.kind, tc.data); err == nil {
			t.Errorf("emit(%q,%q) succeeded", tc.kind, tc.data)
		}
	}
	if err := j.emit("worker", json.RawMessage(`{"index":0,"text":"ok"}`)); err != nil {
		t.Fatalf("valid emit after rejects: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	live := cap1.finish(t)
	if n := len(strings.Split(strings.TrimSpace(live), "\n")); n != 1 {
		t.Fatalf("live lines=%d want 1 (only valid emit): %q", n, live)
	}
	path, err := swarmJournalPath(id)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(strings.Split(strings.TrimSpace(string(b)), "\n")); n != 1 {
		t.Fatalf("journal lines=%d want 1: %q", n, b)
	}
}
