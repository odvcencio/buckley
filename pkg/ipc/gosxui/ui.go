// Package gosxui contains Buckley's browser surface.
//
// The UI is deliberately server-first: GoSX renders the complete Mission
// Control document, while Buckley's IPC server remains the authority for
// authentication, sessions, agent profiles, commands, approvals, and
// telemetry. There is no second browser-side agent runtime to drift from the
// daemon.
package gosxui

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"m31labs.dev/gosx"
	"m31labs.dev/gosx/server"
)

//go:embed styles.css live.js
var styles embed.FS

const (
	startActionPath   = "/__actions/start-work"
	commandActionPath = "/__actions/command"
	logoutActionPath  = "/__actions/logout"
	csrfFieldName     = "_csrf"
	maxActionFormSize = int64(1 << 20)
	safeActionFailure = "action failed"
	safeLoadFailure   = "mission control unavailable"

	ViewSessions = "sessions"
	ViewReviews  = "reviews"
)

type pageDataKey struct{}

type loadedPageData struct {
	data PageData
	err  error
}

// IsPartialRequest identifies the live.js refresh of the active page.
func IsPartialRequest(r *http.Request) bool {
	return r != nil && r.Method == http.MethodGet && r.URL != nil && r.URL.Path == "/" && r.Header.Get("X-Buckley-Partial") == "1"
}

func partialETag(data PageData, uri string) (string, error) {
	// Only the sidebar and active panels are swapped. Keep identity, scope,
	// CSRF token, selection and refresh state in the validator.
	data.Sessions, data.AgentSpecs, data.Models = nil, nil, nil
	data.ProjectRoot = ""
	switch parseActiveView(data.ActiveView) {
	case ViewReviews:
		data.Messages, data.Todos = nil, nil
		data.Swarms, data.SelectedSwarm = nil, nil
		data.EusociaPipelines, data.SelectedPipeline, data.EusociaHistory, data.EusociaCheck = nil, nil, nil, nil
		data.AllAgentRuns = nil
		data.ArbiterDomains, data.ArbiterEvents, data.ArbiterEval, data.Waterfall = nil, nil, nil, nil
	case ViewSwarms:
		data.Messages, data.Todos = nil, nil
		data.Reviews, data.ReviewStats, data.Decisions = nil, ReviewStatsView{}, DecisionCalibrationView{}
		data.EusociaPipelines, data.SelectedPipeline, data.EusociaHistory, data.EusociaCheck = nil, nil, nil, nil
		data.AllAgentRuns = nil
		data.ArbiterDomains, data.ArbiterEvents, data.ArbiterEval, data.Waterfall = nil, nil, nil, nil
	case ViewEusocia:
		data.Messages, data.Todos = nil, nil
		data.Reviews, data.ReviewStats, data.Decisions = nil, ReviewStatsView{}, DecisionCalibrationView{}
		data.Swarms, data.SelectedSwarm = nil, nil
		data.AllAgentRuns = nil
		data.ArbiterDomains, data.ArbiterEvents, data.ArbiterEval, data.Waterfall = nil, nil, nil, nil
	case ViewAgents:
		data.Messages, data.Todos = nil, nil
		data.Reviews, data.ReviewStats, data.Decisions = nil, ReviewStatsView{}, DecisionCalibrationView{}
		data.Swarms, data.SelectedSwarm = nil, nil
		data.EusociaHistory, data.EusociaCheck = nil, nil
		data.ArbiterDomains, data.ArbiterEval, data.Waterfall = nil, nil, nil
	case ViewArbiter:
		data.Messages, data.Todos = nil, nil
		data.Reviews, data.ReviewStats, data.Decisions = nil, ReviewStatsView{}, DecisionCalibrationView{}
		data.Swarms, data.SelectedSwarm = nil, nil
		data.EusociaPipelines, data.SelectedPipeline, data.EusociaHistory, data.EusociaCheck = nil, nil, nil, nil
		data.AllAgentRuns = nil
	case ViewNew, ViewTerminal:
		data.Messages, data.Todos = nil, nil
		data.Reviews, data.ReviewStats, data.Decisions = nil, ReviewStatsView{}, DecisionCalibrationView{}
		data.Swarms, data.SelectedSwarm = nil, nil
		data.EusociaPipelines, data.SelectedPipeline, data.EusociaHistory, data.EusociaCheck = nil, nil, nil, nil
		data.AllAgentRuns = nil
		data.ArbiterDomains, data.ArbiterEvents, data.ArbiterEval, data.Waterfall = nil, nil, nil, nil
	default:
		data.Reviews, data.ReviewStats, data.Decisions = nil, ReviewStatsView{}, DecisionCalibrationView{}
		data.Swarms, data.SelectedSwarm = nil, nil
		data.EusociaPipelines, data.SelectedPipeline, data.EusociaHistory, data.EusociaCheck = nil, nil, nil, nil
		data.AllAgentRuns = nil
		data.ArbiterDomains, data.ArbiterEvents, data.ArbiterEval, data.Waterfall = nil, nil, nil, nil
	}
	b, err := json.Marshal(struct {
		Data PageData `json:"data"`
		URI  string   `json:"uri"`
	}{Data: data, URI: uri})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:]) + `"`, nil
}

func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "W/"))
		if p == "*" || p == etag {
			return true
		}
	}
	return false
}

// Backend is the narrow port between GoSX and Buckley's IPC/domain layers.
// Implementations own authorization and persistence; this package only maps
// their result into a server-rendered document and native HTML actions.
type Backend interface {
	Load(context.Context, *http.Request) (PageData, error)
	StartWork(context.Context, *http.Request, StartWorkRequest) (string, error)
	Dispatch(context.Context, *http.Request, CommandRequest) error
	Logout(context.Context, *http.Request, http.ResponseWriter) error
}

// MutationGuard validates the browser mutation trust boundary. Backends that
// do not implement it cannot receive unsafe GoSX actions.
type MutationGuard interface {
	ValidateMutation(context.Context, *http.Request, string) error
}

type StartWorkRequest struct {
	Project    string
	Agent      string
	Subagent   string
	Model      string
	Prompt     string
	TaskIntent string
}

type CommandRequest struct {
	SessionID  string
	Type       string
	Content    string
	ApprovalID string
	TaskIntent string
}

type PageData struct {
	Authenticated bool
	PrincipalName string
	Scope         string
	CanWrite      bool
	CanOperate    bool
	RequireToken  bool
	CSRFToken     string
	ProjectRoot   string
	ActiveView    string
	Error         string
	Sessions      []SessionView
	Workspaces    []WorkspaceView
	Current       *SessionView
	Messages      []MessageView
	Todos         []TodoView
	Approvals     []ApprovalView
	AgentSpecs    []AgentSpecView
	AgentRuns     []AgentView
	Models        []ModelView
	Reviews             []ReviewView
	ReviewStats         ReviewStatsView
	Decisions           DecisionCalibrationView
	Swarms              []SwarmSummaryView
	SelectedSwarm       *SwarmDetailView
	EusociaPipelines    []EusociaPipelineView
	SelectedPipeline    *EusociaPipelineView
	EusociaHistory      []EusociaHistoryRunView
	EusociaCheck        *EusociaCheckResultView
	AllAgentRuns        []AgentView
	AgentFilter         string
	ArbiterDomains      []ArbiterDomainView
	ArbiterEvents       []ArbiterEventView
	ArbiterDomainFilter string
	ArbiterEval         *ArbiterEvalResultView
	ArbiterOverrideMsg  string
	Waterfall           []WaterfallSpanView
	SelectedHost        string
	SystemPulse         SystemPulseView
	Notice              string
	Refresh             bool
}

