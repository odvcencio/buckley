package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/mcp"
)

const (
	mcpUsageText = `Usage: buckley mcp <subcommand> [flags]

Subcommands:
  serve    Start Buckley's read-only MCP server (stdio or Streamable HTTP)
  list     List configured MCP stdio tool servers
  add      Add or update an MCP stdio tool server in config.yaml
  remove   Remove an MCP stdio tool server from config.yaml
  help     Show this help text

Run 'buckley mcp serve --help' for serve flags.
`
	mcpServeUsageText = `Usage: buckley mcp serve [--stdio] [--http <addr>] [--db <path>] [--decisions-log <path>]

Flags:
  --stdio                 Serve MCP over stdin/stdout (default when --http is unset)
  --http <addr>           Serve read-only Streamable HTTP MCP endpoint on <addr> (e.g. 127.0.0.1:8787)
  --db <path>             Path to Buckley SQLite database (defaults to BUCKLEY_DB_PATH/BUCKLEY_DATA_DIR)
  --decisions-log <path>  Path to Decisions calibration JSONL log (defaults to ~/.buckley/decisions.jsonl)
`
)

type mcpServeOptions struct {
	stdio            bool
	httpAddr         string
	dbPath           string
	decisionsLogPath string
	showHelp         bool
}

// runMCPCommand implements `buckley mcp <serve|help> [flags]`.
func runMCPCommand(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runMCPCommandWithIO(ctx, args, os.Stdout, os.Stderr, nil)
}

func runMCPCommandWithIO(ctx context.Context, args []string, stdout, stderr io.Writer, onHTTPReady func(addr string)) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if len(args) == 0 {
		_, _ = io.WriteString(stdout, mcpUsageText)
		return 0
	}

	sub := strings.TrimSpace(args[0])
	switch sub {
	case "help", "-h", "--help":
		_, _ = io.WriteString(stdout, mcpUsageText)
		return 0
	case "serve":
		opts, err := parseMCPServeFlags(args[1:], stderr)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 2
		}
		if opts.showHelp {
			_, _ = io.WriteString(stdout, mcpServeUsageText)
			return 0
		}
		if err := executeMCPServe(ctx, opts, stderr, onHTTPReady); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		return 0
	case "list":
		if err := runMCPList(args[1:], stdout, stderr); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		return 0
	case "add":
		if err := runMCPAdd(args[1:], stdout, stderr); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		return 0
	case "remove", "rm":
		if err := runMCPRemove(args[1:], stdout, stderr); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "Error: unknown mcp subcommand %q\n\n%s", sub, mcpUsageText)
		return 2
	}
}

func parseMCPServeFlags(args []string, stderr io.Writer) (mcpServeOptions, error) {
	var opts mcpServeOptions
	fs := flag.NewFlagSet("mcp serve", flag.ContinueOnError)
	fs.SetOutput(stderr)

	stdioFlag := fs.Bool("stdio", false, "Serve MCP over stdin/stdout (default when --http is unset)")
	httpFlag := fs.String("http", "", "Serve read-only Streamable HTTP MCP endpoint on addr")
	dbFlag := fs.String("db", "", "Path to Buckley SQLite database")
	decisionsFlag := fs.String("decisions-log", "", "Path to Decisions calibration JSONL log")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return mcpServeOptions{showHelp: true}, nil
		}
		return mcpServeOptions{}, err
	}
	if fs.NArg() > 0 {
		return mcpServeOptions{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	stdioExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "stdio" {
			stdioExplicit = true
		}
	})

	httpAddr := strings.TrimSpace(*httpFlag)
	if stdioExplicit && *stdioFlag && httpAddr != "" {
		return mcpServeOptions{}, fmt.Errorf("cannot specify both --stdio and --http")
	}

	opts.httpAddr = httpAddr
	opts.stdio = httpAddr == ""
	if stdioExplicit && !*stdioFlag && httpAddr == "" {
		return mcpServeOptions{}, fmt.Errorf("either --stdio or --http <addr> must be enabled")
	}

	dbPath := strings.TrimSpace(*dbFlag)
	if dbPath == "" {
		if resolved, err := resolveDBPath(); err == nil {
			dbPath = resolved
		}
	} else if expanded, err := expandHomePath(dbPath); err == nil {
		dbPath = expanded
	}
	opts.dbPath = dbPath

	decisionsPath := strings.TrimSpace(*decisionsFlag)
	if decisionsPath == "" {
		decisionsPath = decisionsLogPath("")
	} else if expanded, err := expandHomePath(decisionsPath); err == nil {
		decisionsPath = expanded
	}
	opts.decisionsLogPath = decisionsPath

	return opts, nil
}

