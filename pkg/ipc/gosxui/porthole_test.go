package gosxui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type portholeTestBackend struct {
	testBackend
	swarmCtrlMsg string
	checkRes     EusociaCheckResultView
	evalRes      ArbiterEvalResultView
}

func (b *portholeTestBackend) ControlSwarm(_ context.Context, _ *http.Request, req SwarmControlRequest) (string, error) {
	if b.swarmCtrlMsg != "" {
		return b.swarmCtrlMsg, nil
	}
	return "Swarm " + req.Action, nil
}

func (b *portholeTestBackend) CheckEusocia(_ context.Context, _ *http.Request, source string) (EusociaCheckResultView, error) {
	res := b.checkRes
	res.Source = source
	return res, nil
}

func (b *portholeTestBackend) EvalArbiter(_ context.Context, _ *http.Request, domain, factsJSON string) (ArbiterEvalResultView, error) {
	res := b.evalRes
	res.Domain = domain
	res.FactsJSON = factsJSON
	return res, nil
}

func (b *portholeTestBackend) IssuePTYToken(_ context.Context, _ *http.Request, sessionID string) (string, error) {
	if sessionID == "" {
		return "", http.ErrMissingFile
	}
	return "pty-tok-" + sessionID, nil
}

func (b *portholeTestBackend) LaunchSwarm(_ context.Context, _ *http.Request, req SwarmLaunchRequest) (string, error) {
	return "Launched " + req.Target, nil
}

func (b *portholeTestBackend) ResolveSwarmFault(_ context.Context, _ *http.Request, req SwarmFaultResolveRequest) (string, error) {
	return "Resolved " + req.WorkerID, nil
}

func (b *portholeTestBackend) SaveArbiterOverride(_ context.Context, _ *http.Request, domain, _ string) (string, error) {
	return "Saved " + domain, nil
}