type SessionView struct {
	ID            string
	Project       string
	Branch        string
	Model         string
	Status        string
	PauseReason   string
	PauseQuestion string
	CreatedAt     string
	LastActive    string
	MessageCount  int
	TotalTokens   int
	TotalCost     float64
}

type WorkspaceView struct {
	Path      string
	Label     string
	Sessions  []SessionView
	Active    int
	Attention int
}

type AgentSpecView struct {
	Path      string
	Name      string
	Kind      string
	Summary   string
	Subagents []string
	Valid     bool
	Error     string
}

type AgentView struct {
	ID              string
	ParentID        string
	ParentSessionID string
	Agent           string
	Persona         string
	Model           string
	Status          string
	Task            string
	Children        []AgentView
}

type MessageView struct {
	ID        int64
	Role      string
	Name      string
	Content   string
	Reasoning string
	Timestamp string
	Tokens    int
	Truncated bool
}

type TodoView struct {
	Content string
	Status  string
}

type ApprovalView struct {
	ID        string
	ToolName  string
	ToolArgs  string
	ExpiresAt string
}

type ModelView struct {
	ID   string
	Name string
}

type ReviewView struct {
	ID                 string
	Repository         string
	Forge              string
	PRNumber           int
	HeadSHA            string
	Incremental        bool
	Model              string
	Verdict            string
	Confidence         float64
	VerificationStatus string
	OpenFindings       int
	TotalFindings      int
	Tokens             int
	CostUSD            float64
	DurationMS         int64
	CreatedAt          string
}

type ReviewStatsView struct {
	TotalReviews  int
	ApprovalRate  float64
	TotalCostUSD  float64
	AvgDurationMS int64
	OpenFindings  int
}

type DecisionCalibrationView struct {
	TotalCalls            int
	ReviewDepthCalls      int
	ReviewDepthDowngrades int
	ReasoningChoices      int
	ErrorCount            int
	TotalCostUSD          float64
	ProbabilityAverages   map[string]float64
	Recent                []DecisionGateView
}

type DecisionGateView struct {
	Gate            string
	Outcome         string
	Downgraded      bool
	ReasoningBefore string
	ReasoningAfter  string
	TopProbability  float64
	Probabilities   map[string]float64
	CostUSD         float64
	Error           string
	At              string
}

