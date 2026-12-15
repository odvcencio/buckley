package builtin

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/scratch"
)

func clearScratchEnv(t *testing.T) {
	t.Helper()
	t.Setenv("BUCKLEY_SWARM_CONTROL_SOCKET", "")
	t.Setenv("BUCKLEY_SCRATCH_GRPC_ADDR", "")
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	t.Setenv("BUCKLEY_SCRATCH_DIR", "")
	t.Setenv("BUCKLEY_SWARM_ID", "")
	t.Setenv("BUCKLEY_WORKER_ID", "")
}

func TestScratchPutQueryDirectRoundtrip(t *testing.T) {
	clearScratchEnv(t)
	dir := t.TempDir()

	putTool := NewScratchPutTool(dir)
	res, err := putTool.Execute(map[string]any{
		"text":     "quixotic zephyr needle in the scratch haystack",
		"id":       "entry-1",
		"kind":     "note",
		"symbol":   "FindThing",
		"file":     "pkg/find.go",
		"metadata": map[string]any{"source": "direct-test"},
	})
	if err != nil {
		t.Fatalf("scratch_put execute: %v", err)
	}
	if !res.Success {
		t.Fatalf("scratch_put failed: %s", res.Error)
	}
	if got := res.Data["backend"]; got != "corkscrewdb" {
		t.Fatalf("backend = %v, want corkscrewdb", got)
	}
	entry, ok := res.Data["entry"].(scratch.Entry)
	if !ok {
		t.Fatalf("entry type = %T, want scratch.Entry", res.Data["entry"])
	}
	if entry.ID != "entry-1" {
		t.Fatalf("entry ID = %q, want entry-1", entry.ID)
	}
	if entry.Text != "quixotic zephyr needle in the scratch haystack" {
		t.Fatalf("entry Text = %q", entry.Text)
	}
	if entry.Kind != "note" || entry.Symbol != "FindThing" || entry.File != "pkg/find.go" {
		t.Fatalf("entry kind/symbol/file = %q/%q/%q", entry.Kind, entry.Symbol, entry.File)
	}
	if entry.Metadata["source"] != "direct-test" {
		t.Fatalf("entry metadata = %v", entry.Metadata)
	}

	queryTool := &ScratchQueryTool{}
	queryTool.SetWorkDir(dir)
	qres, err := queryTool.Execute(map[string]any{
		"query":        "quixotic zephyr",
		"kind":         "note",
		"limit":        float64(5),
		"lexical_only": true,
	})
	if err != nil {
		t.Fatalf("scratch_query execute: %v", err)
	}
	if !qres.Success {
		t.Fatalf("scratch_query failed: %s", qres.Error)
	}
	if got := qres.Data["backend"]; got != "corkscrewdb" {
		t.Fatalf("query backend = %v, want corkscrewdb", got)
	}
	count, _ := qres.Data["count"].(int)
	if count < 1 {
		t.Fatalf("query count = %v, want >= 1 (data=%v)", qres.Data["count"], qres.Data)
	}
	hits, ok := qres.Data["hits"].([]scratch.Hit)
	if !ok {
		t.Fatalf("hits type = %T, want []scratch.Hit", qres.Data["hits"])
	}
	found := false
	for _, hit := range hits {
		if hit.Entry.ID == "entry-1" {
			found = true
			if hit.Entry.Text != entry.Text {
				t.Fatalf("hit text = %q, want %q", hit.Entry.Text, entry.Text)
			}
		}
	}
	if !found {
		t.Fatalf("hits do not contain entry-1: %+v", hits)
	}
}

func TestScratchToolsDisabledByEnv(t *testing.T) {
	clearScratchEnv(t)
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "1")
	// Disabled takes precedence even when a control socket is configured.
	t.Setenv("BUCKLEY_SWARM_CONTROL_SOCKET", "/nonexistent/swarm.sock")

	putRes, err := NewScratchPutTool(t.TempDir()).Execute(map[string]any{"text": "hello"})
	if err != nil {
		t.Fatalf("scratch_put execute: %v", err)
	}
	if !putRes.Success || putRes.Data["disabled"] != true {
		t.Fatalf("scratch_put disabled result = %+v", putRes.Data)
	}

	queryRes, err := NewScratchQueryTool(t.TempDir()).Execute(map[string]any{"query": "hello"})
	if err != nil {
		t.Fatalf("scratch_query execute: %v", err)
	}
	if !queryRes.Success || queryRes.Data["disabled"] != true {
		t.Fatalf("scratch_query disabled result = %+v", queryRes.Data)
	}
}