func executeMCPServe(ctx context.Context, opts mcpServeOptions, stderr io.Writer, onHTTPReady func(addr string)) error {
	stores, cleanup, err := openMCPReadOnlyStores(opts.dbPath, opts.decisionsLogPath)
	if err != nil {
		return err
	}
	defer cleanup()

	srv := mcp.NewServer(
		mcp.WithServerInfo("buckley", version),
		mcp.WithReviewStore(stores.reviews),
		mcp.WithRunLedger(stores.runLedger),
		mcp.WithEvidenceReader(stores.evidence),
		mcp.WithDecisionLog(stores.decisions),
	)

	if opts.httpAddr != "" {
		return serveMCPHTTP(ctx, opts.httpAddr, srv, stderr, onHTTPReady)
	}
	return srv.ServeStdio(ctx)
}

func isLoopbackBindHost(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	host = strings.TrimSpace(host)
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func requireMCPBearerToken(token string, next http.Handler) http.Handler {
	expected := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(r.Header.Get("Authorization"))
		if subtle.ConstantTimeCompare(got, expected) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func serveMCPHTTP(ctx context.Context, addr string, srv *mcp.Server, stderr io.Writer, onReady func(addr string)) error {
	token := strings.TrimSpace(os.Getenv("BUCKLEY_MCP_HTTP_TOKEN"))
	if !isLoopbackBindHost(addr) && token == "" {
		return fmt.Errorf("refusing to serve unauthenticated MCP HTTP on non-loopback address %q; bind to 127.0.0.1 or set BUCKLEY_MCP_HTTP_TOKEN", addr)
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}

	mcpHandler := srv.HTTPHandler()
	if token != "" {
		mcpHandler = requireMCPBearerToken(token, mcpHandler)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	})
	mux.Handle("/mcp", mcpHandler)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})

	httpServer := &http.Server{
		Handler:           mux,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	if stderr != nil {
		fmt.Fprintf(stderr, "Buckley read-only MCP server listening on http://%s/mcp\n", ln.Addr().String())
	}
	if onReady != nil {
		onReady(ln.Addr().String())
	}

	errCh := make(chan error, 1)
	go func() {
		if serveErr := httpServer.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			_ = httpServer.Close()
		}
		return <-errCh
	case err := <-errCh:
		return err
	}
}

type mcpReadOnlyStores struct {
	reviews   mcp.ReviewStoreReader
	runLedger mcp.RunLedgerReader
	evidence  mcp.EvidenceReader
	decisions mcp.DecisionLogReader
}

func openMCPReadOnlyStores(dbPath, decisionsPath string) (mcpReadOnlyStores, func(), error) {
	stores := mcpReadOnlyStores{
		decisions: mcp.NewFileDecisionLogReader(decisionsPath),
	}
	noop := func() {}

	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		return stores, noop, nil
	}

	info, err := os.Stat(dbPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Degrade gracefully when the database has not been initialized yet.
			return stores, noop, nil
		}
		return stores, noop, fmt.Errorf("stat database %q: %w", dbPath, err)
	}
	if info.IsDir() {
		return stores, noop, fmt.Errorf("database path %q is a directory", dbPath)
	}

	dsn := sqliteReadOnlyDSN(dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return stores, noop, fmt.Errorf("open read-only database %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)

	blobRoot := filepath.Join(filepath.Dir(dbPath), "evidence")
	stores.reviews = &sqliteReviewStoreReader{db: db}
	stores.runLedger = &sqliteRunLedgerReader{db: db}
	stores.evidence = &sqliteEvidenceReader{db: db, blobRoot: blobRoot}

	return stores, func() { _ = db.Close() }, nil
}

func sqliteReadOnlyDSN(dbPath string) string {
	u := url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(dbPath),
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "query_only(1)")
	u.RawQuery = q.Encode()
	return u.String()
}

