package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"m31labs.dev/buckley/pkg/scratch"
)

func TestRecallCommand_PutGotchaAndJSONQuery(t *testing.T) {
	dir := t.TempDir()

	// Empty repository recall without --put-gotcha must not create .buckley/repo.csdb.
	out, err := captureRecallStdout(t, []string{"--dir", dir, "--json", "overlay lock"})
	if err != nil {
		t.Fatalf("recall empty failed: %v", err)
	}
	var emptyResp map[string]any
	if err := json.Unmarshal([]byte(out), &emptyResp); err != nil {
		t.Fatalf("decode empty json: %v\n%s", err, out)
	}
	if emptyResp["exists"] != false {
		t.Fatalf("expected exists=false, got %v", emptyResp)
	}
	if scratch.RepoMemoryExists(dir) {
		t.Fatal("recall read created .buckley/repo.csdb unexpectedly")
	}

	// Put gotcha and query it back cleanly.
	if _, err := captureRecallStdout(t, []string{
		"--dir", dir,
		"--put-gotcha", "always normalize CRLF before line splicing",
		"--file", "pkg/overlay/decl_ops.go",
		"--symbol", "EditDecl",
	}); err != nil {
		t.Fatalf("recall put-gotcha failed: %v", err)
	}

	out, err = captureRecallStdout(t, []string{"--dir", dir, "--json", "CRLF line splicing"})
	if err != nil {
		t.Fatalf("recall query failed: %v", err)
	}
	var resp struct {
		Count   int           `json:"count"`
		Exists  bool          `json:"exists"`
		Backend string        `json:"backend"`
		Hits    []scratch.Hit `json:"hits"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("decode json: %v\n%s", err, out)
	}
	if !resp.Exists || resp.Count != 1 || len(resp.Hits) != 1 {
		t.Fatalf("unexpected recall response: %+v", resp)
	}
	if resp.Hits[0].Entry.File != "pkg/overlay/decl_ops.go" || resp.Hits[0].Entry.Symbol != "EditDecl" {
		t.Fatalf("unexpected hit metadata: %+v", resp.Hits[0].Entry)
	}
}

func captureRecallStdout(t *testing.T, args []string) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := runRecallCommand(args)
	_ = w.Close()
	os.Stdout = old

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	_ = r.Close()
	return buf.String(), runErr
}