func TestPortholeViews_PopulatedAndEmpty(t *testing.T) {
	populated := PageData{
		Authenticated: true,
		PrincipalName: "alice",
		Scope:         "member",
		CanWrite:      true,
		CSRFToken:     "tok-123",
		SystemPulse: SystemPulseView{
			Hostname:         "chi-1",
			IsolationBackend: "linux-ns",
			IsolationTier:    1,
			TrustBoundary:    "shared-kernel",
			Landlock:         true,
			LandlockABI:      7,
			ActiveSwarms:     1,
			TotalSwarms:      2,
			TotalWorkers:     2,
			MeanCacheHitRate: 0.894,
			TotalSwarmCostUSD: 0.0415,
			PipelineCount:    4,
			ArbiterDomains:   12,
			ArbiterFired:     3,
			MCPServers:       []MCPServerView{{Name: "eos", Command: "/bin/eos", Enabled: true}},
			Instances: []InstanceView{
				{Name: "chi-1", Kind: "local", Status: "online", Isolation: "linux-ns · Tier 1", Workers: 2, CacheHitRate: 0.894, TotalCostUSD: 0.0415},
				{Name: "gpu-west-2", Kind: "remote", Status: "online", Isolation: "kvm · Tier 2", LatencyMS: 14, Workers: 8, CacheHitRate: 0.91},
			},
		},
		Swarms: []SwarmSummaryView{{SwarmID: "swarm_abc", RepoLabel: "buckley", WorkDir: "/repo", State: "running", Workers: 2, UpdatedAt: "2026-12-21 17:00:00 UTC"}},
		SelectedSwarm: &SwarmDetailView{
			SwarmID: "swarm_abc", WorkDir: "/repo", State: "running", ExecutionMode: "inproc",
			ElasticScaling: true, MinConcurrency: 2, MaxConcurrency: 8, ActiveConcurrencyLimit: 4,
			TotalCostUSD: 0.0415, CacheHitRate: 0.888,
			Workers: []SwarmWorkerView{{ID: "w1", Model: "openai/gpt-6-luna", State: "completed", Promoted: true, ModelRequests: 5, ToolCalls: 9, CacheHitRate: 0.9, CostUSD: 0.012, Answer: "all good"}},
			Faults:  []SwarmFaultView{{WorkerID: "w2", Kind: "scope_fault", Reason: "needs extra file"}},
			Events:  []SwarmEventView{{Timestamp: "2026-12-21 17:00:00 UTC", Type: "worker_done", WorkerID: "w1", Message: "ok"}},
		},
		EusociaPipelines: []EusociaPipelineView{{
			Name: "@package-sweep", Path: "@package-sweep.eus", IsTemplate: true, Valid: true, Description: "sweep template",
			Source: "swarm \"s\" {}",
			Workers: []EusociaWorkerSpecView{
				{ID: "recon", Profile: "recon", Isolation: "none", Resources: []string{"pkg/a"}},
				{ID: "impl", Profile: "implementer", Isolation: "overlay", DependsOn: []string{"recon"}, Resources: []string{"pkg/a/x.go"}},
			},
		}},
		SelectedPipeline: &EusociaPipelineView{
			Name: "@package-sweep", Path: "@package-sweep.eus", IsTemplate: true, Valid: true, Description: "sweep template",
			Source: "swarm \"s\" {}",
			Workers: []EusociaWorkerSpecView{
				{ID: "recon", Profile: "recon", Isolation: "none", Resources: []string{"pkg/a"}},
				{ID: "impl", Profile: "implementer", Isolation: "overlay", DependsOn: []string{"recon"}, Resources: []string{"pkg/a/x.go"}},
			},
		},
		EusociaHistory: []EusociaHistoryRunView{{RunID: "run_1", Pipeline: "sweep", Status: "completed", DurationMS: 4200, RecordedAt: "2026-12-21T17:00:00Z"}},
		AllAgentRuns: []AgentView{{
			ID: "a_parent", ParentSessionID: "sess_1", Agent: "orchestrator", Model: "gpt-6", Status: "running",
			Children: []AgentView{{ID: "a_child", ParentID: "a_parent", ParentSessionID: "sess_1", Agent: "worker", Status: "completed"}},
		}},
		AgentSpecs: []AgentSpecView{{Name: "reviewer", Kind: "profile", Valid: true, Summary: "Code reviewer", Subagents: []string{"lint"}}},
		ArbiterDomains: []ArbiterDomainView{{
			Domain: "approval", Source: "embedded", Purpose: "tool gate", HasRules: true,
			Facts: []ArbiterFactView{{Key: "risk.level", Type: "string"}},
		}},
		ArbiterEvents: []ArbiterEventView{{
			Timestamp: "2026-12-21 17:00:00 UTC", Instance: "remote-kvm", Domain: "approval", Kind: "rule", Rule: "ask_high", Action: "ask", MatchCount: 1, DurationUS: 12,
		}},
		Waterfall: []WaterfallSpanView{
			{Label: "orchestrator", Depth: 0, Status: "running", StartPct: 0, WidthPct: 90, Duration: "running"},
			{Label: "w_impl_01", Depth: 1, Status: "completed", StartPct: 12, WidthPct: 44, Duration: "5 req / 9 tools"},
		},
	}

	h := NewHandler(&portholeTestBackend{testBackend: testBackend{data: populated}})
	for view, wants := range map[string][]string{
		ViewSwarms:  {"mc-swarms", "swarm_abc", "88.8%", "$0.0415", "needs extra file", "Control events (1)", "Pause", "Abort", "worker-grid", "worker-card", "LOCAL · chi-1", "REMOTE · gpu-west-2", "14ms", "data-theme-toggle"},
		ViewEusocia: {"mc-eusocia", "@package-sweep", "Stage 1", "Stage 2", "Check and explain workbench", "run_1"},
		ViewAgents:  {"mc-agents", "Delegation tree", "a_parent", "a_child", "Discovered agent profiles", "reviewer", "segmented-bar", "Swarm KV-cache efficiency", ".eus pipeline stages", "Arbiter .arb ledger", "89.4%"},
		ViewArbiter: {"mc-arbiter", "Fired policy audit stream", "ask_high", "Live policy evaluator", "Domain registry", "risk.level: string", "waterfall-list", "waterfall-bar", "action-pill action-ask", "remote-kvm", "Subagent execution waterfall"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost/?view="+view, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /?view=%s status=%d", view, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("view=%s missing %q", view, want)
			}
		}
		if !strings.Contains(body, "linux-ns · tier 1 · Landlock 7") {
			t.Errorf("view=%s missing system pulse isolation info", view)
		}
	}

	// Empty states render cleanly.
	emptyHandler := NewHandler(&testBackend{data: PageData{Authenticated: true, PrincipalName: "alice", Scope: "viewer"}})
	for view, want := range map[string]string{
		ViewSwarms:  "No swarms discovered yet",
		ViewEusocia: "No .eus files or templates available",
		ViewAgents:  "No agent or subagent runs recorded",
		ViewArbiter: "No Arbiter evaluations recorded yet",
	} {
		rec := httptest.NewRecorder()
		emptyHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost/?view="+view, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("empty view=%s missing %q (status=%d)", view, want, rec.Code)
		}
	}
}