func isMissingSQLiteTable(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "no such table")
}

func parseSQLiteTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

type sqliteReviewStoreReader struct {
	db *sql.DB
}

func (r *sqliteReviewStoreReader) ListReviews(ctx context.Context, filter mcp.ReviewFilter) ([]mcp.ReviewSummary, error) {
	clauses := []string{"1 = 1"}
	args := []any{}
	if filter.Repository != "" {
		clauses = append(clauses, "rr.repository = ?")
		args = append(args, filter.Repository)
	}
	if filter.PRNumber > 0 {
		clauses = append(clauses, "rr.pr_number = ?")
		args = append(args, filter.PRNumber)
	}
	if filter.Verdict != "" {
		clauses = append(clauses, "UPPER(rr.verdict) = UPPER(?)")
		args = append(args, filter.Verdict)
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = mcp.DefaultListLimit
	}
	args = append(args, limit)

	query := `
		SELECT rr.id, rr.repository, rr.forge, rr.pr_number, rr.base_sha, rr.head_sha,
		       rr.previous_head_sha, rr.incremental, rr.depth, rr.model, rr.verdict,
		       rr.confidence_score, rr.summary, rr.verification_status, rr.evidence_digest,
		       rr.tokens_used, rr.cost_usd, rr.duration_ms, rr.created_at,
		       (SELECT COUNT(*) FROM review_findings rf WHERE rf.review_id = rr.id AND rf.status = 'open'),
		       (SELECT COUNT(*) FROM review_findings rf WHERE rf.review_id = rr.id)
		FROM review_records rr
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY rr.created_at DESC, rr.id DESC
		LIMIT ?`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		if isMissingSQLiteTable(err) {
			return []mcp.ReviewSummary{}, nil
		}
		return nil, fmt.Errorf("query review_records: %w", err)
	}
	defer rows.Close()

	out := make([]mcp.ReviewSummary, 0)
	for rows.Next() {
		var (
			rec        mcp.ReviewSummary
			forge      sql.NullString
			baseSHA    sql.NullString
			headSHA    sql.NullString
			prevSHA    sql.NullString
			incr       int
			depth      sql.NullString
			model      sql.NullString
			summary    sql.NullString
			verif      sql.NullString
			evDigest   sql.NullString
			createdRaw sql.NullString
		)
		if err := rows.Scan(
			&rec.ID, &rec.Repository, &forge, &rec.PRNumber, &baseSHA, &headSHA,
			&prevSHA, &incr, &depth, &model, &rec.Verdict,
			&rec.Confidence, &summary, &verif, &evDigest,
			&rec.TokensUsed, &rec.CostUSD, &rec.DurationMS, &createdRaw,
			&rec.OpenFindings, &rec.TotalFindings,
		); err != nil {
			return nil, fmt.Errorf("scan review_record: %w", err)
		}
		rec.Forge = forge.String
		rec.BaseSHA = baseSHA.String
		rec.HeadSHA = headSHA.String
		rec.PreviousHeadSHA = prevSHA.String
		rec.Incremental = incr != 0
		rec.Depth = depth.String
		rec.Model = model.String
		rec.Summary = summary.String
		rec.VerificationStatus = verif.String
		rec.EvidenceDigest = evDigest.String
		rec.CreatedAt = parseSQLiteTime(createdRaw.String)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate review_records: %w", err)
	}
	return out, nil
}