// NewHandler builds the embedded GoSX application. It returns a regular
// http.Handler so the parent IPC router can preserve its existing CORS,
// security-header, cookie, and bearer-token middleware.
func NewHandler(backend Backend) http.Handler {
	if backend == nil {
		backend = emptyBackend{}
	}
	guard, _ := backend.(MutationGuard)

	app := server.New()
	app.SetPublicDir("")
	app.EnableNavigation()
	app.EnableSecurityPolicy(server.SecurityPolicy{ContentSecurityPolicy: "default-src 'self'; base-uri 'self'; object-src 'none'; frame-ancestors 'none'; form-action 'self'; img-src 'self' data:; font-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self' 'nonce-{nonce}'; connect-src 'self' ws: wss:; manifest-src 'self'; worker-src 'self'"})
	app.Page("GET /", func(ctx *server.Context) gosx.Node {
		var data PageData
		var err error
		if loaded, ok := ctx.Request.Context().Value(pageDataKey{}).(loadedPageData); ok {
			data, err = loaded.data, loaded.err
		} else {
			data, err = backend.Load(ctx.Request.Context(), ctx.Request)
		}
		if err != nil || data.Error != "" {
			data.Error = safeLoadFailure
		}
		if ctx.Request != nil && ctx.Request.URL != nil {
			if raw := strings.TrimSpace(ctx.Request.URL.Query().Get("error")); raw == safeActionFailure && data.Error == "" {
				data.Error = safeActionFailure
			}
			if rawView := strings.TrimSpace(ctx.Request.URL.Query().Get("view")); rawView != "" {
				data.ActiveView = parseActiveView(rawView)
			}
		}
		ctx.SetMetadata(server.Metadata{Title: server.Title{Absolute: "Buckley · Mission Control"}})
		ctx.AddHead(gosx.El("link", gosx.Attrs(
			gosx.Attr("rel", "stylesheet"),
			gosx.Attr("href", "/assets/mission-control.css"),
		)))
		scriptAttrs := []any{
			gosx.Attr("src", "/assets/mission-control.js"),
			gosx.BoolAttr("defer"),
		}
		if nonce := server.RequestNonce(ctx.Request); nonce != "" {
			scriptAttrs = append(scriptAttrs, gosx.Attr("nonce", nonce))
		}
		ctx.AddHead(gosx.El("script", gosx.Attrs(scriptAttrs...)))
		if IsPartialRequest(ctx.Request) && data.Authenticated && data.Error == "" {
			return renderLiveRegions(data)
		}
		return renderDocument(data)
	})
	app.Mount("/assets/mission-control.css", embeddedAsset("styles.css", "text/css; charset=utf-8"))
	app.Mount("/assets/mission-control.js", embeddedAsset("live.js", "application/javascript; charset=utf-8"))
	app.Mount(startActionPath, actionHandler(guard, func(ctx context.Context, r *http.Request, _ http.ResponseWriter, values url.Values) (string, error) {
		id, err := backend.StartWork(ctx, r, StartWorkRequest{
			Project:    values.Get("project"),
			Agent:      values.Get("agent"),
			Subagent:   values.Get("subagent"),
			Model:      values.Get("model"),
			Prompt:     values.Get("prompt"),
			TaskIntent: values.Get("task_intent"),
		})
		if err != nil {
			return "", err
		}
		return "/?session=" + url.QueryEscape(id), nil
	}))
	app.Mount(commandActionPath, actionHandler(guard, func(ctx context.Context, r *http.Request, _ http.ResponseWriter, values url.Values) (string, error) {
		id := strings.TrimSpace(values.Get("session_id"))
		if err := backend.Dispatch(ctx, r, CommandRequest{
			SessionID:  id,
			Type:       values.Get("type"),
			Content:    values.Get("content"),
			ApprovalID: values.Get("approval_id"),
			TaskIntent: values.Get("task_intent"),
		}); err != nil {
			return "", err
		}
		if id == "" {
			return "/", nil
		}
		return "/?session=" + url.QueryEscape(id), nil
	}))
	app.Mount(logoutActionPath, actionHandler(guard, func(ctx context.Context, r *http.Request, w http.ResponseWriter, _ url.Values) (string, error) {
		if err := backend.Logout(ctx, r, w); err != nil {
			return "", err
		}
		return "/", nil
	}))
	app.Mount(swarmControlActionPath, actionHandler(guard, func(ctx context.Context, r *http.Request, _ http.ResponseWriter, values url.Values) (string, error) {
		ctrl, ok := backend.(SwarmController)
		if !ok {
			return "", fmt.Errorf("swarm control unavailable")
		}
		swarmID := strings.TrimSpace(values.Get("swarm_id"))
		msg, err := ctrl.ControlSwarm(ctx, r, SwarmControlRequest{
			SwarmID: swarmID,
			Action:  strings.TrimSpace(values.Get("action")),
			Reason:  strings.TrimSpace(values.Get("reason")),
		})
		if err != nil {
			return "", err
		}
		dest := "/?view=swarms"
		if swarmID != "" {
			dest += "&swarm=" + url.QueryEscape(swarmID)
		}
		if msg != "" {
			dest += "&notice=" + url.QueryEscape(msg)
		}
		return dest, nil
	}))
	var builtHandler http.Handler
	app.Mount(eusociaCheckActionPath, inlineActionHandler(guard, func(ctx context.Context, r *http.Request, values url.Values) (http.Handler, *http.Request, error) {
		data, err := backend.Load(ctx, r)
		if err != nil {
			data.Error = safeLoadFailure
		}
		data.ActiveView = ViewEusocia
		if checker, ok := backend.(EusociaChecker); ok {
			res, cerr := checker.CheckEusocia(ctx, r, values.Get("source"))
			if cerr != nil {
				data.EusociaCheck = &EusociaCheckResultView{Source: values.Get("source"), Error: safeActionFailure}
			} else {
				data.EusociaCheck = &res
			}
		} else {
			data.EusociaCheck = &EusociaCheckResultView{Source: values.Get("source"), Error: "eusocia checker unavailable"}
		}
		clone := r.Clone(context.WithValue(ctx, pageDataKey{}, loadedPageData{data: data}))
		clone.Method = http.MethodGet
		clone.URL.Path = "/"
		clone.URL.RawQuery = "view=eusocia"
		return builtHandler, clone, nil
	}))
	app.Mount(arbiterEvalActionPath, inlineActionHandler(guard, func(ctx context.Context, r *http.Request, values url.Values) (http.Handler, *http.Request, error) {
		data, err := backend.Load(ctx, r)
		if err != nil {
			data.Error = safeLoadFailure
		}
		data.ActiveView = ViewArbiter
		domain := strings.TrimSpace(values.Get("domain"))
		facts := values.Get("facts")
		if evaler, ok := backend.(ArbiterEvaluator); ok {
			res, eerr := evaler.EvalArbiter(ctx, r, domain, facts)
			if eerr != nil {
				data.ArbiterEval = &ArbiterEvalResultView{Domain: domain, FactsJSON: facts, Error: safeActionFailure}
			} else {
				data.ArbiterEval = &res
			}
		} else {
			data.ArbiterEval = &ArbiterEvalResultView{Domain: domain, FactsJSON: facts, Error: "arbiter evaluator unavailable"}
		}
		clone := r.Clone(context.WithValue(ctx, pageDataKey{}, loadedPageData{data: data}))
		clone.Method = http.MethodGet
		clone.URL.Path = "/"
		clone.URL.RawQuery = "view=arbiter"
		return builtHandler, clone, nil
	}))
	app.Mount(swarmLaunchActionPath, actionHandler(guard, func(ctx context.Context, r *http.Request, _ http.ResponseWriter, values url.Values) (string, error) {
		launcher, ok := backend.(SwarmLauncher)
		if !ok {
			return "", fmt.Errorf("swarm launch unavailable")
		}
		msg, err := launcher.LaunchSwarm(ctx, r, SwarmLaunchRequest{
			Target:     strings.TrimSpace(values.Get("target")),
			Source:     values.Get("source"),
			ParamsJSON: strings.TrimSpace(values.Get("params")),
		})
		if err != nil {
			return "", err
		}
		dest := "/?view=swarms"
		if msg != "" {
			dest += "&notice=" + url.QueryEscape(msg)
		}
		return dest, nil
	}))
	app.Mount(swarmFaultResolveActionPath, actionHandler(guard, func(ctx context.Context, r *http.Request, _ http.ResponseWriter, values url.Values) (string, error) {
		resolver, ok := backend.(SwarmFaultResolver)
		if !ok {
			return "", fmt.Errorf("fault resolution unavailable")
		}
		swarmID := strings.TrimSpace(values.Get("swarm_id"))
		var approved []string
		for _, part := range strings.Split(values.Get("resources"), ",") {
			if s := strings.TrimSpace(part); s != "" {
				approved = append(approved, s)
			}
		}
		msg, err := resolver.ResolveSwarmFault(ctx, r, SwarmFaultResolveRequest{
			SwarmID:          swarmID,
			WorkerID:         strings.TrimSpace(values.Get("worker_id")),
			ApproveResources: approved,
		})
		if err != nil {
			return "", err
		}
		dest := "/?view=swarms"
		if swarmID != "" {
			dest += "&swarm=" + url.QueryEscape(swarmID)
		}
		if msg != "" {
			dest += "&notice=" + url.QueryEscape(msg)
		}
		return dest, nil
	}))
	app.Mount(arbiterOverrideActionPath, actionHandler(guard, func(ctx context.Context, r *http.Request, _ http.ResponseWriter, values url.Values) (string, error) {
		overrider, ok := backend.(ArbiterOverrider)
		if !ok {
			return "", fmt.Errorf("arbiter override unavailable")
		}
		domain := strings.TrimSpace(values.Get("domain"))
		msg, err := overrider.SaveArbiterOverride(ctx, r, domain, values.Get("source"))
		if err != nil {
			return "", err
		}
		dest := "/?view=arbiter"
		if domain != "" {
			dest += "&domain=" + url.QueryEscape(domain)
		}
		if msg != "" {
			dest += "&notice=" + url.QueryEscape(msg)
		}
		return dest, nil
	}))
	app.Mount(ptyTokenActionPath, ptyTokenHandler(guard, backend))
	handler := app.Build()
	builtHandler = handler
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if IsPartialRequest(r) {
			data, err := backend.Load(r.Context(), r)
			if rawView := strings.TrimSpace(r.URL.Query().Get("view")); rawView != "" {
				data.ActiveView = parseActiveView(rawView)
			}
			if err == nil && data.Error == "" {
				uri := r.RequestURI
				if uri == "" {
					uri = r.URL.RequestURI()
				}
				if etag, herr := partialETag(data, uri); herr == nil {
					w.Header().Set("Cache-Control", "private, no-store")
					w.Header().Set("ETag", etag)
					w.Header().Add("Vary", "X-Buckley-Partial")
					if etagMatches(r.Header.Get("If-None-Match"), etag) {
						w.WriteHeader(http.StatusNotModified)
						return
					}
				}
			}
			r = r.WithContext(context.WithValue(r.Context(), pageDataKey{}, loadedPageData{data: data, err: err}))
		}
		handler.ServeHTTP(w, r)
	})
}