func TestScratchToolsRequireTextAndQuery(t *testing.T) {
	clearScratchEnv(t)

	res, err := NewScratchPutTool(t.TempDir()).Execute(map[string]any{"text": "   "})
	if err != nil {
		t.Fatalf("scratch_put execute: %v", err)
	}
	if res.Success || res.Error == "" {
		t.Fatalf("empty text should fail, got %+v", res)
	}

	res, err = NewScratchQueryTool(t.TempDir()).Execute(map[string]any{})
	if err != nil {
		t.Fatalf("scratch_query execute: %v", err)
	}
	if res.Success || res.Error == "" {
		t.Fatalf("missing query should fail, got %+v", res)
	}
}

func TestRequestScopeNoSocket(t *testing.T) {
	clearScratchEnv(t)

	res, err := NewRequestScopeTool().Execute(map[string]any{
		"action":  "ask",
		"message": "which database should I use?",
	})
	if err != nil {
		t.Fatalf("request_scope execute: %v", err)
	}
	if !res.Success {
		t.Fatalf("request_scope failed: %s", res.Error)
	}
	if res.Data["sent"] != false {
		t.Fatalf("sent = %v, want false", res.Data["sent"])
	}
	if res.Data["reason"] != "no parent swarm control socket" {
		t.Fatalf("reason = %v", res.Data["reason"])
	}
}

func TestRequestScopeValidation(t *testing.T) {
	clearScratchEnv(t)
	tool := NewRequestScopeTool()

	res, err := tool.Execute(map[string]any{"action": "explode", "message": "hi"})
	if err != nil {
		t.Fatalf("request_scope execute: %v", err)
	}
	if res.Success || res.Error == "" {
		t.Fatalf("invalid action should fail, got %+v", res)
	}

	res, err = tool.Execute(map[string]any{"action": "blocked"})
	if err != nil {
		t.Fatalf("request_scope execute: %v", err)
	}
	if res.Success || res.Error == "" {
		t.Fatalf("missing message should fail, got %+v", res)
	}
}

type mockSwarmControl struct {
	mu        sync.Mutex
	putEntry  scratch.Entry
	queryOpts scratch.QueryOptions
	signal    map[string]any
	puts      int
	queries   int
	signals   int
}

func (m *mockSwarmControl) snapshot() (scratch.Entry, scratch.QueryOptions, map[string]any, int, int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.putEntry, m.queryOpts, m.signal, m.puts, m.queries, m.signals
}

func writeMockJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// startMockSwarmControlSocket serves the swarm wire protocol on a short
// Unix socket under /tmp so the path never overflows sun_path.
func startMockSwarmControlSocket(t *testing.T) (string, *mockSwarmControl) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "bsw-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sockPath := filepath.Join(dir, "sw.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sockPath, err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	mock := &mockSwarmControl{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/scratch/put", func(w http.ResponseWriter, r *http.Request) {
		var entry scratch.Entry
		if err := json.NewDecoder(r.Body).Decode(&entry); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mock.mu.Lock()
		mock.putEntry = entry
		mock.puts++
		mock.mu.Unlock()
		writeMockJSON(w, map[string]any{"entry": entry, "backend": "mock"})
	})
	mux.HandleFunc("/v1/scratch/query", func(w http.ResponseWriter, r *http.Request) {
		var opts scratch.QueryOptions
		if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		hits := []any{
			map[string]any{
				"Entry": map[string]any{"ID": "entry-9", "Text": "mock hit needle"},
				"Score": 1.5,
			},
		}
		mock.mu.Lock()
		mock.queryOpts = opts
		mock.queries++
		mock.mu.Unlock()
		writeMockJSON(w, map[string]any{"hits": hits, "count": len(hits), "backend": "mock"})
	})
	mux.HandleFunc("/v1/worker_signal", func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mock.mu.Lock()
		mock.signal = payload
		mock.signals++
		mock.mu.Unlock()
		writeMockJSON(w, SwarmControlActionResult{Success: true, Action: "worker_signal", Message: "accepted"})
	})

	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })

	return sockPath, mock
}