func (r *sqliteReviewStoreReader) GetReview(ctx context.Context, reviewID string) (*mcp.ReviewDetail, error) {
	var (
		detail     mcp.ReviewDetail
		forge      sql.NullString
		baseSHA    sql.NullString
		headSHA    sql.NullString
		prevSHA    sql.NullString
		incr       int
		depth      sql.NullString
		model      sql.NullString
		summary    sql.NullString
		verif      sql.NullString
		evDigest   sql.NullString
		createdRaw sql.NullString
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT id, repository, forge, pr_number, base_sha, head_sha, previous_head_sha,
		       incremental, depth, model, verdict, confidence_score, summary,
		       verification_status, evidence_digest, tokens_used, cost_usd, duration_ms, created_at
		FROM review_records
		WHERE id = ?
	`, reviewID).Scan(
		&detail.ID, &detail.Repository, &forge, &detail.PRNumber, &baseSHA, &headSHA, &prevSHA,
		&incr, &depth, &model, &detail.Verdict, &detail.Confidence, &summary,
		&verif, &evDigest, &detail.TokensUsed, &detail.CostUSD, &detail.DurationMS, &createdRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isMissingSQLiteTable(err) {
			return nil, mcp.ErrNotFound
		}
		return nil, fmt.Errorf("query review %q: %w", reviewID, err)
	}

	detail.Forge = forge.String
	detail.BaseSHA = baseSHA.String
	detail.HeadSHA = headSHA.String
	detail.PreviousHeadSHA = prevSHA.String
	detail.Incremental = incr != 0
	detail.Depth = depth.String
	detail.Model = model.String
	detail.Summary = summary.String
	detail.VerificationStatus = verif.String
	if digest := strings.TrimSpace(evDigest.String); digest != "" {
		detail.EvidenceDigests = []string{digest}
	}
	detail.CreatedAt = parseSQLiteTime(createdRaw.String)

	findings, err := r.listFindingsByReview(ctx, reviewID)
	if err != nil {
		return nil, err
	}
	detail.Findings = findings
	return &detail, nil
}

func (r *sqliteReviewStoreReader) listFindingsByReview(ctx context.Context, reviewID string) ([]mcp.FindingRecord, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, review_id, repository, pr_number, fingerprint, path, line,
		       severity, category, title, body, status, resolved_in_sha, created_at, updated_at
		FROM review_findings
		WHERE review_id = ?
		ORDER BY line ASC, id ASC
	`, reviewID)
	if err != nil {
		if isMissingSQLiteTable(err) {
			return []mcp.FindingRecord{}, nil
		}
		return nil, fmt.Errorf("query review_findings for %q: %w", reviewID, err)
	}
	defer rows.Close()
	return scanFindingRows(rows)
}

func (r *sqliteReviewStoreReader) ListFindings(ctx context.Context, filter mcp.FindingFilter) ([]mcp.FindingRecord, error) {
	clauses := []string{"1 = 1"}
	args := []any{}
	if filter.Repository != "" {
		clauses = append(clauses, "repository = ?")
		args = append(args, filter.Repository)
	}
	if filter.PRNumber > 0 {
		clauses = append(clauses, "pr_number = ?")
		args = append(args, filter.PRNumber)
	}
	if filter.Severity != "" {
		clauses = append(clauses, "LOWER(severity) = LOWER(?)")
		args = append(args, filter.Severity)
	}
	if filter.Path != "" {
		clauses = append(clauses, "(path = ? OR path LIKE ?)")
		args = append(args, filter.Path, filter.Path+"%")
	}
	if filter.Status != "" {
		clauses = append(clauses, "LOWER(status) = LOWER(?)")
		args = append(args, filter.Status)
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = mcp.DefaultListLimit
	}
	args = append(args, limit)

	query := `
		SELECT id, review_id, repository, pr_number, fingerprint, path, line,
		       severity, category, title, body, status, resolved_in_sha, created_at, updated_at
		FROM review_findings
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY created_at DESC, id DESC
		LIMIT ?`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		if isMissingSQLiteTable(err) {
			return []mcp.FindingRecord{}, nil
		}
		return nil, fmt.Errorf("query review_findings: %w", err)
	}
	defer rows.Close()
	return scanFindingRows(rows)
}