func actionHandler(guard MutationGuard, fn func(context.Context, *http.Request, http.ResponseWriter, url.Values) (string, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxActionFormSize)
		if err := r.ParseForm(); err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				http.Error(w, "form too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		csrfValues := r.PostForm[csrfFieldName]
		if guard == nil || len(csrfValues) != 1 || len(r.Form[csrfFieldName]) != 1 || guard.ValidateMutation(r.Context(), r, csrfValues[0]) != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		destination, err := fn(r.Context(), r, w, r.PostForm)
		if err != nil {
			redirect := "/?error=" + url.QueryEscape(safeActionFailure)
			if sessionID := strings.TrimSpace(r.PostForm.Get("session_id")); sessionID != "" {
				redirect += "&session=" + url.QueryEscape(sessionID)
			}
			http.Redirect(w, r, redirect, http.StatusSeeOther)
			return
		}
		if !strings.HasPrefix(destination, "/") || strings.HasPrefix(destination, "//") {
			destination = "/"
		}
		http.Redirect(w, r, destination, http.StatusSeeOther)
	})
}

func inlineActionHandler(guard MutationGuard, fn func(context.Context, *http.Request, url.Values) (http.Handler, *http.Request, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxActionFormSize)
		if err := r.ParseForm(); err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				http.Error(w, "form too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		csrfValues := r.PostForm[csrfFieldName]
		if guard == nil || len(csrfValues) != 1 || len(r.Form[csrfFieldName]) != 1 || guard.ValidateMutation(r.Context(), r, csrfValues[0]) != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next, req, err := fn(r.Context(), r, r.PostForm)
		if err != nil || next == nil || req == nil {
			http.Error(w, safeActionFailure, http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, req)
	})
}

func ptyTokenHandler(guard MutationGuard, backend Backend) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxActionFormSize)
		if err := r.ParseForm(); err != nil {
			http.Error(w, `{"error":"invalid form"}`, http.StatusBadRequest)
			return
		}
		csrfValues := r.PostForm[csrfFieldName]
		if guard == nil || len(csrfValues) != 1 || len(r.Form[csrfFieldName]) != 1 || guard.ValidateMutation(r.Context(), r, csrfValues[0]) != nil {
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			return
		}
		issuer, ok := backend.(PTYTokenIssuer)
		if !ok {
			http.Error(w, `{"error":"pty unavailable"}`, http.StatusNotImplemented)
			return
		}
		sessionID := strings.TrimSpace(r.PostForm.Get("session_id"))
		token, err := issuer.IssuePTYToken(r.Context(), r, sessionID)
		if err != nil {
			http.Error(w, `{"error":"pty token denied"}`, http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token":      token,
			"session_id": sessionID,
		})
	})
}

func embeddedAsset(name, contentType string) http.Handler {
	data, err := styles.ReadFile(name)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
}

type emptyBackend struct{}

func (emptyBackend) Load(context.Context, *http.Request) (PageData, error) {
	return PageData{Authenticated: true, PrincipalName: "anonymous", Scope: "viewer"}, nil
}
func (emptyBackend) StartWork(context.Context, *http.Request, StartWorkRequest) (string, error) {
	return "", fmt.Errorf("mission control backend unavailable")
}
func (emptyBackend) Dispatch(context.Context, *http.Request, CommandRequest) error {
	return fmt.Errorf("mission control backend unavailable")
}
func (emptyBackend) Logout(context.Context, *http.Request, http.ResponseWriter) error { return nil }

func renderDocument(data PageData) gosx.Node {
	if !data.Authenticated {
		return renderLogin(data)
	}
	return renderMissionControl(data)
}

func renderLogin(data PageData) gosx.Node {
	children := []gosx.Node{
		gosx.El("div", cls("login-mark"), gosx.Text("B")),
		gosx.El("p", cls("eyebrow"), gosx.Text("BUCKLEY / GOSX")),
		gosx.El("h1", gosx.Text("Mission Control")),
		gosx.El("p", cls("lede"), gosx.Text("A local control surface for agents, subagents, workspaces, and durable runs.")),
	}
	if data.Error != "" {
		children = append(children, gosx.El("div", cls("notice notice-error"), gosx.Text(data.Error)))
	}
	children = append(children,
		server.Form(
			gosx.Attrs(gosx.Attr("method", http.MethodGet), gosx.Attr("action", "/"), gosx.Attr("class", "login-form")),
			gosx.El("label", gosx.Text("IPC token")),
			gosx.El("input", gosx.Attrs(gosx.Attr("type", "password"), gosx.Attr("name", "token"), gosx.Attr("placeholder", "paste a local token"), gosx.Attr("autocomplete", "current-password"))),
			gosx.El("button", cls("button button-primary"), gosx.Attr("type", "submit"), gosx.Text("Enter Mission Control")),
		),
		gosx.El("p", cls("muted login-foot"), gosx.Text("On loopback, a token query is exchanged for an HTTP-only Buckley session cookie.")),
	)
	return gosx.El("main", cls("login-page"), el("section", cls("login-card"), children...))
}

