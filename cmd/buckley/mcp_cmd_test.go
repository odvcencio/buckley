package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/runledger"
)

func TestMCPCommand_HelpAndUsage(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantExit   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "no args prints usage",
			args:       nil,
			wantExit:   0,
			wantStdout: "Usage: buckley mcp <subcommand>",
		},
		{
			name:       "help subcommand",
			args:       []string{"help"},
			wantExit:   0,
			wantStdout: "serve",
		},
		{
			name:       "dash h flag",
			args:       []string{"-h"},
			wantExit:   0,
			wantStdout: "Usage: buckley mcp",
		},
		{
			name:       "serve help flag",
			args:       []string{"serve", "--help"},
			wantExit:   0,
			wantStdout: "--decisions-log",
		},
		{
			name:       "unknown subcommand",
			args:       []string{"bogus"},
			wantExit:   2,
			wantStderr: `unknown mcp subcommand "bogus"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := runMCPCommandWithIO(context.Background(), tc.args, &stdout, &stderr, nil)
			if got != tc.wantExit {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", got, tc.wantExit, stdout.String(), stderr.String())
			}
			if tc.wantStdout != "" && !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Errorf("stdout %q missing %q", stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr %q missing %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

func TestMCPServeFlags_ParsingAndValidation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv(envBuckleyDBPath, filepath.Join(tmp, "env.db"))
	t.Setenv("HOME", tmp)

	cases := []struct {
		name      string
		args      []string
		wantErr   string
		wantStdio bool
		wantHTTP  string
		wantDB    string
		wantLog   string
		wantHelp  bool
	}{
		{
			name:      "defaults to stdio with resolved paths",
			args:      nil,
			wantStdio: true,
			wantDB:    filepath.Join(tmp, "env.db"),
			wantLog:   filepath.Join(tmp, ".buckley", "decisions.jsonl"),
		},
		{
			name:      "explicit http disables stdio",
			args:      []string{"--http", "127.0.0.1:8787"},
			wantStdio: false,
			wantHTTP:  "127.0.0.1:8787",
			wantDB:    filepath.Join(tmp, "env.db"),
			wantLog:   filepath.Join(tmp, ".buckley", "decisions.jsonl"),
		},
		{
			name:      "explicit db and decisions log",
			args:      []string{"--http", "127.0.0.1:0", "--db", filepath.Join(tmp, "custom.db"), "--decisions-log", filepath.Join(tmp, "cal.jsonl")},
			wantStdio: false,
			wantHTTP:  "127.0.0.1:0",
			wantDB:    filepath.Join(tmp, "custom.db"),
			wantLog:   filepath.Join(tmp, "cal.jsonl"),
		},
		{
			name:    "rejects both stdio and http",
			args:    []string{"--stdio", "--http", "127.0.0.1:8787"},
			wantErr: "cannot specify both --stdio and --http",
		},
		{
			name:    "rejects stdio=false without http",
			args:    []string{"--stdio=false"},
			wantErr: "either --stdio or --http",
		},
		{
			name:    "rejects positional args",
			args:    []string{"extra"},
			wantErr: "unexpected arguments",
		},
		{
			name:    "rejects unknown flag",
			args:    []string{"--nope"},
			wantErr: "flag provided but not defined",
		},
		{
			name:     "help flag returns showHelp",
			args:     []string{"--help"},
			wantHelp: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			opts, err := parseMCPServeFlags(tc.args, &stderr)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if opts.showHelp != tc.wantHelp {
				t.Fatalf("showHelp = %v, want %v", opts.showHelp, tc.wantHelp)
			}
			if tc.wantHelp {
				return
			}
			if opts.stdio != tc.wantStdio || opts.httpAddr != tc.wantHTTP || opts.dbPath != tc.wantDB || opts.decisionsLogPath != tc.wantLog {
				t.Fatalf("got opts %+v, want stdio=%v http=%q db=%q log=%q", opts, tc.wantStdio, tc.wantHTTP, tc.wantDB, tc.wantLog)
			}
		})
	}
}

func TestMCPCommand_HTTPServerLifecycleAndSQLiteStores(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "buckley.db")
	decisionsPath := filepath.Join(tmp, "decisions.jsonl")

	// Seed real evidence and runledger tables in the shared SQLite DB.
	evStore, err := evidence.New(dbPath)
	if err != nil {
		t.Fatalf("evidence.New: %v", err)
	}
	inlineEv, err := evStore.Put(context.Background(), evidence.Object{
		Kind:       evidence.KindTestOutput,
		MediaType:  "text/plain",
		InlineBody: []byte("go test PASS\nAuthorization: Bearer top-secret-token-123\n"),
	})
	if err != nil {
		t.Fatalf("evidence Put inline: %v", err)
	}
	blobPayload := append([]byte("blob-start\napi_key=secret-blob-key\n"), bytes.Repeat([]byte("x"), evidence.InlineThreshold+512)...)
	blobEv, err := evStore.Put(context.Background(), evidence.Object{
		Kind:       evidence.KindCommandOutput,
		MediaType:  "text/plain",
		InlineBody: blobPayload,
	})
	if err != nil {
		t.Fatalf("evidence Put blob: %v", err)
	}
	_ = evStore.Close()

	rlStore, err := runledger.New(dbPath)
	if err != nil {
		t.Fatalf("runledger.New: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	_, err = rlStore.StartRun(context.Background(), runledger.AgentRun{
		RunID:      "run-mcp-1",
		SessionID:  "sess-mcp-1",
		AgentID:    "buckbot",
		ModelID:    "claude-sonnet-4",
		ProviderID: "anthropic",
		Status:     "running",
		StartedAt:  now,
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	if _, err := rlStore.Append(context.Background(), runledger.Event{
		RunID:       "run-mcp-1",
		Type:        runledger.EventReviewCompleted,
		Timestamp:   now.Add(time.Second),
		EvidenceIDs: []string{inlineEv.ID},
	}); err != nil {
		t.Fatalf("Append event: %v", err)
	}
	if _, _, err := rlStore.BeginStep(context.Background(), runledger.ExecutionStep{
		RunID:          "run-mcp-1",
		StepID:         "step-1",
		Kind:           "review",
		IdempotencyKey: "idem-1",
		Attempt:        1,
		StartedAt:      now,
	}); err != nil {
		t.Fatalf("BeginStep: %v", err)
	}
	if err := rlStore.CompleteStep(context.Background(), "run-mcp-1", "step-1", blobEv.ID, blobEv.ContentSHA256, now.Add(2*time.Second)); err != nil {
		t.Fatalf("CompleteStep: %v", err)
	}
	if err := rlStore.EndRun(context.Background(), "run-mcp-1", "completed", now.Add(3*time.Second), nil); err != nil {
		t.Fatalf("EndRun: %v", err)
	}
	_ = rlStore.Close()

	// Seed review_records and review_findings tables matching pkg/reviewstate schema.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	_, err = rawDB.Exec(`
		CREATE TABLE review_records (
			id TEXT PRIMARY KEY,
			repository TEXT NOT NULL,
			forge TEXT,
			pr_number INTEGER,
			base_sha TEXT,
			head_sha TEXT,
			previous_head_sha TEXT,
			incremental INTEGER DEFAULT 0,
			depth TEXT,
			model TEXT,
			verdict TEXT NOT NULL,
			confidence_score REAL DEFAULT 0,
			summary TEXT,
			verification_status TEXT,
			evidence_digest TEXT,
			tokens_used INTEGER DEFAULT 0,
			cost_usd REAL DEFAULT 0,
			duration_ms INTEGER DEFAULT 0,
			created_at TEXT
		);
		CREATE TABLE review_findings (
			id TEXT PRIMARY KEY,
			review_id TEXT NOT NULL,
			repository TEXT,
			pr_number INTEGER,
			fingerprint TEXT,
			path TEXT,
			line INTEGER,
			severity TEXT,
			category TEXT,
			title TEXT,
			body TEXT,
			status TEXT,
			resolved_in_sha TEXT,
			created_at TEXT,
			updated_at TEXT
		);
		INSERT INTO review_records (
			id, repository, forge, pr_number, head_sha, verdict, confidence_score,
			summary, verification_status, evidence_digest, tokens_used, cost_usd, duration_ms, created_at
		) VALUES (
			'rev-sqlite-1', 'm31labs/buckley', 'github', 101, 'sha111', 'CHANGES_REQUESTED', 0.88,
			'Missing read-only guard', 'passed', '` + inlineEv.ID + `', 9000, 0.03, 4500, '2026-12-01T12:00:00Z'
		);
		INSERT INTO review_findings (
			id, review_id, repository, pr_number, fingerprint, path, line,
			severity, category, title, body, status, created_at, updated_at
		) VALUES (
			'find-sqlite-1', 'rev-sqlite-1', 'm31labs/buckley', 101, 'fp1', 'pkg/mcp/server.go', 50,
			'high', 'security', 'Check HTTP method', 'Reject PUT/DELETE', 'open', '2026-12-01T12:00:00Z', '2026-12-01T12:00:00Z'
		);
	`)
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed review tables: %v", err)
	}
	_ = rawDB.Close()

	if err := os.WriteFile(decisionsPath, []byte(`{"at":"2026-12-01T12:00:00Z","gate":"review_depth","score":"trivial","reasoning_before":"high","reasoning_after":"medium","cost":0.001}`+"\n"), 0o600); err != nil {
		t.Fatalf("write decisions.jsonl: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan string, 1)
	doneCh := make(chan int, 1)
	var stdout, stderr bytes.Buffer

	go func() {
		code := runMCPCommandWithIO(
			ctx,
			[]string{"serve", "--http", "127.0.0.1:0", "--db", dbPath, "--decisions-log", decisionsPath},
			&stdout,
			&stderr,
			func(addr string) { readyCh <- addr },
		)
		doneCh <- code
	}()

	var addr string
	select {
	case addr = <-readyCh:
	case code := <-doneCh:
		t.Fatalf("server exited early with code %d (stderr=%s)", code, stderr.String())
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for MCP HTTP server startup")
	}

	// Verify /healthz endpoint.
	healthResp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = healthResp.Body.Close()
	if healthResp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200", healthResp.StatusCode)
	}

	// Connect real MCP SDK client over Streamable HTTP.
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "cmd-test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{
		Endpoint:             "http://" + addr + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect MCP HTTP client: %v", err)
	}

	callJSON := func(tool string, args map[string]any) map[string]any {
		t.Helper()
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("CallTool %s: %v", tool, err)
		}
		if res.IsError {
			t.Fatalf("CallTool %s returned tool error: %+v", tool, res.Content)
		}
		txt := res.Content[0].(*sdkmcp.TextContent).Text
		var parsed map[string]any
		if err := json.Unmarshal([]byte(txt), &parsed); err != nil {
			t.Fatalf("unmarshal %s output: %v", tool, err)
		}
		return parsed
	}

	reviewsOut := callJSON("list_reviews", map[string]any{"repository": "m31labs/buckley"})
	if reviewsOut["count"].(float64) != 1 {
		t.Fatalf("list_reviews count = %v, want 1", reviewsOut["count"])
	}

	reviewOut := callJSON("get_review", map[string]any{"review_id": "rev-sqlite-1"})
	if reviewOut["found"] != true {
		t.Fatalf("get_review found = %v, want true", reviewOut["found"])
	}

	findingsOut := callJSON("list_findings", map[string]any{"severity": "high", "status": "open"})
	if findingsOut["count"].(float64) != 1 {
		t.Fatalf("list_findings count = %v, want 1", findingsOut["count"])
	}

	auditOut := callJSON("get_run_audit", map[string]any{"run_id": "run-mcp-1"})
	if auditOut["found"] != true {
		t.Fatalf("get_run_audit found = %v, want true", auditOut["found"])
	}
	auditObj := auditOut["audit"].(map[string]any)
	if auditObj["step_count"].(float64) != 1 || auditObj["event_count"].(float64) != 1 {
		t.Fatalf("unexpected run audit counts: %+v", auditObj)
	}

	// Read inline evidence by ID and verify credential redaction.
	evInlineOut := callJSON("read_evidence", map[string]any{"digest": inlineEv.ID})
	if evInlineOut["found"] != true || strings.Contains(evInlineOut["content"].(string), "top-secret-token-123") {
		t.Fatalf("unexpected inline evidence output: %+v", evInlineOut)
	}

	// Read zstd-compressed blob evidence by SHA-256 hex digest and verify decompression + redaction.
	evBlobOut := callJSON("read_evidence", map[string]any{"digest": blobEv.ContentSHA256})
	blobContent := evBlobOut["content"].(string)
	if evBlobOut["found"] != true || !strings.HasPrefix(blobContent, "blob-start") || strings.Contains(blobContent, "secret-blob-key") {
		t.Fatalf("unexpected blob evidence output: found=%v prefix=%q", evBlobOut["found"], blobContent[:min(40, len(blobContent))])
	}

	decisionsOut := callJSON("get_decision_log", map[string]any{"limit": 5})
	statsObj := decisionsOut["stats"].(map[string]any)
	if statsObj["total_entries"].(float64) != 1 || statsObj["downgrade_count"].(float64) != 1 {
		t.Fatalf("unexpected decision log stats: %+v", statsObj)
	}

	_ = session.Close()
	cancel()

	select {
	case code := <-doneCh:
		if code != 0 {
			t.Fatalf("shutdown exit code = %d, want 0 (stderr=%s)", code, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for MCP HTTP server graceful shutdown")
	}
}

func TestMCPCommand_HTTPServerGracefulDegradationWhenStoresMissing(t *testing.T) {
	tmp := t.TempDir()
	missingDB := filepath.Join(tmp, "missing.db")
	missingLog := filepath.Join(tmp, "missing-decisions.jsonl")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan string, 1)
	doneCh := make(chan int, 1)
	var stdout, stderr bytes.Buffer

	go func() {
		doneCh <- runMCPCommandWithIO(
			ctx,
			[]string{"serve", "--http", "127.0.0.1:0", "--db", missingDB, "--decisions-log", missingLog},
			&stdout,
			&stderr,
			func(addr string) { readyCh <- addr },
		)
	}()

	var addr string
	select {
	case addr = <-readyCh:
	case code := <-doneCh:
		t.Fatalf("server exited early with code %d (stderr=%s)", code, stderr.String())
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for server startup")
	}

	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "missing-store-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{
		Endpoint:             "http://" + addr + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect MCP client: %v", err)
	}

	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "list_reviews", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("list_reviews: %v", err)
	}
	var reviewsOut struct {
		Available bool `json:"available"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*sdkmcp.TextContent).Text), &reviewsOut); err != nil {
		t.Fatalf("unmarshal list_reviews: %v", err)
	}
	if reviewsOut.Available {
		t.Fatalf("expected available=false when DB does not exist")
	}

	decRes, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "get_decision_log", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("get_decision_log: %v", err)
	}
	var decOut struct {
		Available bool  `json:"available"`
		Entries   []any `json:"entries"`
	}
	if err := json.Unmarshal([]byte(decRes.Content[0].(*sdkmcp.TextContent).Text), &decOut); err != nil {
		t.Fatalf("unmarshal get_decision_log: %v", err)
	}
	if !decOut.Available || len(decOut.Entries) != 0 {
		t.Fatalf("expected available=true with 0 entries for missing decisions.jsonl, got %+v", decOut)
	}

	_ = session.Close()
	cancel()

	select {
	case code := <-doneCh:
		if code != 0 {
			t.Fatalf("shutdown exit code = %d, want 0 (stderr=%s)", code, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for shutdown")
	}

	// Ensure read-only server did not create the missing DB file.
	if _, err := os.Stat(missingDB); !os.IsNotExist(err) {
		t.Fatalf("expected missing DB file not to be created, stat err = %v", err)
	}
}

func TestMCPManage_RoundTripAndValidation(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	t.Setenv("HOME", home)
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	// Seed an unrelated top-level key and verify it is preserved.
	cfgDir := filepath.Join(home, ".buckley")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("custom_key: keep_me\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	// Invalid command fails validation.
	if code := runMCPCommandWithIO(context.Background(), []string{"add", "bad", "--", "buckley-nonexistent-cmd-xyz"}, &out, &errBuf, nil); code == 0 {
		t.Fatalf("expected validation error for missing command")
	}

	// Add -> list -> list --json -> remove (user scope).
	out.Reset()
	errBuf.Reset()
	if code := runMCPCommandWithIO(context.Background(), []string{"add", "echo", "--env", "FOO=bar", "--timeout", "15s", "--", "/bin/echo", "hi"}, &out, &errBuf, nil); code != 0 {
		t.Fatalf("add failed (code=%d stderr=%s)", code, errBuf.String())
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "custom_key: keep_me") {
		t.Fatalf("expected unrelated key preserved:\n%s", string(raw))
	}

	out.Reset()
	if code := runMCPCommandWithIO(context.Background(), []string{"list"}, &out, &errBuf, nil); code != 0 {
		t.Fatalf("list failed: %s", errBuf.String())
	}
	if !strings.Contains(out.String(), "echo") || !strings.Contains(out.String(), "/bin/echo hi") {
		t.Fatalf("unexpected list output:\n%s", out.String())
	}

	out.Reset()
	if code := runMCPCommandWithIO(context.Background(), []string{"list", "--json"}, &out, &errBuf, nil); code != 0 {
		t.Fatalf("list --json failed: %s", errBuf.String())
	}
	var listed struct {
		Enabled bool `json:"enabled"`
		Servers []struct {
			Name    string            `json:"name"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
			Enabled bool              `json:"enabled"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil {
		t.Fatalf("decode list json: %v\n%s", err, out.String())
	}
	if !listed.Enabled || len(listed.Servers) != 1 || listed.Servers[0].Name != "echo" || listed.Servers[0].Env["FOO"] != "bar" {
		t.Fatalf("unexpected json list: %+v", listed)
	}

	out.Reset()
	if code := runMCPCommandWithIO(context.Background(), []string{"remove", "echo"}, &out, &errBuf, nil); code != 0 {
		t.Fatalf("remove failed: %s", errBuf.String())
	}
	if code := runMCPCommandWithIO(context.Background(), []string{"remove", "echo"}, &out, &errBuf, nil); code == 0 {
		t.Fatalf("expected error removing missing server")
	}

	// Project scope round-trip.
	out.Reset()
	errBuf.Reset()
	if code := runMCPCommandWithIO(context.Background(), []string{"add", "proj", "--project", "--disabled", "--", "missing-tool"}, &out, &errBuf, nil); code != 0 {
		t.Fatalf("project add failed (code=%d stderr=%s)", code, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(work, ".buckley", "config.yaml")); err != nil {
		t.Fatalf("expected project config created: %v", err)
	}
}
