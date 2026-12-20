package storage

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestDecidePendingApproval_ExpiredApprovalCannotBeApproved(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "expired-approval.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const sessionID = "session-expired-approval"
	const approvalID = "expired-approval"
	createPendingApprovalTestSession(t, store, sessionID)
	now := time.Now().UTC()
	if err := store.CreatePendingApproval(&PendingApproval{
		ID: approvalID, SessionID: sessionID, ToolName: "write_file", ToolInput: `{"path":"README.md"}`,
		RiskScore: 50, Status: "pending", ExpiresAt: now.Add(-time.Minute), CreatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	if _, duplicate, err := store.DecidePendingApproval(
		approvalID, sessionID, "approved", "operator@example.test", "reviewed", now,
	); !errors.Is(err, ErrApprovalDecisionConflict) || duplicate {
		t.Fatalf("decision for expired approval: duplicate=%v, err=%v; want decision conflict", duplicate, err)
	}
	approval, err := store.GetPendingApproval(approvalID)
	if err != nil {
		t.Fatal(err)
	}
	if approval == nil || approval.Status != "pending" {
		t.Fatalf("expired approval after rejected decision = %#v, want pending", approval)
	}
}

func TestDecidePendingApproval_LocalTimezoneFutureExpiryAllowed(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "local-tz-approval.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const sessionID = "session-local-tz-approval"
	const approvalID = "local-tz-approval"
	createPendingApprovalTestSession(t, store, sessionID)
	pst := time.FixedZone("PST", -8*3600)
	now := time.Now().In(pst)
	if err := store.CreatePendingApproval(&PendingApproval{
		ID: approvalID, SessionID: sessionID, ToolName: "write_file", ToolInput: `{"path":"README.md"}`,
		RiskScore: 50, Status: "pending", ExpiresAt: now.Add(5 * time.Minute), CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	got, duplicate, err := store.DecidePendingApproval(
		approvalID, sessionID, "approved", "operator@example.test", "reviewed", now,
	)
	if err != nil || duplicate || got == nil || got.Status != "approved" {
		t.Fatalf("DecidePendingApproval(local-tz future) = (%#v, dup=%v, err=%v), want approved", got, duplicate, err)
	}
}

func TestPrivateSQLiteFile_TightensExistingPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file mode bits are not stable on Windows")
	}

	path := filepath.Join(t.TempDir(), "existing.db")
	if err := os.WriteFile(path, []byte("database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateSQLiteFile(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("existing db permissions = %o, want 600", got)
	}
}