func TestPortholeViews_EscapesUntrustedHTML(t *testing.T) {
	xss := `<script>alert("xss")</script>`
	data := PageData{
		Authenticated: true,
		PrincipalName: "alice",
		Scope:         "member",
		Swarms:        []SwarmSummaryView{{SwarmID: xss, State: "failed"}},
		SelectedSwarm: &SwarmDetailView{
			SwarmID: xss, State: "failed",
			Workers: []SwarmWorkerView{{ID: xss, Answer: xss, State: "failed"}},
		},
		EusociaCheck:  &EusociaCheckResultView{Source: xss, Error: xss},
		ArbiterEvents: []ArbiterEventView{{Instance: xss, Domain: "approval", Rule: xss, Action: xss}},
		Waterfall:     []WaterfallSpanView{{Label: xss, Status: "running", WidthPct: 50, Duration: xss}},
	}
	h := NewHandler(&testBackend{data: data})
	for _, view := range []string{ViewSwarms, ViewEusocia, ViewArbiter} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost/?view="+view, nil))
		body := rec.Body.String()
		if strings.Contains(body, xss) {
			t.Errorf("view=%s leaked unescaped HTML", view)
		}
		if !strings.Contains(body, "&lt;script&gt;alert") {
			t.Errorf("view=%s missing escaped text", view)
		}
	}
}

func TestPortholeDualThemeCSSAndToggle(t *testing.T) {
	h := NewHandler(&testBackend{data: PageData{Authenticated: true, PrincipalName: "alice", Scope: "member"}})
	cssRec := httptest.NewRecorder()
	h.ServeHTTP(cssRec, httptest.NewRequest(http.MethodGet, "http://localhost/assets/mission-control.css", nil))
	if cssRec.Code != http.StatusOK {
		t.Fatalf("css status=%d", cssRec.Code)
	}
	css := cssRec.Body.String()
	for _, want := range []string{
		`data-theme="light"`,
		`data-theme="dark"`,
		"#f4f3ef",
		"#e85325",
		"#0d0f12",
		"#f5a623",
		".fleet-strip",
		".segmented-bar",
		".worker-grid",
		".waterfall-list",
		".action-pill",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("dual-theme CSS missing %q", want)
		}
	}
	jsRec := httptest.NewRecorder()
	h.ServeHTTP(jsRec, httptest.NewRequest(http.MethodGet, "http://localhost/assets/mission-control.js", nil))
	if jsRec.Code != http.StatusOK || !strings.Contains(jsRec.Body.String(), "buckley-mc-theme") {
		t.Fatalf("js missing theme persistence (status=%d)", jsRec.Code)
	}
}