func scanFindingRows(rows *sql.Rows) ([]mcp.FindingRecord, error) {
	out := make([]mcp.FindingRecord, 0)
	for rows.Next() {
		var (
			rec        mcp.FindingRecord
			reviewID   sql.NullString
			repo       sql.NullString
			fp         sql.NullString
			path       sql.NullString
			severity   sql.NullString
			category   sql.NullString
			title      sql.NullString
			body       sql.NullString
			status     sql.NullString
			resolved   sql.NullString
			createdRaw sql.NullString
			updatedRaw sql.NullString
		)
		if err := rows.Scan(
			&rec.ID, &reviewID, &repo, &rec.PRNumber, &fp, &path, &rec.Line,
			&severity, &category, &title, &body, &status, &resolved, &createdRaw, &updatedRaw,
		); err != nil {
			return nil, fmt.Errorf("scan review_finding: %w", err)
		}
		rec.ReviewID = reviewID.String
		rec.Repository = repo.String
		rec.Fingerprint = fp.String
		rec.Path = path.String
		rec.Severity = severity.String
		rec.Category = category.String
		rec.Title = title.String
		rec.Body = body.String
		rec.Status = status.String
		rec.ResolvedInSHA = resolved.String
		rec.CreatedAt = parseSQLiteTime(createdRaw.String)
		rec.UpdatedAt = parseSQLiteTime(updatedRaw.String)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate review_findings: %w", err)
	}
	return out, nil
}

type sqliteRunLedgerReader struct {
	db *sql.DB
}

