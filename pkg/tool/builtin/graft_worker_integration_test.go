package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/odvcencio/graft/pkg/entity"
	"github.com/odvcencio/graft/pkg/repo"

	"m31labs.dev/buckley/pkg/graft"
)

const pairSource = "package pair\n\nfunc Alpha() string {\n\treturn \"alpha\"\n}\n\nfunc Beta() string {\n\treturn \"beta\"\n}\n"

func graftKey(t *testing.T, list *entity.EntityList, name string) string {
	t.Helper()
	for _, e := range list.Entities {
		if e.Name == name {
			return e.IdentityKey()
		}
	}
	t.Fatalf("entity %q not found in %+v", name, list.Entities)
	return ""
}

func newAttached(t *testing.T, root string, w *graft.Worker, resources []string) *graft.Worker {
	t.Helper()
	attached, err := graft.AttachWorker(root, w.RunID(), "g1", w.ID(), resources)
	if err != nil {
		t.Fatalf("AttachWorker(%s): %v", w.ID(), err)
	}
	return attached
}

func runEdit(w *graft.Worker, root, oldStr, newStr string) *Result {
	tool := &EditFileTool{Guard: w}
	tool.SetWorkDir(root)
	res, _ := tool.Execute(map[string]any{"path": "pair.go", "old_string": oldStr, "new_string": newStr})
	return res
}

func TestGraftWorkerIntegration_ConcurrentScopedEditsAndRollback(t *testing.T) {
	root := t.TempDir()
	if _, err := repo.Init(root); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "pair.go"), []byte(pairSource), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := entity.Extract("pair.go", []byte(pairSource))
	if err != nil {
		t.Fatalf("entity.Extract: %v", err)
	}
	resA := "pair.go::" + graftKey(t, list, "Alpha")
	resB := "pair.go::" + graftKey(t, list, "Beta")

	wA, err := graft.BeginWorker(root, "run-a", "g1", []string{resA})
	if err != nil {
		t.Fatalf("BeginWorker A: %v", err)
	}
	defer func() { _ = wA.Close() }()
	wB, err := graft.BeginWorker(root, "run-b", "g1", []string{resB})
	if err != nil {
		t.Fatalf("BeginWorker B: %v", err)
	}
	defer func() { _ = wB.Close() }()

	if _, err := graft.BeginWorker(root, "run-c", "g1", []string{resA}); err == nil {
		t.Fatal("third worker claiming Alpha should fail")
	}

	attachedA := newAttached(t, root, wA, []string{resA})
	attachedB := newAttached(t, root, wB, []string{resB})

	coordA := &GraftCoordTool{Worker: wA}
	peersRes, err := coordA.Execute(map[string]any{"action": "peers"})
	if err != nil || peersRes == nil || !peersRes.Success {
		t.Fatalf("peers: res=%+v err=%v", peersRes, err)
	}
	peers, ok := peersRes.Data["peers"].([]graft.Peer)
	if !ok {
		t.Fatalf("peers Data[peers] type %T, want []graft.Peer", peersRes.Data["peers"])
	}
	if len(peers) != 1 {
		t.Fatalf("peers = %+v, want one peer", peers)
	}
	if peers[0].RunID != "run-b" {
		t.Fatalf("peer RunID = %q, want run-b", peers[0].RunID)
	}
	if len(peers[0].Resources) != 1 || peers[0].Resources[0] != resB {
		t.Fatalf("peer Resources = %v, want [%s]", peers[0].Resources, resB)
	}
	sendRes, err := coordA.Execute(map[string]any{"action": "send", "to": "run-b", "message": "hello beta"})
	if err != nil || sendRes == nil || !sendRes.Success {
		t.Fatalf("send: res=%+v err=%v", sendRes, err)
	}
	coordB := &GraftCoordTool{Worker: wB}
	inboxRes, err := coordB.Execute(map[string]any{"action": "inbox"})
	if err != nil || inboxRes == nil || !inboxRes.Success {
		t.Fatalf("inbox: res=%+v err=%v", inboxRes, err)
	}
	messages, ok := inboxRes.Data["messages"].([]graft.Message)
	if !ok {
		t.Fatalf("inbox Data[messages] type %T, want []graft.Message", inboxRes.Data["messages"])
	}
	if len(messages) != 1 {
		t.Fatalf("messages = %+v, want one message", messages)
	}
	if messages[0].Text != "hello beta" || messages[0].To != "run-b" {
		t.Fatalf("message = %+v, want text hello beta to run-b", messages[0])
	}

	if res := runEdit(attachedA, root, "return \"beta\"", "return \"cross\" "); res == nil || res.Success {
		t.Fatalf("cross edit of Beta by Alpha worker should be rejected: %+v", res)
	}
	if res := runEdit(attachedB, root, "return \"alpha\"", "return \"cross\" "); res == nil || res.Success {
		t.Fatalf("cross edit of Alpha by Beta worker should be rejected: %+v", res)
	}
	got, _ := os.ReadFile(filepath.Join(root, "pair.go"))
	if string(got) != pairSource {
		t.Fatalf("rejected edits modified file:\n%s", got)
	}

	start := make(chan struct{})
	results := make([]*Result, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		results[0] = runEdit(attachedA, root, "alpha", "alpha-v2")
	}()
	go func() {
		defer wg.Done()
		<-start
		results[1] = runEdit(attachedB, root, "beta", "beta-v2")
	}()
	close(start)
	wg.Wait()
	for i, r := range results {
		if r == nil || !r.Success {
			t.Fatalf("concurrent edit %d failed: %+v", i, r)
		}
	}
	got, err = os.ReadFile(filepath.Join(root, "pair.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "alpha-v2") || !strings.Contains(string(got), "beta-v2") {
		t.Fatalf("lost update:\n%s", got)
	}

	if err := wA.Close(); err != nil {
		t.Fatalf("Close A: %v", err)
	}
	if _, err := graft.BeginWorker(root, "run-c", "g1", []string{resA, resB}); err == nil {
		t.Fatal("claiming [A,B] while B is held should fail")
	}
	wD, err := graft.BeginWorker(root, "run-d", "g1", []string{resA})
	if err != nil {
		t.Fatalf("rollback should release partially acquired Alpha claim: %v", err)
	}
	if err := wD.Close(); err != nil {
		t.Fatalf("Close D: %v", err)
	}
	if err := wB.Close(); err != nil {
		t.Fatalf("Close B: %v", err)
	}
	wE, err := graft.BeginWorker(root, "run-e", "g1", []string{resB})
	if err != nil {
		t.Fatalf("reclaim Beta after Close should succeed: %v", err)
	}
	_ = wE.Close()
}