func TestScratchToolsViaSwarmControlSocket(t *testing.T) {
	clearScratchEnv(t)
	sockPath, mock := startMockSwarmControlSocket(t)
	t.Setenv("BUCKLEY_SWARM_CONTROL_SOCKET", sockPath)
	t.Setenv("BUCKLEY_WORKER_ID", "worker-env")

	putRes, err := NewScratchPutTool(t.TempDir()).Execute(map[string]any{
		"text":      "needle via socket",
		"id":        "entry-9",
		"kind":      "finding",
		"symbol":    "DoThing",
		"file":      "pkg/do.go",
		"worker_id": "worker-7",
		"metadata":  map[string]string{"via": "socket"},
	})
	if err != nil {
		t.Fatalf("scratch_put execute: %v", err)
	}
	if !putRes.Success {
		t.Fatalf("scratch_put failed: %s", putRes.Error)
	}
	if got := putRes.Data["backend"]; got != "mock" {
		t.Fatalf("put backend = %v, want mock", got)
	}
	entrySaved, ok := putRes.Data["entry"].(scratch.Entry)
	if !ok {
		t.Fatalf("put entry type = %T, want scratch.Entry (%v)", putRes.Data["entry"], putRes.Data["entry"])
	}
	if entrySaved.Text != "needle via socket" {
		t.Fatalf("put entry Text = %v", entrySaved.Text)
	}

	queryRes, err := NewScratchQueryTool(t.TempDir()).Execute(map[string]any{
		"query":        "needle",
		"kind":         "finding",
		"worker_id":    "worker-7",
		"limit":        float64(3),
		"lexical_only": true,
	})
	if err != nil {
		t.Fatalf("scratch_query execute: %v", err)
	}
	if !queryRes.Success {
		t.Fatalf("scratch_query failed: %s", queryRes.Error)
	}
	if got := queryRes.Data["backend"]; got != "mock" {
		t.Fatalf("query backend = %v, want mock", got)
	}
	if got := queryRes.Data["count"]; got != 1 {
		t.Fatalf("query count = %v (%T), want 1", got, got)
	}

	gotEntry, gotOpts, _, puts, queries, _ := mock.snapshot()
	if puts != 1 || queries != 1 {
		t.Fatalf("mock puts/queries = %d/%d, want 1/1", puts, queries)
	}
	if gotEntry.Text != "needle via socket" || gotEntry.ID != "entry-9" ||
		gotEntry.Kind != "finding" || gotEntry.Symbol != "DoThing" || gotEntry.File != "pkg/do.go" {
		t.Fatalf("mock put entry = %+v", gotEntry)
	}
	if gotEntry.WorkerID != "worker-7" {
		t.Fatalf("mock put WorkerID = %q, want worker-7 (explicit param beats env)", gotEntry.WorkerID)
	}
	if gotEntry.Metadata["via"] != "socket" {
		t.Fatalf("mock put metadata = %v", gotEntry.Metadata)
	}
	if gotOpts.Query != "needle" || gotOpts.Kind != "finding" || gotOpts.WorkerID != "worker-7" ||
		gotOpts.Limit != 3 || !gotOpts.LexicalOnly {
		t.Fatalf("mock query opts = %+v", gotOpts)
	}
}

func TestRequestScopeViaSwarmControlSocket(t *testing.T) {
	clearScratchEnv(t)
	sockPath, mock := startMockSwarmControlSocket(t)
	t.Setenv("BUCKLEY_SWARM_CONTROL_SOCKET", sockPath)
	t.Setenv("BUCKLEY_WORKER_ID", "worker-42")

	res, err := NewRequestScopeTool().Execute(map[string]any{
		"action":    "expand_scope",
		"message":   "need access to the billing package",
		"resources": []any{"pkg/billing/", "docs/billing.md"},
	})
	if err != nil {
		t.Fatalf("request_scope execute: %v", err)
	}
	if !res.Success {
		t.Fatalf("request_scope failed: %s", res.Error)
	}
	if res.Data["sent"] != true {
		t.Fatalf("sent = %v, want true", res.Data["sent"])
	}
	resp, ok := res.Data["response"].(SwarmControlActionResult)
	if !ok {
		t.Fatalf("response type = %T, want SwarmControlActionResult", res.Data["response"])
	}
	if !resp.Success || resp.Action != "worker_signal" {
		t.Fatalf("response = %+v", resp)
	}

	_, _, signal, _, _, signals := mock.snapshot()
	if signals != 1 {
		t.Fatalf("mock signals = %d, want 1", signals)
	}
	if signal["worker_id"] != "worker-42" {
		t.Fatalf("signal worker_id = %v, want worker-42", signal["worker_id"])
	}
	if signal["action"] != "expand_scope" || signal["message"] != "need access to the billing package" {
		t.Fatalf("signal action/message = %v/%v", signal["action"], signal["message"])
	}
	resources, ok := signal["resources"].([]any)
	if !ok || len(resources) != 2 || resources[0] != "pkg/billing/" || resources[1] != "docs/billing.md" {
		t.Fatalf("signal resources = %v", signal["resources"])
	}
}