func (r *sqliteRunLedgerReader) GetRunAudit(ctx context.Context, runID string) (*mcp.RunAuditSummary, error) {
	var (
		audit      mcp.RunAuditSummary
		sessionID  sql.NullString
		parentID   sql.NullString
		taskID     sql.NullString
		agentID    sql.NullString
		modelID    sql.NullString
		providerID sql.NullString
		backend    sql.NullString
		startedRaw sql.NullString
		endedRaw   sql.NullString
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT run_id, session_id, parent_run_id, task_id, agent_id, model_id,
		       provider_id, backend, status, started_at, ended_at
		FROM agent_runs
		WHERE run_id = ?
	`, runID).Scan(
		&audit.RunID, &sessionID, &parentID, &taskID, &agentID, &modelID,
		&providerID, &backend, &audit.Status, &startedRaw, &endedRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isMissingSQLiteTable(err) {
			return nil, mcp.ErrNotFound
		}
		return nil, fmt.Errorf("query agent_runs %q: %w", runID, err)
	}
	audit.SessionID = sessionID.String
	audit.ParentRunID = parentID.String
	audit.TaskID = taskID.String
	audit.AgentID = agentID.String
	audit.ModelID = modelID.String
	audit.ProviderID = providerID.String
	audit.Backend = backend.String
	audit.StartedAt = parseSQLiteTime(startedRaw.String)
	if endedRaw.Valid && strings.TrimSpace(endedRaw.String) != "" {
		ended := parseSQLiteTime(endedRaw.String)
		if !ended.IsZero() {
			audit.EndedAt = &ended
		}
	}

	evidenceSeen := map[string]struct{}{}
	evidenceRefs := make([]string, 0)
	addEvidenceRef := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return
		}
		if _, ok := evidenceSeen[ref]; ok {
			return
		}
		evidenceSeen[ref] = struct{}{}
		evidenceRefs = append(evidenceRefs, ref)
	}

	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM execution_steps WHERE run_id = ?`, runID).Scan(&audit.StepCount); err != nil && !isMissingSQLiteTable(err) {
		return nil, fmt.Errorf("count execution_steps for %q: %w", runID, err)
	}
	if stepRows, err := r.db.QueryContext(ctx, `SELECT output_evidence_id FROM execution_steps WHERE run_id = ? AND output_evidence_id IS NOT NULL`, runID); err == nil {
		for stepRows.Next() {
			var evID sql.NullString
			if scanErr := stepRows.Scan(&evID); scanErr == nil {
				addEvidenceRef(evID.String)
			}
		}
		_ = stepRows.Close()
	} else if !isMissingSQLiteTable(err) {
		return nil, fmt.Errorf("query execution_steps evidence for %q: %w", runID, err)
	}

	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM run_events WHERE run_id = ?`, runID).Scan(&audit.EventCount); err != nil && !isMissingSQLiteTable(err) {
		return nil, fmt.Errorf("count run_events for %q: %w", runID, err)
	}

	recent := make([]mcp.RunAuditEvent, 0)
	eventRows, err := r.db.QueryContext(ctx, `
		SELECT event_id, sequence, event_type, timestamp, task_id, agent_id, evidence_ids_json
		FROM run_events
		WHERE run_id = ?
		ORDER BY sequence DESC
		LIMIT 50
	`, runID)
	if err != nil {
		if !isMissingSQLiteTable(err) {
			return nil, fmt.Errorf("query run_events for %q: %w", runID, err)
		}
	} else {
		defer eventRows.Close()
		for eventRows.Next() {
			var (
				ev          mcp.RunAuditEvent
				tsRaw       sql.NullString
				evTaskID    sql.NullString
				evAgentID   sql.NullString
				evIDsRaw    sql.NullString
				evidenceIDs []string
			)
			if scanErr := eventRows.Scan(&ev.ID, &ev.Sequence, &ev.Type, &tsRaw, &evTaskID, &evAgentID, &evIDsRaw); scanErr != nil {
				return nil, fmt.Errorf("scan run_event: %w", scanErr)
			}
			ev.Timestamp = parseSQLiteTime(tsRaw.String)
			ev.TaskID = evTaskID.String
			ev.AgentID = evAgentID.String
			if strings.TrimSpace(evIDsRaw.String) != "" {
				if err := json.Unmarshal([]byte(evIDsRaw.String), &evidenceIDs); err == nil {
					ev.EvidenceIDs = evidenceIDs
					for _, ref := range evidenceIDs {
						addEvidenceRef(ref)
					}
				}
			}
			recent = append(recent, ev)
		}
		if err := eventRows.Err(); err != nil {
			return nil, fmt.Errorf("iterate run_events: %w", err)
		}
		// Reverse DESC results back into chronological ascending order.
		for i, j := 0, len(recent)-1; i < j; i, j = i+1, j-1 {
			recent[i], recent[j] = recent[j], recent[i]
		}
	}

	audit.RecentEvents = recent
	audit.EvidenceRefs = evidenceRefs
	return &audit, nil
}

type sqliteEvidenceReader struct {
	db       *sql.DB
	blobRoot string
}

func (r *sqliteEvidenceReader) ReadEvidence(ctx context.Context, digest string) (*mcp.EvidenceBlob, error) {
	var (
		blob        mcp.EvidenceBlob
		kind        sql.NullString
		mediaType   sql.NullString
		storageKind sql.NullString
		inlineBody  []byte
		blobPath    sql.NullString
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT evidence_id, kind, media_type, content_sha256, byte_count, storage_kind, inline_body, blob_path
		FROM evidence_objects
		WHERE evidence_id = ? OR content_sha256 = ?
		ORDER BY created_at DESC
		LIMIT 1
	`, digest, digest).Scan(
		&blob.ID, &kind, &mediaType, &blob.Digest, &blob.ByteCount, &storageKind, &inlineBody, &blobPath,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isMissingSQLiteTable(err) {
			return nil, mcp.ErrNotFound
		}
		return nil, fmt.Errorf("query evidence_objects %q: %w", digest, err)
	}
	blob.Kind = kind.String
	blob.MediaType = mediaType.String
	blob.Data = inlineBody

	if storageKind.String == string(evidence.StorageBlob) && strings.TrimSpace(blobPath.String) != "" {
		if _, statErr := os.Stat(r.blobRoot); statErr != nil {
			return nil, fmt.Errorf("evidence blob root %q unavailable: %w", r.blobRoot, statErr)
		}
		blobs, err := evidence.NewBlobStore(r.blobRoot)
		if err != nil {
			return nil, fmt.Errorf("open evidence blob store: %w", err)
		}
		data, err := blobs.Read(blobPath.String)
		if err != nil {
			return nil, fmt.Errorf("read evidence blob %q: %w", blob.ID, err)
		}
		blob.Data = data
	}

	return &blob, nil
}