func TestPortholeControlCenter_NewChatTerminalAndActions(t *testing.T) {
	b := &portholeTestBackend{
		testBackend: testBackend{
			data: PageData{
				Authenticated: true,
				PrincipalName: "alice",
				Scope:         "operator",
				CanWrite:      true,
				CanOperate:    true,
				CSRFToken:     "csrf-ok",
				ProjectRoot:   "/repo",
				Workspaces:    []WorkspaceView{{Path: "/repo", Label: "repo"}},
				Sessions:      []SessionView{{ID: "s_1", Project: "/repo", Status: "active"}},
				ArbiterDomains: []ArbiterDomainView{{
					Domain:         "approval",
					Source:         "override",
					EmbeddedSource: "rule A { when { true } then Ok {} }",
					OverrideSource: "rule A { when { false } then Ok {} }",
					OverrideDiff:   "- rule A { when { true } then Ok {} }\n+ rule A { when { false } then Ok {} }",
				}},
				SystemPulse: SystemPulseView{
					Hostname: "chi-1",
					Instances: []InstanceView{
						{Name: "chi-1", Kind: "local", Status: "online"},
						{Name: "gpu-2", Kind: "remote", Status: "online", LatencyMS: 12},
					},
				},
			},
		},
	}
	h := NewHandler(b)

	// New conversation view + sidebar CTA.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost/?view=new", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /?view=new status=%d", rec.Code)
	}
	newBody := rec.Body.String()
	for _, want := range []string{"mc-new-conversation", "Start a new conversation", "+ Start a new conversation", "mc-workspace-list"} {
		if !strings.Contains(newBody, want) {
			t.Errorf("view=new missing %q", want)
		}
	}

	// Terminal view.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost/?view=terminal", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /?view=terminal status=%d", rec.Code)
	}
	termBody := rec.Body.String()
	for _, want := range []string{"mc-terminal", "Buckley TUI (attach)", "data-term-viewport", ptyTokenActionPath} {
		if !strings.Contains(termBody, want) {
			t.Errorf("view=terminal missing %q", want)
		}
	}

	// Read-only notices on ViewNew and ViewTerminal.
	roHandler := NewHandler(&testBackend{data: PageData{Authenticated: true, PrincipalName: "viewer", Scope: "viewer"}})
	for _, v := range []string{ViewNew, ViewTerminal} {
		r := httptest.NewRecorder()
		roHandler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "http://localhost/?view="+v, nil))
		if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "Read-only mode") {
			t.Errorf("read-only view=%s missing notice (status=%d)", v, r.Code)
		}
	}

	// Arbiter override diff & clickable Fleet Strip.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost/?view=arbiter&domain=approval", nil))
	arbBody := rec.Body.String()
	for _, want := range []string{"Policy source &amp; override diff", "Validate &amp; save override", "host=gpu-2"} {
		if !strings.Contains(arbBody, want) {
			t.Errorf("view=arbiter missing %q", want)
		}
	}

	// CSRF enforcement on all new mutation endpoints.
	for _, path := range []string{ptyTokenActionPath, swarmLaunchActionPath, swarmFaultResolveActionPath, arbiterOverrideActionPath} {
		req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, strings.NewReader("a=b"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		if r.Code != http.StatusForbidden {
			t.Errorf("POST %s without CSRF = %d, want 403", path, r.Code)
		}
	}

	// Valid PTY token mint returns JSON token with no-store.
	form := url.Values{"_csrf": {"csrf-ok"}, "session_id": {"s_1"}}
	req := httptest.NewRequest(http.MethodPost, "http://localhost"+ptyTokenActionPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r := httptest.NewRecorder()
	h.ServeHTTP(r, req)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"pty-tok-s_1"`) {
		t.Fatalf("POST pty-token = %d body=%q", r.Code, r.Body.String())
	}

	// Valid swarm-launch, swarm-fault-resolve, arbiter-override redirect with notice.
	for _, tc := range []struct {
		path string
		vals url.Values
		want string
	}{
		{swarmLaunchActionPath, url.Values{"_csrf": {"csrf-ok"}, "target": {"@package-sweep"}}, "view=swarms"},
		{swarmFaultResolveActionPath, url.Values{"_csrf": {"csrf-ok"}, "swarm_id": {"sw_1"}, "worker_id": {"w1"}, "resources": {"pkg/a.go"}}, "swarm=sw_1"},
		{arbiterOverrideActionPath, url.Values{"_csrf": {"csrf-ok"}, "domain": {"approval"}, "source": {"rule X { when { true } then Ok {} }"}}, "domain=approval"},
	} {
		post := httptest.NewRequest(http.MethodPost, "http://localhost"+tc.path, strings.NewReader(tc.vals.Encode()))
		post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, post)
		if rr.Code != http.StatusSeeOther || !strings.Contains(rr.Header().Get("Location"), tc.want) {
			t.Errorf("POST %s = %d loc=%q, want %q", tc.path, rr.Code, rr.Header().Get("Location"), tc.want)
		}
	}
}

func TestPortholeActions_CSRFAndInlineRender(t *testing.T) {
	b := &portholeTestBackend{
		testBackend: testBackend{
			data: PageData{Authenticated: true, PrincipalName: "alice", Scope: "member", CanWrite: true, CSRFToken: "valid-csrf"},
		},
		checkRes: EusociaCheckResultView{Valid: true, Workers: []EusociaWorkerSpecView{{ID: "w1"}}},
		evalRes:  ArbiterEvalResultView{Kind: "rule", DurationUS: 9, Matches: []ArbiterEvalMatchView{{Rule: "allow_safe", Action: "allow", Priority: 10}}},
	}
	h := NewHandler(b)

	// Missing CSRF fails closed on all 3 new actions.
	for _, path := range []string{swarmControlActionPath, eusociaCheckActionPath, arbiterEvalActionPath} {
		req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, strings.NewReader("foo=bar"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without CSRF = %d, want 403", path, rec.Code)
		}
	}

	// Valid swarm control redirects back to swarms view with notice.
	form := url.Values{"_csrf": {"valid-csrf"}, "swarm_id": {"sw_1"}, "action": {"pause"}}
	req := httptest.NewRequest(http.MethodPost, "http://localhost"+swarmControlActionPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "view=swarms") {
		t.Fatalf("swarm control = %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Valid eusocia check renders inline result.
	form = url.Values{"_csrf": {"valid-csrf"}, "source": {`swarm "x" {}`}}
	req = httptest.NewRequest(http.MethodPost, "http://localhost"+eusociaCheckActionPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Valid .eus definition (1 lowered workers") {
		t.Fatalf("eusocia check = %d body_len=%d", rec.Code, rec.Body.Len())
	}

	// Valid arbiter eval renders inline matches.
	form = url.Values{"_csrf": {"valid-csrf"}, "domain": {"approval"}, "facts": {`{"risk.level":"low"}`}}
	req = httptest.NewRequest(http.MethodPost, "http://localhost"+arbiterEvalActionPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "allow_safe") {
		t.Fatalf("arbiter eval = %d body_len=%d", rec.Code, rec.Body.Len())
	}
}

func TestPortholePartialETag_IgnoresInactiveViews(t *testing.T) {
	b := &testBackend{data: PageData{
		Authenticated: true, PrincipalName: "alice", Scope: "member", CanWrite: true, CSRFToken: "tok",
		ActiveView: ViewSwarms,
		Swarms:     []SwarmSummaryView{{SwarmID: "s1", State: "running"}},
	}}
	h := NewHandler(b)
	poll := func(etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/?view=swarms", nil)
		req.Header.Set("X-Buckley-Partial", "1")
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	first := poll("")
	if first.Code != http.StatusOK {
		t.Fatalf("first poll = %d", first.Code)
	}
	etag := first.Header().Get("ETag")

	// Mutating inactive views must NOT invalidate the swarms ETag.
	b.data.ArbiterEvents = []ArbiterEventView{{Domain: "approval", Rule: "x"}}
	b.data.EusociaPipelines = []EusociaPipelineView{{Name: "p1"}}
	b.data.AllAgentRuns = []AgentView{{ID: "a1"}}
	if got := poll(etag); got.Code != http.StatusNotModified {
		t.Fatalf("inactive view mutation busted swarms ETag: %d", got.Code)
	}

	// Mutating active view MUST invalidate ETag.
	b.data.Swarms[0].State = "completed"
	if got := poll(etag); got.Code != http.StatusOK {
		t.Fatalf("active swarm mutation did not bust ETag: %d", got.Code)
	}
}