func TestScratchPutQueryViaGRPCAddr(t *testing.T) {
	clearScratchEnv(t)
	dir := t.TempDir()
	store, err := scratch.Open(dir, scratch.Options{})
	if err != nil {
		t.Fatalf("scratch.Open: %v", err)
	}
	defer store.Close()

	srv, err := scratch.StartGRPCServer(store)
	if err != nil {
		t.Fatalf("StartGRPCServer: %v", err)
	}
	defer srv.Close()

	t.Setenv("BUCKLEY_SCRATCH_GRPC_ADDR", srv.Addr())
	t.Setenv("BUCKLEY_SWARM_ID", "sw-grpc")
	t.Setenv("BUCKLEY_WORKER_ID", "w-grpc")

	putRes, err := NewScratchPutTool().Execute(map[string]any{
		"text": "shared gRPC scratch entry",
		"kind": "finding",
		"file": "pkg/a.go",
	})
	if err != nil || !putRes.Success {
		t.Fatalf("scratch_put via grpc = (%+v, %v)", putRes, err)
	}
	if putRes.Data["backend"] != "corkscrewdb-grpc" {
		t.Fatalf("put backend = %v, want corkscrewdb-grpc", putRes.Data["backend"])
	}

	qRes, err := NewScratchQueryTool().Execute(map[string]any{
		"query": "shared gRPC",
	})
	if err != nil || !qRes.Success {
		t.Fatalf("scratch_query via grpc = (%+v, %v)", qRes, err)
	}
	if qRes.Data["backend"] != "corkscrewdb-grpc" {
		t.Fatalf("query backend = %v, want corkscrewdb-grpc", qRes.Data["backend"])
	}
	if qRes.Data["count"] != 1 {
		t.Fatalf("query count = %v, want 1", qRes.Data["count"])
	}
}

func TestRepoRecallTool_ReadMissingStoreAndGotchaRoundtrip(t *testing.T) {
	clearScratchEnv(t)
	workDir := t.TempDir()

	tool := NewRepoRecallTool(workDir)
	missingRes, err := tool.Execute(map[string]any{"query": "overlay lock"})
	if err != nil || !missingRes.Success {
		t.Fatalf("missing repo_recall = (%+v, %v)", missingRes, err)
	}
	if missingRes.Data["exists"] != false || missingRes.Data["count"] != 0 {
		t.Fatalf("unexpected missing store data: %+v", missingRes.Data)
	}
	if scratch.RepoMemoryExists(workDir) {
		t.Fatal("querying empty repo should not create .buckley/repo.csdb")
	}

	putRes, err := tool.Execute(map[string]any{
		"put_gotcha": true,
		"text":       "never lock package dir without releasing file mutex",
		"file":       "pkg/overlay/reconcile.go",
		"symbol":     "Reconciler.CommitBatch",
	})
	if err != nil || !putRes.Success {
		t.Fatalf("repo_recall put_gotcha = (%+v, %v)", putRes, err)
	}

	hitRes, err := tool.Execute(map[string]any{
		"query":  "file mutex",
		"file":   "pkg/overlay/reconcile.go",
		"symbol": "Reconciler.CommitBatch",
	})
	if err != nil || !hitRes.Success {
		t.Fatalf("repo_recall query = (%+v, %v)", hitRes, err)
	}
	if hitRes.Data["exists"] != true || hitRes.Data["count"] != 1 {
		t.Fatalf("unexpected query result: %+v", hitRes.Data)
	}
}