type mcpEnvFlag []string

func (f *mcpEnvFlag) String() string { return strings.Join(*f, ",") }
func (f *mcpEnvFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

func resolveMCPConfigPath(project bool) (string, os.FileMode, error) {
	if project {
		wd, err := os.Getwd()
		if err != nil {
			return "", 0, fmt.Errorf("resolve project config: %w", err)
		}
		return filepath.Join(wd, ".buckley", "config.yaml"), 0o644, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", 0, fmt.Errorf("resolve user config: %w", err)
	}
	return filepath.Join(home, ".buckley", "config.yaml"), 0o600, nil
}

func readMCPYAMLMap(path string) (map[string]any, error) {
	root := map[string]any{}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return root, nil
		}
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return root, nil
	}
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if root == nil {
		root = map[string]any{}
	}
	return root, nil
}

func decodeMCPConfigFromMap(root map[string]any) (config.MCPConfig, error) {
	var cfg config.MCPConfig
	raw, ok := root["mcp"]
	if !ok || raw == nil {
		return cfg, nil
	}
	b, err := yaml.Marshal(raw)
	if err != nil {
		return cfg, fmt.Errorf("encode mcp section: %w", err)
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("decode mcp section: %w", err)
	}
	return cfg, nil
}

func writeYAMLAtomic(path string, root map[string]any, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := yaml.Marshal(root)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.yaml.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return fmt.Errorf("replace config %s: %w", path, err)
	}
	return nil
}

