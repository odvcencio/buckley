package scratch_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"m31labs.dev/buckley/pkg/scratch"
)

// TestMain makes the suite deterministic regardless of ambient env: tests
// that exercise the disabled-by-env paths set the variables explicitly via
// t.Setenv, while other tests assume scratch is enabled.
func TestMain(m *testing.M) {
	os.Unsetenv("BUCKLEY_SCRATCH_DISABLED")
	os.Unsetenv("BUCKLEY_SCRATCH")
	os.Exit(m.Run())
}

func openTest(t *testing.T) scratch.Store {
	t.Helper()
	// Ensure env does not disable.
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	s, err := scratch.Open(t.TempDir(), scratch.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if s.Backend() != "corkscrewdb" {
		t.Fatalf("Backend = %q, want corkscrewdb", s.Backend())
	}
	return s
}

func TestStore_PutQueryHistoryDelete(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	in := scratch.Entry{
		SwarmID: "swarm-1", WorkerID: "worker-1", Kind: "note", Symbol: "Foo", File: "a.go",
		Text:     "hello corkscrew world uniquealpha",
		Metadata: map[string]string{"extra": "x"},
	}
	out, err := s.Put(ctx, in)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if out.ID == "" {
		t.Fatal("Put returned empty ID")
	}
	if out.Metadata["swarm_id"] != "swarm-1" || out.Metadata["extra"] != "x" {
		t.Fatalf("metadata not propagated: %v", out.Metadata)
	}
	// Ensure caller map not mutated with swarm_id injected? clone should protect.
	if _, ok := in.Metadata["swarm_id"]; ok {
		t.Fatal("Put mutated caller metadata")
	}

	// Hybrid query
	hits, err := s.Query(ctx, scratch.QueryOptions{Query: "corkscrew uniquealpha", Limit: 10})
	if err != nil {
		t.Fatalf("Query hybrid: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("hybrid query returned no hits")
	}
	found := false
	for _, h := range hits {
		if h.Entry.ID == out.ID {
			found = true
			if h.Entry.SwarmID != "swarm-1" || h.Entry.Kind != "note" || h.Entry.Symbol != "Foo" || h.Entry.File != "a.go" {
				t.Fatalf("hit fields not mapped: %+v", h.Entry)
			}
		}
	}
	if !found {
		t.Fatalf("hybrid hits missing %s: %+v", out.ID, hits)
	}

	// LexicalOnly + metadata filter
	hits, err = s.Query(ctx, scratch.QueryOptions{Query: "corkscrew", LexicalOnly: true, SwarmID: "swarm-1", Kind: "note"})
	if err != nil {
		t.Fatalf("Query lexical: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("lexical filtered query returned no hits")
	}
	// Mismatched filter should return none (or at least not this entry)
	hits, err = s.Query(ctx, scratch.QueryOptions{Query: "corkscrew", LexicalOnly: true, SwarmID: "nope"})
	if err != nil {
		t.Fatalf("Query mismatched: %v", err)
	}
	for _, h := range hits {
		if h.Entry.ID == out.ID {
			t.Fatal("mismatched swarm filter returned entry")
		}
	}

	// History
	hist, err := s.History(ctx, out.ID)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(hist) == 0 {
		t.Fatal("History empty")
	}
	if !strings.Contains(hist[len(hist)-1].Text, "uniquealpha") {
		t.Fatalf("history text = %q", hist[len(hist)-1].Text)
	}

	// Delete then history should be empty (tombstones skipped)
	if err := s.Delete(ctx, out.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	hist, err = s.History(ctx, out.ID)
	if err != nil {
		t.Fatalf("History after delete: %v", err)
	}
	if len(hist) != 0 {
		t.Fatalf("History after delete = %d, want 0", len(hist))
	}
}

func TestStore_ConcurrentPutQuery(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			_, err := s.Put(ctx, scratch.Entry{SwarmID: "s1", Text: fmt.Sprintf("concurrent token%d hello", i)})
			if err != nil {
				t.Errorf("Put %d: %v", i, err)
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			_, err := s.Query(ctx, scratch.QueryOptions{Query: "concurrent hello", SwarmID: "s1"})
			if err != nil {
				t.Errorf("Query %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
}

func TestDisabledStore(t *testing.T) {
	s := scratch.NewDisabledStore()
	if s.Backend() != "disabled" {
		t.Fatalf("Backend = %q", s.Backend())
	}
	ctx := context.Background()
	out, err := s.Put(ctx, scratch.Entry{ID: "x", Text: "hi"})
	if err != nil || out.ID != "x" {
		t.Fatalf("Put disabled: %+v %v", out, err)
	}
	if hits, err := s.Query(ctx, scratch.QueryOptions{Query: "hi"}); err != nil || len(hits) != 0 {
		t.Fatalf("Query disabled: %v %v", hits, err)
	}
	if hist, err := s.History(ctx, "x"); err != nil || len(hist) != 0 {
		t.Fatalf("History disabled: %v %v", hist, err)
	}
	if err := s.Delete(ctx, "x"); err != nil {
		t.Fatalf("Delete disabled: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close disabled: %v", err)
	}
}

func TestIsDisabledByEnvAndOpenOptOut(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"disabled 1", map[string]string{"BUCKLEY_SCRATCH_DISABLED": "1"}, true},
		{"disabled TRUE", map[string]string{"BUCKLEY_SCRATCH_DISABLED": " TRUE "}, true},
		{"disabled yes", map[string]string{"BUCKLEY_SCRATCH_DISABLED": "yes"}, true},
		{"disabled on", map[string]string{"BUCKLEY_SCRATCH_DISABLED": "on"}, true},
		{"scratch 0", map[string]string{"BUCKLEY_SCRATCH": "0"}, true},
		{"scratch false", map[string]string{"BUCKLEY_SCRATCH": "false"}, true},
		{"scratch off", map[string]string{"BUCKLEY_SCRATCH": " Off "}, true},
		{"enabled", map[string]string{"BUCKLEY_SCRATCH_DISABLED": "", "BUCKLEY_SCRATCH": "1"}, false},
		{"empty", map[string]string{"BUCKLEY_SCRATCH_DISABLED": "", "BUCKLEY_SCRATCH": ""}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BUCKLEY_SCRATCH_DISABLED", tc.env["BUCKLEY_SCRATCH_DISABLED"])
			t.Setenv("BUCKLEY_SCRATCH", tc.env["BUCKLEY_SCRATCH"])
			if got := scratch.IsDisabledByEnv(); got != tc.want {
				t.Fatalf("IsDisabledByEnv = %v, want %v", got, tc.want)
			}
			if tc.want {
				s, err := scratch.Open(t.TempDir(), scratch.Options{})
				if err != nil {
					t.Fatalf("Open disabled: %v", err)
				}
				if s.Backend() != "disabled" {
					t.Fatalf("Open disabled Backend = %q", s.Backend())
				}
				_ = s.Close()
			}
		})
	}
	// Options.Disabled
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	s, err := scratch.Open(t.TempDir(), scratch.Options{Disabled: true})
	if err != nil || s.Backend() != "disabled" {
		t.Fatalf("Options.Disabled: %v %v", s, err)
	}
}

func putQueryRoundTrip(t *testing.T, s scratch.Store) {
	t.Helper()
	ctx := context.Background()
	out, err := s.Put(ctx, scratch.Entry{
		SwarmID: "swarm-embedder",
		Text:    "hello corkscrew embedded embedder uniquebeta",
	})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	hits, err := s.Query(ctx, scratch.QueryOptions{Query: "corkscrew embedded uniquebeta", Limit: 10})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	found := false
	for _, h := range hits {
		if h.Entry.ID == out.ID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("query hits missing %s: %+v", out.ID, hits)
	}
}

func TestOpen_DefaultEmbeddedOmni(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	s, err := scratch.Open(t.TempDir(), scratch.Options{})
	if err != nil {
		t.Fatalf("Open default: %v", err)
	}
	defer func() { _ = s.Close() }()
	if s.Backend() != "corkscrewdb" {
		t.Fatalf("Backend = %q, want corkscrewdb", s.Backend())
	}
	putQueryRoundTrip(t, s)
}

func TestOpen_AutoEmbedderFallsBackToEmbedded(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	modelsDir := t.TempDir()
	s, err := scratch.Open(t.TempDir(), scratch.Options{Embedder: "auto", ModelsDir: modelsDir})
	if err != nil {
		t.Fatalf("Open auto with empty models dir: %v", err)
	}
	defer func() { _ = s.Close() }()
	if s.Backend() != "corkscrewdb" {
		t.Fatalf("Backend = %q, want corkscrewdb", s.Backend())
	}
	putQueryRoundTrip(t, s)
}

func TestOpen_DefaultEmbedderWithDimSuffix(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	s, err := scratch.Open(t.TempDir(), scratch.Options{Embedder: "default@256"})
	if err != nil {
		t.Fatalf("Open default@256: %v", err)
	}
	defer func() { _ = s.Close() }()
	if s.Backend() != "corkscrewdb" {
		t.Fatalf("Backend = %q, want corkscrewdb", s.Backend())
	}
	putQueryRoundTrip(t, s)
}

func TestOpen_InvalidCatalogAlias(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	s, err := scratch.Open(t.TempDir(), scratch.Options{
		Embedder:  "no-such-catalog-alias-buckley-test",
		ModelsDir: t.TempDir(),
	})
	if err == nil {
		if s != nil {
			_ = s.Close()
		}
		t.Fatal("Open invalid catalog alias: want error, got nil")
	}
	if s != nil {
		t.Fatalf("Open invalid catalog alias store = %v, want nil", s)
	}
	if !strings.Contains(err.Error(), "no-such-catalog-alias-buckley-test") {
		t.Fatalf("Open invalid catalog alias error = %q, want alias mentioned", err)
	}
}

func TestParseEmbedderSpec(t *testing.T) {
	tests := []struct {
		name        string
		spec        string
		explicitDim int
		wantName    string
		wantDim     int
		wantErr     bool
	}{
		{name: "empty", spec: "", wantName: "", wantDim: 0},
		{name: "trimmed", spec: "  auto  ", wantName: "auto", wantDim: 0},
		{name: "catalog with dim suffix", spec: "eos-embed-omni-pro-12l-q8@256", wantName: "eos-embed-omni-pro-12l-q8", wantDim: 256},
		{name: "default with dim suffix", spec: "default@256", wantName: "default", wantDim: 256},
		{name: "explicit dim without suffix", spec: "default", explicitDim: 128, wantName: "default", wantDim: 128},
		{name: "explicit dim overrides suffix", spec: "default@256", explicitDim: 512, wantName: "default", wantDim: 512},
		{name: "non-int suffix", spec: "default@abc", wantErr: true},
		{name: "zero suffix", spec: "default@0", wantErr: true},
		{name: "negative suffix", spec: "default@-1", wantErr: true},
		{name: "empty suffix", spec: "default@", wantErr: true},
		{name: "negative explicit dim", spec: "default", explicitDim: -1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, dim, err := scratch.ParseEmbedderSpec(tt.spec, tt.explicitDim)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseEmbedderSpec(%q, %d) = %q, %d, nil; want error", tt.spec, tt.explicitDim, name, dim)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseEmbedderSpec(%q, %d): %v", tt.spec, tt.explicitDim, err)
			}
			if name != tt.wantName || dim != tt.wantDim {
				t.Fatalf("ParseEmbedderSpec(%q, %d) = %q, %d; want %q, %d", tt.spec, tt.explicitDim, name, dim, tt.wantName, tt.wantDim)
			}
		})
	}
}

func TestCorkscrewStoreDoubleCloseAndPostCloseOps(t *testing.T) {
	// openTest registers a cleanup Close; Close must stay safe to repeat.
	s := openTest(t)
	ctx := context.Background()
	if _, err := s.Put(ctx, scratch.Entry{SwarmID: "s1", Text: "before close token"}); err != nil {
		t.Fatalf("Put before Close: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Close(); err != nil {
				t.Errorf("concurrent Close: %v", err)
			}
		}()
	}
	wg.Wait()
	if err := s.Close(); err != nil {
		t.Fatalf("repeated Close: %v", err)
	}
	if _, err := s.Put(ctx, scratch.Entry{Text: "after close"}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Put after Close err = %v, want closed error", err)
	}
	if _, err := s.Query(ctx, scratch.QueryOptions{Query: "before close"}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Query after Close err = %v, want closed error", err)
	}
	if _, err := s.History(ctx, "any"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("History after Close err = %v, want closed error", err)
	}
	if err := s.Delete(ctx, "any"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Delete after Close err = %v, want closed error", err)
	}
	if srv, err := scratch.StartGRPCServer(s); err == nil || srv != nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("StartGRPCServer on closed store = (%v, %v), want nil server and closed error", srv, err)
	}
}