func TestEusociaCheckTool_OverlaySyntaxClaimsAndSizing(t *testing.T) {
	workDir := t.TempDir()
	// Create a big file >1800 lines to trigger the writable-claim sizing warning.
	bigContent := strings.Repeat("// line\n", 1850)
	if err := os.WriteFile(filepath.Join(workDir, "big.go"), []byte(bigContent), 0o644); err != nil {
		t.Fatal(err)
	}

	sess, err := overlay.PrepareSession(workDir, []string{"planned_wave.eus"})
	if err != nil {
		t.Fatalf("PrepareSession: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	writeTool := &WriteFileTool{}
	writeTool.SetWorkDir(workDir)
	writeTool.SetOverlaySession(sess)

	checkTool := &eusociaCheckTool{}
	checkTool.SetWorkDir(workDir)
	checkTool.SetOverlaySession(sess)

	// 1. Valid .eus written only inside the overlay (not yet on host disk),
	//    claiming big.go (1850 lines) so it emits a sizing warning.
	validEUS := `
swarm "wave_next" {
  model = "openrouter/meta/muse-ember-1.1:free"
  worker "w1" {
    resources = ["big.go"]
    initial_task = "refactor big.go"
  }
}
`
	if wres, werr := writeTool.Execute(map[string]any{"path": "planned_wave.eus", "content": validEUS}); werr != nil || !wres.Success {
		t.Fatalf("WriteFileTool overlay: res=%+v err=%v", wres, werr)
	}
	if _, statErr := os.Stat(filepath.Join(workDir, "planned_wave.eus")); !os.IsNotExist(statErr) {
		t.Fatalf("expected planned_wave.eus only in overlay before commit, got stat=%v", statErr)
	}

	res, err := checkTool.Execute(map[string]any{"path": "planned_wave.eus"})
	if err != nil || !res.Success {
		t.Fatalf("eusocia_check valid overlay failed: res=%+v err=%v", res, err)
	}
	if res.Data["valid"] != true || res.Data["worker_count"] != 1 {
		t.Fatalf("unexpected valid metadata: %+v", res.Data)
	}
	warnings, _ := res.Data["warnings"].([]string)
	if len(warnings) == 0 || !strings.Contains(warnings[0], ">1800 LOC") {
		t.Fatalf("expected >1800 LOC sizing warning, got %+v", res.Data["warnings"])
	}

	// 2. Conflicting claims (BUC1101) fail cleanly.
	conflictEUS := `
swarm "conflict" {
  model = "openrouter/meta/muse-ember-1.1:free"
  worker "w1" {
    resources = ["big.go"]
    initial_task = "first"
  }
  worker "w2" {
    resources = ["big.go"]
    initial_task = "second"
  }
}
`
	if wres, werr := writeTool.Execute(map[string]any{"path": "planned_wave.eus", "content": conflictEUS}); werr != nil || !wres.Success {
		t.Fatalf("WriteFileTool conflict: res=%+v err=%v", wres, werr)
	}
	conflictRes, err := checkTool.Execute(map[string]any{"path": "planned_wave.eus"})
	if err != nil || conflictRes.Success {
		t.Fatalf("expected conflict check failure, got res=%+v err=%v", conflictRes, err)
	}
	if !strings.Contains(conflictRes.Error, "BUC1101") {
		t.Fatalf("expected BUC1101 in conflict error, got %q", conflictRes.Error)
	}

	// 3. Syntax error returns structured pinpoint diagnostics.
	syntaxEUS := "swarm \"broken\" {\n  model = \n}\n"
	if wres, werr := writeTool.Execute(map[string]any{"path": "planned_wave.eus", "content": syntaxEUS}); werr != nil || !wres.Success {
		t.Fatalf("WriteFileTool syntax: res=%+v err=%v", wres, werr)
	}
	syntaxRes, err := checkTool.Execute(map[string]any{"path": "planned_wave.eus"})
	if err != nil || syntaxRes.Success {
		t.Fatalf("expected syntax failure, got res=%+v err=%v", syntaxRes, err)
	}
	if diags, _ := syntaxRes.Data["diagnostics"].([]string); len(diags) == 0 {
		t.Fatalf("expected formatted diagnostics on syntax error, got %+v", syntaxRes.Data)
	}

	// 4. Escaping workspace path is rejected.
	escapeRes, err := checkTool.Execute(map[string]any{"path": "../outside.eus"})
	if err != nil || escapeRes.Success {
		t.Fatalf("expected workspace escape rejection, got res=%+v err=%v", escapeRes, err)
	}
}

func TestSpawnWorkerTool_WorkersArrayAndShorthand(t *testing.T) {
	var got []map[string]any
	tool := newSpawnWorkerTool()
	if tool.Name() != "spawn_worker" {
		t.Fatalf("Name() = %q, want spawn_worker", tool.Name())
	}
	tool.DirectWorkerID = "parent1"
	tool.DirectAddWorkersFn = func(req SwarmAddRequest) (SwarmControlActionResult, error) {
		got = req.Workers
		return SwarmControlActionResult{Success: true, Added: []string{"w1", "w2"}, Targets: []int{3, 4}}, nil
	}
	params := tool.Parameters()
	if _, ok := params.Properties["workers"]; !ok {
		t.Fatalf("missing workers param")
	}
	if _, ok := params.Properties["initial_task"]; !ok {
		t.Fatalf("missing initial_task shorthand param")
	}

	res, err := tool.Execute(map[string]any{
		"workers": []any{
			map[string]any{"id": "w1", "profile": "implementer", "initial_task": "do w1", "resources": []any{"a.go"}, "depends_on": []any{}, "verification_command": "go test ./...", "effort": "high"},
			map[string]any{"id": "w2", "initial_task": "do w2"},
		},
	})
	if err != nil || !res.Success {
		t.Fatalf("workers array: res=%+v err=%v", res, err)
	}
	if len(got) != 2 || got[0]["initial_task"] != "do w1" || got[1]["id"] != "w2" {
		t.Fatalf("workers forwarded = %+v", got)
	}
	if ids, _ := res.Data["added_ids"].([]string); len(ids) != 2 || ids[0] != "w1" {
		t.Fatalf("added_ids = %+v", res.Data["added_ids"])
	}
	if idx, _ := res.Data["added_indices"].([]int); len(idx) != 2 || idx[1] != 4 {
		t.Fatalf("added_indices = %+v", res.Data["added_indices"])
	}
	if res.Data["worker_count"] != 2 {
		t.Fatalf("worker_count = %+v, want 2", res.Data["worker_count"])
	}

	got = nil
	res, err = tool.Execute(map[string]any{
		"id": "solo", "profile": "tester", "initial_task": "test solo",
		"resources": []any{"b.go"}, "effort": "low",
	})
	if err != nil || !res.Success {
		t.Fatalf("shorthand: res=%+v err=%v", res, err)
	}
	if len(got) != 1 || got[0]["id"] != "solo" || got[0]["profile"] != "tester" || got[0]["initial_task"] != "test solo" {
		t.Fatalf("shorthand forwarded = %+v", got)
	}
}

func TestSpawnWorkerTool_ValidationAndDisabled(t *testing.T) {
	called := false
	tool := newSpawnWorkerTool()
	tool.DirectAddWorkersFn = func(req SwarmAddRequest) (SwarmControlActionResult, error) {
		called = true
		return SwarmControlActionResult{Success: true}, nil
	}
	cases := []struct {
		name   string
		params map[string]any
		want   string
	}{
		{name: "empty params", params: map[string]any{}, want: "non-empty"},
		{name: "empty workers", params: map[string]any{"workers": []any{}}, want: "non-empty"},
		{name: "missing initial_task in array", params: map[string]any{"workers": []any{map[string]any{"id": "w1"}}}, want: "initial_task"},
		{name: "blank initial_task", params: map[string]any{"workers": []any{map[string]any{"initial_task": "  "}}}, want: "initial_task"},
		{name: "shorthand without task", params: map[string]any{"profile": "tester"}, want: "initial_task"},
		{name: "non-object worker", params: map[string]any{"workers": []any{"nope"}}, want: "must be an object"},
	}
	for _, tc := range cases {
		res, err := tool.Execute(tc.params)
		if err != nil || res.Success || !strings.Contains(res.Error, tc.want) {
			t.Fatalf("%s: res=%+v err=%v, want error containing %q", tc.name, res, err, tc.want)
		}
	}
	if called {
		t.Fatalf("DirectAddWorkersFn called on invalid input")
	}

	disabled := newSpawnWorkerTool()
	res, err := disabled.Execute(map[string]any{"initial_task": "do it"})
	if err != nil || res.Success || !strings.Contains(res.Error, "disabled") {
		t.Fatalf("nil DirectAddWorkersFn: res=%+v err=%v", res, err)
	}

	failing := newSpawnWorkerTool()
	failing.DirectAddWorkersFn = func(req SwarmAddRequest) (SwarmControlActionResult, error) {
		return SwarmControlActionResult{}, errors.New("boom")
	}
	res, err = failing.Execute(map[string]any{"initial_task": "do it"})
	if err != nil || res.Success || !strings.Contains(res.Error, "boom") {
		t.Fatalf("fn error: res=%+v err=%v", res, err)
	}
}