func runMCPList(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("mcp list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.Bool("project", false, "read ./.buckley/config.yaml instead of ~/.buckley/config.yaml")
	jsonOut := fs.Bool("json", false, "print machine-readable JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	path, _, err := resolveMCPConfigPath(*project)
	if err != nil {
		return err
	}
	root, err := readMCPYAMLMap(path)
	if err != nil {
		return err
	}
	mcpCfg, err := decodeMCPConfigFromMap(root)
	if err != nil {
		return err
	}
	if *jsonOut {
		payload := struct {
			ConfigPath string                   `json:"config_path"`
			Enabled    bool                     `json:"enabled"`
			Servers    []config.MCPServerConfig `json:"servers"`
		}{
			ConfigPath: path,
			Enabled:    mcpCfg.Enabled,
			Servers:    mcpCfg.Servers,
		}
		if payload.Servers == nil {
			payload.Servers = []config.MCPServerConfig{}
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(payload)
	}
	if len(mcpCfg.Servers) == 0 {
		fmt.Fprintf(stdout, "No MCP servers configured in %s\n", path)
		return nil
	}
	fmt.Fprintf(stdout, "MCP servers (%s, enabled=%t):\n", path, mcpCfg.Enabled)
	for _, s := range mcpCfg.Servers {
		fmt.Fprintf(stdout, "  %s  enabled=%t  command=%s", s.Name, s.Enabled, s.Command)
		if len(s.Args) > 0 {
			fmt.Fprintf(stdout, " %s", strings.Join(s.Args, " "))
		}
		fmt.Fprintln(stdout)
	}
	return nil
}

func runMCPAdd(args []string, stdout, stderr io.Writer) error {
	var beforeDash, cmdArgs []string
	dashIdx := -1
	for i, a := range args {
		if a == "--" {
			dashIdx = i
			break
		}
	}
	if dashIdx < 0 {
		return fmt.Errorf("usage: buckley mcp add <name> [--project] [--env K=V]... [--timeout 30s] [--disabled] -- <command> [args...]")
	}
	beforeDash = args[:dashIdx]
	cmdArgs = args[dashIdx+1:]
	if len(cmdArgs) == 0 || strings.TrimSpace(cmdArgs[0]) == "" {
		return fmt.Errorf("missing server command after '--'")
	}

	// Allow `<name>` before flags (e.g. `buckley mcp add fs --project -- npx ...`).
	var serverName string
	flagArgs := beforeDash
	if len(beforeDash) > 0 && !strings.HasPrefix(beforeDash[0], "-") {
		serverName = strings.TrimSpace(beforeDash[0])
		flagArgs = beforeDash[1:]
	}

	fs := flag.NewFlagSet("mcp add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.Bool("project", false, "write ./.buckley/config.yaml instead of ~/.buckley/config.yaml")
	timeoutStr := fs.String("timeout", "", "optional request timeout (e.g. 30s)")
	disabled := fs.Bool("disabled", false, "add server with enabled=false")
	var envs mcpEnvFlag
	fs.Var(&envs, "env", "environment variable K=V (repeatable)")
	if err := fs.Parse(flagArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if serverName == "" {
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: buckley mcp add <name> [--project] [--env K=V]... [--timeout 30s] [--disabled] -- <command> [args...]")
		}
		serverName = strings.TrimSpace(fs.Arg(0))
	} else if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if serverName == "" {
		return fmt.Errorf("server name is required")
	}

	var timeout time.Duration
	if strings.TrimSpace(*timeoutStr) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(*timeoutStr))
		if err != nil {
			return fmt.Errorf("invalid --timeout %q: %w", *timeoutStr, err)
		}
		timeout = d
	}

	envMap := map[string]string{}
	for _, kv := range envs {
		k, v, ok := strings.Cut(kv, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return fmt.Errorf("invalid --env %q: expected KEY=VALUE", kv)
		}
		envMap[k] = v
	}

	path, perm, err := resolveMCPConfigPath(*project)
	if err != nil {
		return err
	}
	root, err := readMCPYAMLMap(path)
	if err != nil {
		return err
	}
	mcpCfg, err := decodeMCPConfigFromMap(root)
	if err != nil {
		return err
	}

	entry := config.MCPServerConfig{
		Name:    serverName,
		Command: cmdArgs[0],
		Args:    cmdArgs[1:],
		Timeout: timeout,
		Enabled: !*disabled,
	}
	if len(envMap) > 0 {
		entry.Env = envMap
	}

	mcpCfg.Enabled = true
	replaced := false
	for i := range mcpCfg.Servers {
		if strings.TrimSpace(mcpCfg.Servers[i].Name) == serverName {
			mcpCfg.Servers[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		mcpCfg.Servers = append(mcpCfg.Servers, entry)
	}
	if err := mcpCfg.Validate(); err != nil {
		return fmt.Errorf("invalid mcp config: %w", err)
	}

	root["mcp"] = mcpCfg
	if err := writeYAMLAtomic(path, root, perm); err != nil {
		return err
	}
	verb := "Added"
	if replaced {
		verb = "Updated"
	}
	fmt.Fprintf(stdout, "%s MCP server %q in %s\n", verb, serverName, path)
	return nil
}

func runMCPRemove(args []string, stdout, stderr io.Writer) error {
	var serverName string
	flagArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		serverName = strings.TrimSpace(args[0])
		flagArgs = args[1:]
	}
	fs := flag.NewFlagSet("mcp remove", flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.Bool("project", false, "edit ./.buckley/config.yaml instead of ~/.buckley/config.yaml")
	if err := fs.Parse(flagArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if serverName == "" {
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: buckley mcp remove <name> [--project]")
		}
		serverName = strings.TrimSpace(fs.Arg(0))
	} else if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	path, perm, err := resolveMCPConfigPath(*project)
	if err != nil {
		return err
	}
	root, err := readMCPYAMLMap(path)
	if err != nil {
		return err
	}
	mcpCfg, err := decodeMCPConfigFromMap(root)
	if err != nil {
		return err
	}
	idx := -1
	for i := range mcpCfg.Servers {
		if strings.TrimSpace(mcpCfg.Servers[i].Name) == serverName {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("MCP server %q not found in %s", serverName, path)
	}
	mcpCfg.Servers = append(mcpCfg.Servers[:idx], mcpCfg.Servers[idx+1:]...)
	root["mcp"] = mcpCfg
	if err := writeYAMLAtomic(path, root, perm); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Removed MCP server %q from %s\n", serverName, path)
	return nil
}