func TestStartGRPCServerRejectsRemoteStore(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	serverStore, err := scratch.Open(t.TempDir(), scratch.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = serverStore.Close() }()
	srv, err := scratch.StartGRPCServer(serverStore)
	if err != nil {
		t.Fatalf("StartGRPCServer: %v", err)
	}
	defer func() { _ = srv.Close() }()
	remote, err := scratch.OpenRemote(srv.Addr(), scratch.Options{})
	if err != nil {
		t.Fatalf("OpenRemote: %v", err)
	}
	defer func() { _ = remote.Close() }()
	if got := remote.Backend(); got != "corkscrewdb-grpc" {
		t.Fatalf("Backend() = %q, want corkscrewdb-grpc", got)
	}
	rejected, err := scratch.StartGRPCServer(remote)
	if err == nil {
		if rejected != nil {
			_ = rejected.Close()
		}
		t.Fatal("StartGRPCServer on remote store: want error, got nil")
	}
	if rejected != nil {
		t.Fatalf("StartGRPCServer on remote store server = %v, want nil", rejected)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "remote") {
		t.Fatalf("StartGRPCServer on remote store err = %q, want remote mentioned", err)
	}
	if srv2, err := scratch.StartGRPCServer(scratch.NewDisabledStore()); err == nil || srv2 != nil {
		t.Fatalf("StartGRPCServer on disabled store = (%v, %v), want nil server and error", srv2, err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("GRPCServer Close: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("repeated GRPCServer Close: %v", err)
	}
}
