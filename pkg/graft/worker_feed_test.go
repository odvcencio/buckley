package graft

import (
	"fmt"
	"strings"
	"testing"

	"github.com/odvcencio/graft/pkg/repo"
)

func newTestWorker(t *testing.T, root, runID, group string) *Worker {
	t.Helper()
	w, err := BeginWorker(root, runID, group, nil)
	if err != nil {
		t.Fatalf("BeginWorker(%q): %v", runID, err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func TestWorkerPrefix_DeterministicAndHashed(t *testing.T) {
	a := workerPrefix("session-one")
	b := workerPrefix("session-one")
	if a != b {
		t.Fatalf("prefix not deterministic: %q vs %q", a, b)
	}
	if !strings.HasPrefix(a, "buckley-") || strings.HasSuffix(a, "-") == false || len(a) != len("buckley-")+16+1 {
		t.Fatalf("unexpected prefix %q", a)
	}
	if strings.Contains(a, "session-one") {
		t.Fatalf("prefix leaks group: %q", a)
	}
	if workerPrefix("session-two") == a {
		t.Fatalf("different groups share prefix")
	}
}

func TestWorkerInbox_LimitsToNewest16(t *testing.T) {
	r, err := repo.Init(t.TempDir())
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	sender := newTestWorker(t, r.RootDir, "run-1", "group-1")
	recipient := newTestWorker(t, r.RootDir, "run-2", "group-1")
	for i := 1; i <= 17; i++ {
		text := fmt.Sprintf("msg-%02d", i)
		if err := sender.Send("run-2", text); err != nil {
			t.Fatalf("Send %d: %v", i, err)
		}
	}
	msgs, err := recipient.Inbox()
	if err != nil {
		t.Fatalf("Inbox: %v", err)
	}
	if len(msgs) != 16 {
		t.Fatalf("Inbox len = %d, want 16: %+v", len(msgs), msgs)
	}
	if msgs[0].Text != "msg-17" {
		t.Fatalf("newest message not first: %+v", msgs[0])
	}
	for _, m := range msgs {
		if m.Text == "msg-01" {
			t.Fatalf("oldest message retained, want dropped: %+v", msgs)
		}
	}
	foundSecond := false
	for _, m := range msgs {
		if m.Text == "msg-02" {
			foundSecond = true
		}
	}
	if !foundSecond {
		t.Fatalf("second-oldest message missing: %+v", msgs)
	}
}

func TestWorkerIntegration_ThreeWorkers(t *testing.T) {
	r, err := repo.Init(t.TempDir())
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	w1 := newTestWorker(t, r.RootDir, "run-1", "group-1")
	w2 := newTestWorker(t, r.RootDir, "run-2", "group-1")
	outsider := newTestWorker(t, r.RootDir, "run-3", "group-2")
	if w1.RunID() != "run-1" {
		t.Fatalf("RunID() = %q, want run-1", w1.RunID())
	}
	// Peers: same-group only, excluding self and outsider.
	peers, err := w1.Peers()
	if err != nil {
		t.Fatalf("Peers: %v", err)
	}
	if len(peers) != 1 || peers[0].RunID != "run-2" {
		t.Fatalf("Peers() = %+v, want only run-2", peers)
	}
	peers2, err := outsider.Peers()
	if err != nil {
		t.Fatalf("outsider Peers: %v", err)
	}
	if len(peers2) != 0 {
		t.Fatalf("outsider Peers() = %+v, want none", peers2)
	}
	// Invalid receiver: outsider and unknown are not in this group.
	if err := w1.Send("run-3", "hello"); err == nil {
		t.Fatal("Send to outsider: expected error")
	}
	if err := w1.Send("nope", "hello"); err == nil {
		t.Fatal("Send to unknown: expected error")
	}
	// Direct send appears in recipient inbox only.
	if err := w1.Send("run-2", "direct hello"); err != nil {
		t.Fatalf("Send direct: %v", err)
	}
	msgs, err := w2.Inbox()
	if err != nil {
		t.Fatalf("Inbox: %v", err)
	}
	foundDirect := false
	for _, m := range msgs {
		if m.From == "run-1" && m.To == "run-2" && m.Text == "direct hello" {
			foundDirect = true
		}
	}
	if !foundDirect {
		t.Fatalf("direct message not in run-2 inbox: %+v", msgs)
	}
	if msgs, err := outsider.Inbox(); err != nil || len(msgs) != 0 {
		t.Fatalf("outsider inbox = %+v, %v; want empty (scope)", msgs, err)
	}
	// Broadcast reaches same-group peer, not outsider.
	if err := w1.Send("*", "broadcast hello"); err != nil {
		t.Fatalf("Send broadcast: %v", err)
	}
	msgs, err = w2.Inbox()
	if err != nil {
		t.Fatalf("Inbox after broadcast: %v", err)
	}
	foundBroadcast := false
	for _, m := range msgs {
		if m.From == "run-1" && m.To == "*" && m.Text == "broadcast hello" {
			foundBroadcast = true
		}
	}
	if !foundBroadcast {
		t.Fatalf("broadcast not in run-2 inbox: %+v", msgs)
	}
	if msgs, err := outsider.Inbox(); err != nil || len(msgs) != 0 {
		t.Fatalf("outsider inbox after broadcast = %+v, %v; want empty (scope)", msgs, err)
	}
	// Close removes the worker from peers.
	if err := w2.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	peers, err = w1.Peers()
	if err != nil {
		t.Fatalf("Peers after Close: %v", err)
	}
	for _, p := range peers {
		if p.RunID == "run-2" {
			t.Fatalf("closed worker still listed as peer: %+v", peers)
		}
	}
}

func inboxTexts(t *testing.T, w *Worker) []string {
	t.Helper()
	msgs, err := w.Inbox()
	if err != nil {
		t.Fatalf("Inbox: %v", err)
	}
	texts := make([]string, 0, len(msgs))
	for _, m := range msgs {
		texts = append(texts, m.Text)
	}
	return texts
}

func requireTexts(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("inbox texts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("inbox texts = %v, want %v", got, want)
		}
	}
}

func TestWorkerInbox_IncrementalCursorRepeatedPolls(t *testing.T) {
	r, err := repo.Init(t.TempDir())
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	sender := newTestWorker(t, r.RootDir, "run-1", "group-1")
	recipient := newTestWorker(t, r.RootDir, "run-2", "group-1")

	if err := sender.Send("run-2", "one"); err != nil {
		t.Fatalf("Send one: %v", err)
	}
	requireTexts(t, inboxTexts(t, recipient), "one")
	if recipient.feedCursor.processed == 0 || recipient.feedCursor.headHash == "" || len(recipient.feedCursor.messages) != 1 {
		t.Fatalf("inbox cursor not populated after first poll: %+v", recipient.feedCursor)
	}

	// A message published after the first poll must appear ahead of the
	// cached record on the next poll.
	if err := sender.Send("run-2", "two"); err != nil {
		t.Fatalf("Send two: %v", err)
	}
	requireTexts(t, inboxTexts(t, recipient), "two", "one")
	processedWithTwo := recipient.feedCursor.processed

	// A poll with no new messages returns the same result from cache and
	// does not advance the processed count.
	requireTexts(t, inboxTexts(t, recipient), "two", "one")
	if recipient.feedCursor.processed != processedWithTwo {
		t.Fatalf("cursor processed changed with no new events: %d -> %d", processedWithTwo, recipient.feedCursor.processed)
	}

	// Broadcast messages flow through the same incremental path.
	if err := sender.Send("*", "three"); err != nil {
		t.Fatalf("Send broadcast: %v", err)
	}
	requireTexts(t, inboxTexts(t, recipient), "three", "two", "one")
}

func TestWorkerPeers_ResourcesIndexedByAgent(t *testing.T) {
	r, err := repo.Init(t.TempDir())
	if err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	w1, err := BeginWorker(r.RootDir, "run-1", "group-r", []string{"shared-a.txt"})
	if err != nil {
		t.Fatalf("BeginWorker run-1: %v", err)
	}
	defer func() { _ = w1.Close() }()
	w2, err := BeginWorker(r.RootDir, "run-2", "group-r", []string{"shared-c.txt", "shared-b.txt"})
	if err != nil {
		t.Fatalf("BeginWorker run-2: %v", err)
	}
	defer func() { _ = w2.Close() }()

	peers, err := w1.Peers()
	if err != nil {
		t.Fatalf("Peers: %v", err)
	}
	if len(peers) != 1 || peers[0].RunID != "run-2" {
		t.Fatalf("Peers() = %+v, want only run-2", peers)
	}
	want := []string{"shared-b.txt", "shared-c.txt"}
	if len(peers[0].Resources) != len(want) {
		t.Fatalf("peer resources = %v, want %v", peers[0].Resources, want)
	}
	for i := range want {
		if peers[0].Resources[i] != want[i] {
			t.Fatalf("peer resources = %v, want %v", peers[0].Resources, want)
		}
	}

	peers2, err := w2.Peers()
	if err != nil {
		t.Fatalf("Peers: %v", err)
	}
	if len(peers2) != 1 || len(peers2[0].Resources) != 1 || peers2[0].Resources[0] != "shared-a.txt" {
		t.Fatalf("Peers() from run-2 = %+v, want run-1 with [shared-a.txt]", peers2)
	}
}
