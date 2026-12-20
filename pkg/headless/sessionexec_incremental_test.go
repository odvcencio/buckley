package headless

import (
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/sessionexec"
)

func TestValidateTranscriptEntryAppend_MatchesFullValidationAndLimits(t *testing.T) {
	base := []sessionexec.TranscriptEntry{
		{Ordinal: 3, Role: "user", Content: "hello", Tokens: 5},
		{Ordinal: 4, Role: "assistant", Content: "world", Tokens: 7},
	}

	var acc []sessionexec.TranscriptEntry
	var bytesTotal, tokensTotal int64
	for _, entry := range base {
		got, nb, nt, err := sessionexec.ValidateTranscriptEntryAppend(entry, 3+len(acc), len(acc), bytesTotal, tokensTotal)
		if err != nil {
			t.Fatalf("append ordinal %d: %v", entry.Ordinal, err)
		}
		acc = append(acc, got)
		bytesTotal = nb
		tokensTotal = nt
	}
	full, err := sessionexec.ValidateTranscriptEntries(base, 3)
	if err != nil {
		t.Fatalf("full validation failed: %v", err)
	}
	if len(acc) != len(full) {
		t.Fatalf("len mismatch: got %d, want %d", len(acc), len(full))
	}
	for i := range full {
		if acc[i] != full[i] {
			t.Fatalf("entry %d mismatch: got %+v, want %+v", i, acc[i], full[i])
		}
	}

	// Ordinal gap rejected.
	if _, _, _, err := sessionexec.ValidateTranscriptEntryAppend(
		sessionexec.TranscriptEntry{Ordinal: 99, Role: "user", Content: "x"},
		5, len(acc), bytesTotal, tokensTotal,
	); err == nil {
		t.Fatal("expected error for non-contiguous ordinal")
	}

	// Entry count cap enforced.
	if _, _, _, err := sessionexec.ValidateTranscriptEntryAppend(
		sessionexec.TranscriptEntry{Ordinal: sessionexec.MaxTranscriptEntries, Role: "user", Content: "x"},
		sessionexec.MaxTranscriptEntries, sessionexec.MaxTranscriptEntries, bytesTotal, tokensTotal,
	); err == nil {
		t.Fatal("expected error when exceeding MaxTranscriptEntries")
	}

	// Total bytes cap enforced.
	if _, _, _, err := sessionexec.ValidateTranscriptEntryAppend(
		sessionexec.TranscriptEntry{Ordinal: 5, Role: "user", Content: strings.Repeat("a", 16)},
		5, len(acc), int64(sessionexec.MaxTranscriptTotalBytes)-4, tokensTotal,
	); err == nil {
		t.Fatal("expected error when exceeding MaxTranscriptTotalBytes")
	}

	// Completion tokens cap enforced.
	if _, _, _, err := sessionexec.ValidateTranscriptEntryAppend(
		sessionexec.TranscriptEntry{Ordinal: 5, Role: "user", Content: "ok", Tokens: 10},
		5, len(acc), bytesTotal, sessionexec.MaxCompletionTokens-5,
	); err == nil {
		t.Fatal("expected error when exceeding MaxCompletionTokens")
	}
}