func renderMissionControl(data PageData) gosx.Node {
	fleetSummary, hasFleet := renderTopbarFleetPill(data.SystemPulse)
	metaChildren := []gosx.Node{}
	if hasFleet {
		metaChildren = append(metaChildren, fleetSummary)
	}
	metaChildren = append(metaChildren,
		gosx.El("button", gosx.Attrs(
			gosx.Attr("type", "button"),
			gosx.Attr("class", "button button-quiet theme-toggle"),
			gosx.Attr("data-theme-toggle", "1"),
			gosx.Attr("aria-label", "Switch color theme"),
		), gosx.Text("Avionics Dark")),
		gosx.El("span", cls("scope-pill"), gosx.Text(strings.ToUpper(data.Scope))),
		gosx.El("span", cls("principal"), gosx.Text(data.PrincipalName)),
		server.Form(gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", logoutActionPath)), csrfInput(data.CSRFToken), gosx.El("button", cls("button button-quiet"), gosx.Attr("type", "submit"), gosx.Text("Sign out"))),
	)
	root := []gosx.Node{
		gosx.El("header", cls("topbar"),
			gosx.El("div", cls("brand"),
				gosx.El("span", cls("brand-wordmark"),
					gosx.El("span", cls("brand-name"), gosx.Text("Buckley")),
					gosx.El("span", gosx.Attrs(gosx.Attr("class", "brand-dot"), gosx.Attr("aria-hidden", "true")), gosx.Text("")),
				),
				gosx.El("span", cls("brand-sub"), gosx.Text("Mission Control")),
			),
			renderTopNav(data),
			el("div", cls("topbar-meta"), metaChildren...),
		),
	}
	if data.Error != "" {
		root = append(root, gosx.El("div", cls("notice notice-error shell-notice"), gosx.Text(data.Error)))
	}
	if data.Notice != "" {
		root = append(root, gosx.El("div", cls("notice notice-ok shell-notice"), gosx.Text(data.Notice)))
	}
	root = append(root, gosx.El("div", cls("app-grid"), renderSidebar(data), renderDetail(data)))
	shellAttrs := gosx.Attrs(
		gosx.Attr("class", "app-shell"),
		gosx.Attr("data-live-refresh", strconv.FormatBool(data.Refresh)),
		gosx.Attr("data-refresh-interval", "5000"),
	)
	return el("main", shellAttrs, root...)
}

func renderLiveRegions(data PageData) gosx.Node {
	agents, _ := renderAgentRuns(data.AgentRuns)
	regions := []gosx.Node{
		gosx.El("div", gosx.Attrs(gosx.Attr("id", "mc-sidebar-workspaces")), renderWorkspaces(data.Workspaces, data.Current)),
		gosx.El("div", gosx.Attrs(gosx.Attr("id", "mc-sidebar-agents")), agents),
		gosx.El("div", gosx.Attrs(gosx.Attr("id", "mc-sidebar-system")), renderSystemPulse(data.SystemPulse)),
	}
	switch parseActiveView(data.ActiveView) {
	case ViewReviews:
		regions = append(regions, renderReviewsView(data))
	case ViewSwarms:
		regions = append(regions, renderSwarmsView(data))
	case ViewEusocia:
		regions = append(regions, renderEusociaView(data))
	case ViewAgents:
		regions = append(regions, renderAgentsView(data))
	case ViewArbiter:
		regions = append(regions, renderArbiterView(data))
	case ViewNew, ViewTerminal:
		// Keep form inputs and active terminal sessions undisturbed during live polling.
	default:
		if data.Current != nil {
			regions = append(regions, renderTranscript(data), renderEvidence(data))
		}
	}
	return el("main", gosx.Attrs(gosx.Attr("class", "app-shell"), gosx.Attr("data-live-refresh", strconv.FormatBool(data.Refresh))), regions...)
}

func renderSidebar(data PageData) gosx.Node {
	agents, count := renderAgentRuns(data.AgentRuns)
	dirsExpanded := parseActiveView(data.ActiveView) == ViewSessions
	sections := []gosx.Node{
		renderSideSection("system-pulse", "System pulse", data.SystemPulse.ArbiterDomains, false, "mc-sidebar-system", renderSystemPulse(data.SystemPulse)),
		renderSideSection("directories", "Directories", len(data.Workspaces), dirsExpanded, "mc-sidebar-workspaces", renderWorkspaces(data.Workspaces, data.Current)),
	}
	sections = append(sections,
		renderSideSection("agent-catalog", "Agent catalog", len(data.AgentSpecs), false, "", renderAgentSpecs(data.AgentSpecs)),
		renderSideSection("agent-activity", "Agent activity", count, len(data.AgentRuns) > 0, "mc-sidebar-agents", agents),
	)
	return gosx.El("aside", cls("sidebar"),
		gosx.El("div", cls("sidebar-head"),
			gosx.El("div", cls("eyebrow"), gosx.Text("WORKSPACE OPERATIONS")),
			gosx.El("h2", gosx.Text("Work in motion")),
			gosx.El("p", cls("muted"), gosx.Text("Directories are the control plane. Runs, agents, and evidence stay attached to the worktree.")),
			server.Link("/?view=new", cls("button button-primary new-conv-btn"), gosx.Text("+ Start a new conversation")),
		),
		el("div", cls("sidebar-scroll"), sections...),
	)
}

func renderSideSection(id, label string, count int, narrowExpanded bool, bodyID string, body gosx.Node) gosx.Node {
	toggleID := "side-toggle-" + id
	toggleAttrs := []any{
		gosx.Attr("class", "side-section-toggle"),
		gosx.Attr("type", "checkbox"),
		gosx.Attr("id", toggleID),
	}
	if narrowExpanded {
		toggleAttrs = append(toggleAttrs, gosx.BoolAttr("checked"))
	}
	bodyAttrs := []any{gosx.Attr("class", "side-section-body")}
	if bodyID != "" {
		bodyAttrs = append(bodyAttrs, gosx.Attr("id", bodyID))
	}
	return gosx.El("section", cls("side-section"),
		gosx.El("input", gosx.Attrs(toggleAttrs...)),
		gosx.El("label", gosx.Attrs(gosx.Attr("class", "section-heading"), gosx.Attr("for", toggleID)),
			gosx.El("span", gosx.Text(label)),
			gosx.El("span", cls("section-heading-meta"),
				gosx.El("span", cls("count"), gosx.Text(strconv.Itoa(count))),
				gosx.El("span", gosx.Attrs(gosx.Attr("class", "section-chevron"), gosx.Attr("aria-hidden", "true")), gosx.Text("⌄")),
			),
		),
		gosx.El("div", gosx.Attrs(bodyAttrs...), body),
	)
}

func renderWorkspaces(workspaces []WorkspaceView, current *SessionView) gosx.Node {
	if len(workspaces) == 0 {
		return gosx.El("p", cls("muted empty"), gosx.Text("No sessions yet. Start work below."))
	}
	children := make([]gosx.Node, 0, len(workspaces))
	for _, workspace := range workspaces {
		items := []gosx.Node{gosx.El("div", cls("workspace-title"), gosx.El("span", cls("status-dot"), gosx.Text("")), gosx.El("span", cls("truncate"), gosx.Text(workspace.Label)), gosx.El("span", cls("count"), gosx.Text(strconv.Itoa(len(workspace.Sessions))))), gosx.El("div", cls("workspace-path mono"), gosx.Text(workspace.Path))}
		for _, session := range workspace.Sessions {
			selected := current != nil && session.ID == current.ID
			items = append(items, server.Link("/?session="+url.QueryEscape(session.ID), gosx.Attrs(gosx.Attr("class", sessionClass(selected, session.Status))), gosx.El("span", cls("status-dot status-"+safeStatus(session.Status)), gosx.Text("")), gosx.El("span", cls("truncate"), gosx.Text(sessionLabel(session))), gosx.El("span", cls("mono session-branch"), gosx.Text(session.Branch))))
		}
		children = append(children, el("div", cls("workspace-card"), items...))
	}
	return el("div", cls("workspace-list"), children...)
}

func renderAgentSpecs(specs []AgentSpecView) gosx.Node {
	if len(specs) == 0 {
		return gosx.El("p", cls("muted empty"), gosx.Text("No .buckley agent specs discovered."))
	}
	children := make([]gosx.Node, 0, len(specs))
	for _, spec := range specs {
		status := "valid"
		if !spec.Valid {
			status = "invalid"
		}
		parts := []gosx.Node{gosx.El("div", cls("agent-row"), gosx.El("span", cls("status-dot status-"+status), gosx.Text("")), gosx.El("span", cls("truncate"), gosx.Text(firstNonEmpty(spec.Name, spec.Path))), gosx.El("span", cls("mono count"), gosx.Text(strconv.Itoa(len(spec.Subagents))))), gosx.El("p", cls("muted tiny truncate"), gosx.Text(firstNonEmpty(spec.Summary, spec.Kind)))}
		if len(spec.Subagents) > 0 {
			chips := make([]gosx.Node, 0, len(spec.Subagents))
			for _, subagent := range spec.Subagents {
				chips = append(chips, gosx.El("span", cls("chip mono"), gosx.Text(subagent)))
			}
			parts = append(parts, el("div", cls("chips"), chips...))
		}
		if spec.Error != "" {
			parts = append(parts, gosx.El("p", cls("tiny error-text"), gosx.Text(spec.Error)))
		}
		children = append(children, el("div", cls("agent-card "+status), parts...))
	}
	return el("div", cls("agent-list"), children...)
}

func renderAgentRuns(agents []AgentView) (gosx.Node, int) {
	if len(agents) == 0 {
		return gosx.El("p", cls("muted empty"), gosx.Text("No recent agent activity.")), 0
	}
	children := make([]gosx.Node, 0, len(agents))
	count := 0
	for _, agent := range agents {
		node, n := renderAgentRun(agent)
		children = append(children, node)
		count += n
	}
	return el("div", cls("agent-list"), children...), count
}

func renderAgentRun(agent AgentView) (gosx.Node, int) {
	label := firstNonEmpty(agent.Persona, agent.Agent, agent.ID)
	if agent.Persona != "" && agent.Agent != "" && agent.Persona != agent.Agent {
		label = agent.Persona + " · " + agent.Agent
	}
	meta := []string{firstNonEmpty(agent.Status, "unknown")}
	if agent.Model != "" {
		meta = append(meta, agent.Model)
	}
	if agent.ParentID != "" {
		meta = append(meta, "parent "+agent.ParentID)
	}
	parts := []gosx.Node{
		gosx.El("div", cls("agent-row"),
			gosx.El("span", cls("status-dot status-"+safeStatus(agent.Status)), gosx.Text("")),
			gosx.El("span", cls("truncate"), gosx.Text(label)),
			gosx.El("span", cls("muted tiny truncate"), gosx.Text(strings.Join(meta, " · "))),
		),
	}
	if agent.Task != "" {
		parts = append(parts, gosx.El("p", cls("muted tiny truncate"), gosx.Text(agent.Task)))
	}
	count := 1
	if len(agent.Children) > 0 {
		children, n := renderAgentRuns(agent.Children)
		parts = append(parts, children)
		count += n
	}
	return el("div", gosx.Attrs(
		gosx.Attr("class", "agent-card"),
		gosx.Attr("data-agent-id", agent.ID),
		gosx.Attr("data-parent-id", agent.ParentID),
	), parts...), count
}

func renderDetail(data PageData) gosx.Node {
	switch parseActiveView(data.ActiveView) {
	case ViewReviews:
		return renderReviewsView(data)
	case ViewSwarms:
		return renderSwarmsView(data)
	case ViewEusocia:
		return renderEusociaView(data)
	case ViewAgents:
		return renderAgentsView(data)
	case ViewArbiter:
		return renderArbiterView(data)
	case ViewNew:
		return renderNewConversationView(data)
	case ViewTerminal:
		return renderTerminalView(data)
	}
	if data.Current == nil {
		return gosx.El("section", cls("detail empty-detail"),
			gosx.El("div", cls("empty-hero"), gosx.El("span", cls("eyebrow"), gosx.Text("READY")), gosx.El("h1", gosx.Text("Start a durable run")), gosx.El("p", cls("lede"), gosx.Text("Choose a directory, profile, and optional subagent. Buckley owns the runner and the audit trail."))),
			renderStartForm(data),
		)
	}
	return gosx.El("section", cls("detail"), renderSessionHeader(data), renderTranscript(data), renderControls(data), renderEvidence(data), renderStartForm(data))
}

func renderSessionHeader(data PageData) gosx.Node {
	session := data.Current
	buttons := []gosx.Node{
		server.Link("/?view=new", cls("button button-primary"), gosx.Text("+ Start a new conversation")),
		server.Link("/?view=terminal&session="+url.QueryEscape(session.ID), cls("button button-quiet"), gosx.Text("Terminal")),
	}
	if data.CanWrite {
		buttons = append(buttons, commandButton(data.CSRFToken, session.ID, "pause", "", "", "Pause", "button button-quiet"), commandButton(data.CSRFToken, session.ID, "resume", "", "", "Resume", "button button-quiet"), commandButton(data.CSRFToken, session.ID, "interrupt", "", "", "Interrupt", "button button-danger"))
	}
	return el("div", cls("session-header"), gosx.El("div", cls("session-title"), gosx.El("span", cls("eyebrow"), gosx.Text("RUN / "+session.ID)), gosx.El("h1", gosx.Text(sessionLabel(*session))), gosx.El("p", cls("mono muted"), gosx.Text(session.Project+branchSuffix(session.Branch)))), el("div", cls("session-actions"), buttons...))
}

func renderNewConversationView(data PageData) gosx.Node {
	header := gosx.El("div", cls("session-header porthole-header"),
		gosx.El("div", cls("session-title"),
			gosx.El("h1", gosx.Text("Start a new conversation")),
			gosx.El("p", cls("muted"), gosx.Text("Launch a durable Buckley session attached to any workspace with optional agent profile, model override, and initial instruction.")),
		),
	)
	if !data.CanWrite {
		return gosx.El("section", gosx.Attrs(gosx.Attr("id", "mc-new-conversation"), gosx.Attr("class", "detail porthole-detail")),
			header,
			gosx.El("section", cls("panel"),
				gosx.El("div", cls("panel-head"), gosx.El("h2", gosx.Text("Read-only mode"))),
				gosx.El("p", cls("muted empty"), gosx.Text("Sign in with a member token to start a new conversation.")),
			),
		)
	}
	defaultDir := firstNonEmpty(data.ProjectRoot, ".")
	if data.Current != nil && strings.TrimSpace(data.Current.Project) != "" {
		defaultDir = data.Current.Project
	}
	wsOpts := make([]gosx.Node, 0, len(data.Workspaces))
	for _, ws := range data.Workspaces {
		wsOpts = append(wsOpts, gosx.El("option", gosx.Attr("value", ws.Path), gosx.Text(ws.Label)))
	}
	agentOpts := []gosx.Node{gosx.El("option", gosx.Attr("value", ""), gosx.Text("Daemon default"))}
	for _, spec := range data.AgentSpecs {
		attrs := []any{gosx.Attr("value", firstNonEmpty(spec.Name, spec.Path))}
		if !spec.Valid {
			attrs = append(attrs, gosx.BoolAttr("disabled"))
		}
		agentOpts = append(agentOpts, gosx.El("option", gosx.Attrs(attrs...), gosx.Text(firstNonEmpty(spec.Name, spec.Path))))
	}
	modelOpts := []gosx.Node{gosx.El("option", gosx.Attr("value", ""), gosx.Text("Use agent/config selection"))}
	for _, model := range data.Models {
		modelOpts = append(modelOpts, gosx.El("option", gosx.Attr("value", model.ID), gosx.Text(firstNonEmpty(model.Name, model.ID))))
	}
	form := server.Form(
		gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", startActionPath), gosx.Attr("class", "start-form")),
		csrfInput(data.CSRFToken),
		gosx.El("label", cls("field"),
			gosx.El("span", gosx.Text("Workspace directory")),
			gosx.El("input", gosx.Attrs(gosx.Attr("type", "text"), gosx.Attr("name", "project"), gosx.Attr("value", defaultDir), gosx.Attr("list", "mc-workspace-list"), gosx.Attr("placeholder", "/path/to/repository"))),
			el("datalist", gosx.Attrs(gosx.Attr("id", "mc-workspace-list")), wsOpts...),
		),
		el("div", cls("form-grid"),
			selectField("Agent profile", "agent", agentOpts...),
			field("Subagent", "subagent", "text", "", "optional profile subagent"),
		),
		el("div", cls("form-grid"),
			selectField("Model override", "model", modelOpts...),
			completionSelect(),
		),
		gosx.El("label", cls("field"),
			gosx.El("span", gosx.Text("Initial message")),
			gosx.El("textarea", gosx.Attrs(gosx.Attr("name", "prompt"), gosx.Attr("rows", "6"), gosx.Attr("placeholder", "Describe what you want Buckley to inspect, build, or fix…"), gosx.BoolAttr("autofocus"))),
		),
		gosx.El("div", cls("form-actions"),
			server.Link("/", cls("button button-quiet"), gosx.Text("Cancel")),
			gosx.El("button", cls("button button-primary"), gosx.Attr("type", "submit"), gosx.Text("Start conversation")),
		),
	)
	return gosx.El("section", gosx.Attrs(gosx.Attr("id", "mc-new-conversation"), gosx.Attr("class", "detail porthole-detail")),
		header,
		gosx.El("section", cls("panel new-conv-panel"), form),
	)
}

func renderTranscript(data PageData) gosx.Node {
	children := []gosx.Node{gosx.El("div", cls("panel-head"), gosx.El("div", gosx.El("span", cls("eyebrow"), gosx.Text("TRANSCRIPT")), gosx.El("h2", gosx.Text("Conversation"))), gosx.El("span", cls("count"), gosx.Text(strconv.Itoa(len(data.Messages)))))}
	if len(data.Messages) == 0 {
		children = append(children, gosx.El("p", cls("muted empty"), gosx.Text("No messages have been persisted for this run yet.")))
	} else {
		messages := make([]gosx.Node, 0, len(data.Messages))
		for _, message := range data.Messages {
			meta := strings.ToUpper(firstNonEmpty(message.Name, message.Role)) + " · " + message.Timestamp
			body := []gosx.Node{
				gosx.El("div", cls("message-meta mono"), gosx.Text(meta)),
				el("div", cls("message-content"), renderMarkdownMessage(message.Content)...),
			}
			if message.Reasoning != "" {
				body = append(body, gosx.El("details", cls("reasoning"), gosx.El("summary", gosx.Text("thinking trace")), gosx.El("pre", gosx.Text(message.Reasoning))))
			}
			if message.Truncated {
				body = append(body, gosx.El("span", cls("truncated"), gosx.Text("interrupted / truncated")))
			}
			messages = append(messages, el("article", cls("message message-"+safeStatus(message.Role)), body...))
		}
		children = append(children, el("div", cls("transcript"), messages...))
	}
	return el("section", gosx.Attrs(gosx.Attr("id", "mc-transcript"), gosx.Attr("class", "panel transcript-panel")), children...)
}

func renderControls(data PageData) gosx.Node {
	if data.Current == nil {
		return gosx.Text("")
	}
	return gosx.El("section", cls("panel controls-panel"),
		gosx.El("div", cls("panel-head"), gosx.El("div", gosx.El("span", cls("eyebrow"), gosx.Text("STEERING")), gosx.El("h2", gosx.Text("Send an instruction"))), gosx.El("span", cls("scope-pill"), gosx.Text(firstNonEmpty(data.Current.Model, "config model")))),
		server.Form(gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", commandActionPath), gosx.Attr("class", "command-form")), csrfInput(data.CSRFToken), gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "session_id"), gosx.Attr("value", data.Current.ID))), selectField("Action", "type", gosx.El("option", gosx.Attr("value", "input"), gosx.Text("message")), gosx.El("option", gosx.Attr("value", "steer"), gosx.Text("steer / interrupt")), gosx.El("option", gosx.Attr("value", "queue"), gosx.Text("queue")), gosx.El("option", gosx.Attr("value", "slash"), gosx.Text("slash command"))), completionSelect(), gosx.El("textarea", gosx.Attrs(gosx.Attr("name", "content"), gosx.Attr("rows", "3"), gosx.Attr("placeholder", "Ask Buckley to continue, inspect, or change direction…"))), gosx.El("button", cls("button button-primary"), gosx.Attr("type", "submit"), gosx.Text("Dispatch"))),
	)
}

func renderEvidence(data PageData) gosx.Node {
	var columns []gosx.Node
	todos := make([]gosx.Node, 0, len(data.Todos))
	for _, todo := range data.Todos {
		mark := "○"
		if strings.EqualFold(todo.Status, "completed") {
			mark = "●"
		}
		todos = append(todos, gosx.El("li", cls("todo todo-"+safeStatus(todo.Status)), gosx.El("span", cls("todo-mark"), gosx.Text(mark)), gosx.El("span", gosx.Text(todo.Content))))
	}
	if len(todos) == 0 {
		todos = append(todos, gosx.El("li", cls("muted"), gosx.Text("No todo checkpoints yet.")))
	}
	columns = append(columns, el("div", cls("evidence-card"), gosx.El("div", cls("eyebrow"), gosx.Text("CHECKPOINTS")), el("ul", cls("todo-list"), todos...)))
	approvals := make([]gosx.Node, 0, len(data.Approvals))
	for _, approval := range data.Approvals {
		approvals = append(approvals, gosx.El("div", cls("approval"), gosx.El("div", cls("eyebrow"), gosx.Text("APPROVAL REQUIRED")), gosx.El("strong", gosx.Text(approval.ToolName)), gosx.El("pre", gosx.Text(approval.ToolArgs)), gosx.El("p", cls("muted tiny"), gosx.Text("expires "+approval.ExpiresAt)), gosx.El("div", cls("approval-actions"), commandButton(data.CSRFToken, data.Current.ID, "approval", "approve", approval.ID, "Approve", "button button-primary"), commandButton(data.CSRFToken, data.Current.ID, "approval", "reject", approval.ID, "Reject", "button button-danger"))))
	}
	if len(approvals) == 0 {
		approvals = append(approvals,
			gosx.El("div", cls("evidence-card"),
				gosx.El("div", cls("eyebrow"), gosx.Text("APPROVALS")),
				gosx.El("p", cls("muted"), gosx.Text("No pending tool approvals.")),
			),
		)
	}
	columns = append(columns, approvals...)
	telemetry := []gosx.Node{
		gosx.El("div", cls("eyebrow"), gosx.Text("RUN TELEMETRY")),
		gosx.El("div", cls("metric-grid"), metric("status", data.Current.Status), metric("messages", strconv.Itoa(data.Current.MessageCount)), metric("tokens", strconv.Itoa(data.Current.TotalTokens)), metric("cost", fmt.Sprintf("$%.4f", data.Current.TotalCost))),
		gosx.El("div", cls("terminal-card"),
			gosx.El("div", cls("eyebrow"), gosx.Text("TERMINAL BRIDGE")),
			gosx.El("p", cls("muted"), gosx.Text("Open a daemon-owned shell or attach the full Buckley TUI over authenticated /ws/pty.")),
			terminalLinkForSession(data.Current.ID),
		),
	}
	columns = append(columns, el("div", cls("evidence-card"), telemetry...))
	return el("section", gosx.Attrs(gosx.Attr("id", "mc-evidence"), gosx.Attr("class", "evidence-grid")), columns...)
}

func renderStartForm(data PageData) gosx.Node {
	if !data.CanWrite {
		return gosx.El("section", cls("start-card muted"), gosx.El("div", cls("eyebrow"), gosx.Text("READ ONLY")), gosx.El("p", gosx.Text("Use a member token to launch work or steer a run.")))
	}
	options := []gosx.Node{gosx.El("option", gosx.Attr("value", ""), gosx.Text("Daemon default"))}
	for _, spec := range data.AgentSpecs {
		attrs := []any{gosx.Attr("value", firstNonEmpty(spec.Name, spec.Path))}
		if !spec.Valid {
			attrs = append(attrs, gosx.BoolAttr("disabled"))
		}
		options = append(options, gosx.El("option", gosx.Attrs(attrs...), gosx.Text(firstNonEmpty(spec.Name, spec.Path))))
	}
	modelOptions := []gosx.Node{gosx.El("option", gosx.Attr("value", ""), gosx.Text("Use agent/config selection"))}
	for _, model := range data.Models {
		modelOptions = append(modelOptions, gosx.El("option", gosx.Attr("value", model.ID), gosx.Text(firstNonEmpty(model.Name, model.ID))))
	}
	return gosx.El("section", cls("start-card"),
		gosx.El("div", cls("eyebrow"), gosx.Text("NEW WORK")),
		gosx.El("h2", gosx.Text("Start an agent in a directory")),
		gosx.El("p", cls("muted"), gosx.Text("The daemon resolves profiles, policy, model routing, and persistence.")),
		server.Form(gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", startActionPath), gosx.Attr("class", "start-form")),
			csrfInput(data.CSRFToken),
			field("Directory", "project", "text", firstNonEmpty(data.ProjectRoot, "."), "repository path"),
			el("div", cls("form-grid"), selectField("Agent profile", "agent", options...), field("Subagent", "subagent", "text", "", "optional profile subagent")),
			selectField("Model override", "model", modelOptions...),
			completionSelect(),
			field("Initial task", "prompt", "textarea", "", "optional first instruction"),
			gosx.El("button", cls("button button-primary"), gosx.Attr("type", "submit"), gosx.Text("Start work")),
		),
	)
}

func field(label, name, kind, value, placeholder string) gosx.Node {
	if kind == "textarea" {
		return gosx.El("label", cls("field"), gosx.El("span", gosx.Text(label)), gosx.El("textarea", gosx.Attrs(gosx.Attr("name", name), gosx.Attr("placeholder", placeholder), gosx.Attr("rows", "3")), gosx.Text(value)))
	}
	return gosx.El("label", cls("field"), gosx.El("span", gosx.Text(label)), gosx.El("input", gosx.Attrs(gosx.Attr("type", kind), gosx.Attr("name", name), gosx.Attr("value", value), gosx.Attr("placeholder", placeholder))))
}

func selectField(label, name string, options ...gosx.Node) gosx.Node {
	return gosx.El("label", cls("field"), gosx.El("span", gosx.Text(label)), el("select", gosx.Attrs(gosx.Attr("name", name)), options...))
}

func completionSelect() gosx.Node {
	return selectField("Completion", "task_intent",
		gosx.El("option", gosx.Attrs(gosx.Attr("value", "")), gosx.Text("Automatic")),
		gosx.El("option", gosx.Attrs(gosx.Attr("value", "read_only")), gosx.Text("No change required")),
		gosx.El("option", gosx.Attrs(gosx.Attr("value", "mutation")), gosx.Text("Change required")),
	)
}

func commandButton(csrfToken, sessionID, typ, content, approvalID, label, className string) gosx.Node {
	children := []gosx.Node{
		csrfInput(csrfToken),
		gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "session_id"), gosx.Attr("value", sessionID))),
		gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "type"), gosx.Attr("value", typ))),
		gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "content"), gosx.Attr("value", content))),
	}
	if approvalID != "" {
		children = append(children, gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "approval_id"), gosx.Attr("value", approvalID))))
	}
	children = append(children, gosx.El("button", cls(className), gosx.Attr("type", "submit"), gosx.Text(label)))
	args := make([]any, 1, len(children)+1)
	args[0] = gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", commandActionPath), gosx.Attr("class", "inline-form"))
	for _, child := range children {
		args = append(args, child)
	}
	return server.Form(args...)
}

func csrfInput(token string) gosx.Node {
	return gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", csrfFieldName), gosx.Attr("value", token)))
}

func metric(label, value string) gosx.Node {
	return gosx.El("div", cls("metric"), gosx.El("span", cls("eyebrow"), gosx.Text(label)), gosx.El("strong", cls("mono"), gosx.Text(value)))
}

func cls(className string) gosx.AttrList { return gosx.Attrs(gosx.Attr("class", className)) }

func el(tag string, attrs gosx.AttrList, children ...gosx.Node) gosx.Node {
	args := make([]any, 1, len(children)+1)
	args[0] = attrs
	for _, child := range children {
		args = append(args, child)
	}
	return gosx.El(tag, args...)
}

func sessionClass(selected bool, status string) string {
	if selected {
		return "session-link selected"
	}
	return "session-link status-" + safeStatus(status)
}

func sessionLabel(session SessionView) string {
	if session.Branch != "" {
		return firstNonEmpty(session.Branch, session.ID)
	}
	return firstNonEmpty(session.ID, "run")
}

func branchSuffix(branch string) string {
	if strings.TrimSpace(branch) == "" {
		return ""
	}
	return " · " + branch
}

func safeStatus(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "idle"
	}
	var b strings.Builder
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "idle"
	}
	return b.String()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.Local().Format("Jan 02 · 15:04:05")
}
