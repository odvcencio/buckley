package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/oklog/ulid/v2"

	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/scratch"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func isSwarmControlSubcommand(arg string) bool {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "profiles", "list", "status", "dashboard", "watch", "wait", "steer", "enrich", "redirect", "recall", "pause", "resume", "add", "abort", "plan", "diff", "scratch", "grant-scope":
		return true
	default:
		return false
	}
}

func runAgentSwarmControlSubcommand(subcmd string, args []string) error {
	if strings.EqualFold(strings.TrimSpace(subcmd), "profiles") {
		return runSwarmCtlProfilesTo(args, os.Stdout)
	}
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	sub := strings.ToLower(strings.TrimSpace(subcmd))
	switch sub {
	case "list":
		return runSwarmCtlList(workDir, args)
	case "status":
		return runSwarmCtlStatus(workDir, args)
	case "dashboard":
		return runSwarmCtlDashboard(workDir, args)
	case "watch":
		return runSwarmCtlWatch(workDir, args)
	case "wait":
		return runSwarmCtlWait(workDir, args)
	case "steer":
		return runSwarmCtlSteer(workDir, args)
	case "enrich":
		return runSwarmCtlEnrich(workDir, args)
	case "redirect":
		return runSwarmCtlRedirect(workDir, args)
	case "recall":
		return runSwarmCtlRecall(workDir, args)
	case "pause":
		return runSwarmCtlPause(workDir, args)
	case "resume":
		return runSwarmCtlResume(workDir, args)
	case "add":
		return runSwarmCtlAdd(workDir, args)
	case "abort":
		return runSwarmCtlAbort(workDir, args)
	case "plan":
		return runSwarmCtlPlan(workDir, args)
	case "diff":
		return runSwarmCtlDiff(workDir, args)
	case "scratch":
		return runSwarmCtlScratch(workDir, args)
	case "grant-scope":
		return runSwarmCtlGrantScope(workDir, args)
	default:
		return fmt.Errorf("unknown swarm subcommand %q", subcmd)
	}
}

func runSwarmCtlProfilesTo(args []string, stdout io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	fs := flag.NewFlagSet("agent swarm profiles", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("agent swarm profiles: %w", err)
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("usage: buckley agent swarm profiles [--json] [PROFILE]")
	}
	if fs.NArg() == 1 {
		name := fs.Arg(0)
		prof, ok := pkgeusocia.ResolveWorkerProfile(name)
		if !ok {
			return fmt.Errorf("unknown profile %q (valid: %s)", name, strings.Join(pkgeusocia.ValidWorkerProfileNames(), ", "))
		}
		if *jsonOut {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(prof)
		}
		fmt.Fprintf(stdout, "Profile: %s\n", prof.Name)
		if len(prof.Aliases) > 0 {
			fmt.Fprintf(stdout, "Aliases: %s\n", strings.Join(prof.Aliases, ", "))
		}
		fmt.Fprintf(stdout, "Category: %s\nWriteScope: %s\nDescription: %s\nAllowedTools (%d): %s\n",
			prof.Category, prof.WriteScope, prof.Description, len(prof.AllowedTools), strings.Join(prof.AllowedTools, ", "))
		if prof.DefaultGate {
			fmt.Fprintln(stdout, "DefaultGate: true")
		}
		if prof.DefaultEffort != "" {
			fmt.Fprintf(stdout, "DefaultEffort: %s\n", prof.DefaultEffort)
		}
		if prof.DefaultAutoContext {
			fmt.Fprintln(stdout, "DefaultAutoContext: true")
		}
		if prof.DefaultContextFoldToolCalls > 0 {
			fmt.Fprintf(stdout, "DefaultContextFoldToolCalls: %d\n", prof.DefaultContextFoldToolCalls)
		}
		if prof.DefaultOnScopeFault != "" {
			fmt.Fprintf(stdout, "DefaultOnScopeFault: %s\n", prof.DefaultOnScopeFault)
		}
		fmt.Fprintf(stdout, "Guidance: %s\n", prof.PromptGuidance)
		return nil
	}
	profiles := pkgeusocia.ListWorkerProfiles()
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(profiles)
	}
	fmt.Fprintf(stdout, "%-14s %-24s %-8s %-6s %s\n", "NAME", "ALIASES", "SCOPE", "TOOLS", "DESCRIPTION")
	for _, p := range profiles {
		aliases := "-"
		if len(p.Aliases) > 0 {
			aliases = strings.Join(p.Aliases, ",")
		}
		fmt.Fprintf(stdout, "%-14s %-24s %-8s %-6d %s\n", p.Name, aliases, p.WriteScope, len(p.AllowedTools), p.Description)
	}
	return nil
}

func extractOptionalSwarmID(args []string) (swarmID string, remaining []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return strings.TrimSpace(args[0]), args[1:]
	}
	return "", args
}

func parseCtlFlagSet(name string, args []string, configure func(fs *flag.FlagSet)) (string, error) {
	swarmID, rest := extractOptionalSwarmID(args)
	fs := flag.NewFlagSet("agent swarm "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var idFlag string
	fs.StringVar(&idFlag, "swarm-id", "", "swarm identifier")
	if configure != nil {
		configure(fs)
	}
	if err := fs.Parse(rest); err != nil {
		return "", fmt.Errorf("agent swarm %s: %w", name, err)
	}
	if idFlag != "" {
		swarmID = strings.TrimSpace(idFlag)
	} else if swarmID == "" && fs.NArg() > 0 && !strings.HasPrefix(fs.Arg(0), "-") {
		swarmID = strings.TrimSpace(fs.Arg(0))
	}
	return swarmID, nil
}

func encodeCtlJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func runSwarmCtlList(workDir string, args []string) error {
	fs := flag.NewFlagSet("agent swarm list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	allFlag := fs.Bool("all", false, "include finished swarms")
	jsonFlag := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("agent swarm list: %w", err)
	}
	items, err := builtin.ListSwarms(workDir, *allFlag)
	if err != nil {
		return err
	}
	for i := range items {
		if strings.EqualFold(strings.TrimSpace(items[i].State), "running") && items[i].PID > 0 && !swarmPIDAlive(items[i].PID) {
			items[i].State = "stale"
		}
	}
	if *jsonFlag || len(items) == 0 {
		if items == nil {
			items = []builtin.SwarmSummary{}
		}
		if *jsonFlag {
			return encodeCtlJSON(items)
		}
		fmt.Println("No active swarms.")
		return nil
	}
	for _, s := range items {
		pausedTag := ""
		if s.Paused {
			pausedTag = " [PAUSED]"
		}
		fmt.Printf("%s\t%s%s\tworkers=%d\tpid=%d\tupdated=%s\n", s.SwarmID, s.State, pausedTag, s.Workers, s.PID, s.UpdatedAt.Format(time.RFC3339))
	}
	return nil
}

func swarmSnapshotCostUSD(snap builtin.SwarmStateSnapshot) (float64, bool) {
	if snap.Cost != nil {
		if usd, known := swarmCostFromAny(snap.Cost); known || usd > 0 {
			return usd, known
		}
	}
	if usd, known := swarmCostFromAny(snap.Usage); known || usd > 0 {
		return usd, known
	}
	if snap.Cost != nil {
		return swarmCostFromAny(snap.Cost)
	}
	return swarmCostFromAny(snap.Usage)
}

func swarmSnapshotCostSuffix(snap builtin.SwarmStateSnapshot) string {
	usd, known := swarmSnapshotCostUSD(snap)
	if known || usd > 0 {
		return fmt.Sprintf(" cost=$%.6f", usd)
	}
	if len(snap.Workers) > 0 {
		return " cost=unknown"
	}
	return ""
}

func swarmWorkerCostSuffix(usage any) string {
	if usage == nil {
		return ""
	}
	usd, known := swarmCostFromAny(usage)
	if known || usd > 0 {
		return fmt.Sprintf(" cost=$%.6f", usd)
	}
	return " cost=unknown"
}

func runSwarmCtlStatus(workDir string, args []string) error {
	var jsonFlag bool
	swarmID, err := parseCtlFlagSet("status", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&jsonFlag, "json", false, "output JSON")
	})
	if err != nil {
		return err
	}
	dir, err := builtin.ResolveSwarmDir(workDir, swarmID)
	if err != nil {
		return err
	}
	snap, err := loadSwarmState(dir)
	if err != nil {
		return err
	}
	if jsonFlag {
		return encodeCtlJSON(snap)
	}
	fmt.Printf("Swarm %s: state=%s paused=%v workers=%d pid=%d%s\n", snap.SwarmID, snap.State, snap.Paused, len(snap.Workers), snap.PID, swarmSnapshotCostSuffix(snap))
	for _, w := range snap.Workers {
		label := w.ID
		if label == "" {
			label = fmt.Sprintf("#%d", w.Index)
		}
		extra := ""
		if w.GatePassed != nil {
			extra += fmt.Sprintf(" gate_passed=%v", *w.GatePassed)
		}
		if w.CommitSHA != "" {
			extra += fmt.Sprintf(" commit=%s", w.CommitSHA[:min(8, len(w.CommitSHA))])
		}
		if w.Error != "" {
			extra += fmt.Sprintf(" err=%q", w.Error)
		}
		if w.Usage != nil {
			extra += swarmWorkerCostSuffix(w.Usage)
		}
		fmt.Printf("  - %s\tstate=%s\tmodel=%s\tattempts=%d%s\n", label, w.State, w.Model, w.Attempts, extra)
	}
	return nil
}

func runSwarmCtlDashboard(workDir string, args []string) error {
	var (
		jsonFlag   bool
		eventLimit int
	)
	swarmID, err := parseCtlFlagSet("dashboard", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&jsonFlag, "json", false, "output JSON")
		fs.IntVar(&eventLimit, "events", 10, "maximum recent events to display")
	})
	if err != nil {
		return err
	}
	if eventLimit <= 0 {
		eventLimit = 10
	}
	dir, err := builtin.ResolveSwarmDir(workDir, swarmID)
	if err != nil {
		return err
	}
	snap, err := loadSwarmState(dir)
	if err != nil {
		return err
	}
	events, _, _ := builtin.TailSwarmEvents(filepath.Join(dir, "events.jsonl"), 0)
	if len(events) > eventLimit {
		events = events[len(events)-eventLimit:]
	}
	counts := map[string]int{
		"total":     len(snap.Workers),
		"completed": 0,
		"running":   0,
		"failed":    0,
		"pending":   0,
		"skipped":   0,
	}
	for _, w := range snap.Workers {
		switch strings.ToLower(strings.TrimSpace(w.State)) {
		case "completed":
			counts["completed"]++
		case "running", "retrying":
			counts["running"]++
		case "failed", "cancelled", "canceled":
			counts["failed"]++
		case "skipped":
			counts["skipped"]++
		default:
			counts["pending"]++
		}
	}
	if jsonFlag {
		return encodeCtlJSON(map[string]any{
			"state":   snap,
			"summary": counts,
			"events":  events,
		})
	}
	fmt.Printf("Dashboard: %s  state=%s  paused=%v  pid=%d%s\n", snap.SwarmID, snap.State, snap.Paused, snap.PID, swarmSnapshotCostSuffix(snap))
	fmt.Printf("Workers: total=%d completed=%d running=%d pending=%d failed=%d skipped=%d\n",
		counts["total"], counts["completed"], counts["running"], counts["pending"], counts["failed"], counts["skipped"])
	for _, w := range snap.Workers {
		label := w.ID
		if label == "" {
			label = fmt.Sprintf("#%d", w.Index)
		}
		costStr := ""
		if w.Usage != nil {
			costStr = swarmWorkerCostSuffix(w.Usage)
		}
		fmt.Printf("  %-24s state=%-10s attempts=%d model=%s%s\n", label, w.State, w.Attempts, w.Model, costStr)
	}
	if len(events) > 0 {
		fmt.Println("Recent Events:")
		for _, ev := range events {
			if ev.WorkerID != "" {
				fmt.Printf("  [%s] %s (%s): %s\n", ev.Timestamp, ev.Type, ev.WorkerID, ev.Message)
			} else {
				fmt.Printf("  [%s] %s: %s\n", ev.Timestamp, ev.Type, ev.Message)
			}
		}
	}
	return nil
}

func loadSwarmState(dir string) (builtin.SwarmStateSnapshot, error) {
	if cli, cerr := builtin.NewSwarmControlClient(dir); cerr == nil {
		if live, lerr := cli.Status(context.Background()); lerr == nil {
			return live, nil
		}
	}
	return builtin.ReadSwarmStateFile(filepath.Join(dir, "state.json"))
}

// Start the delay after each poll, including slow file reads. Each wait
// consumes the timer event or stops the timer on cancellation.
type swarmPoller struct {
	timer *time.Timer
}

func (p *swarmPoller) wait(ctx context.Context) error {
	const delay = 100 * time.Millisecond
	if p.timer == nil {
		p.timer = time.NewTimer(delay)
	} else {
		p.timer.Reset(delay)
	}
	select {
	case <-ctx.Done():
		p.timer.Stop()
		return ctx.Err()
	case <-p.timer.C:
		return nil
	}
}

func runSwarmCtlWatch(workDir string, args []string) error {
	var jsonFlag bool
	swarmID, err := parseCtlFlagSet("watch", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&jsonFlag, "json", false, "stream JSON lines")
	})
	if err != nil {
		return err
	}
	dir, err := builtin.ResolveSwarmDir(workDir, swarmID)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	eventsPath := filepath.Join(dir, "events.jsonl")
	statePath := filepath.Join(dir, "state.json")
	var offset int64
	var poll swarmPoller
	for {
		evs, nextOff, _ := builtin.TailSwarmEvents(eventsPath, offset)
		offset = nextOff
		for _, ev := range evs {
			if jsonFlag {
				_ = json.NewEncoder(os.Stdout).Encode(ev)
			} else if ev.WorkerID != "" {
				fmt.Printf("[%s] %s (%s): %s\n", ev.Timestamp, ev.Type, ev.WorkerID, ev.Message)
			} else {
				fmt.Printf("[%s] %s: %s\n", ev.Timestamp, ev.Type, ev.Message)
			}
			if ev.Type == "swarm.completed" || ev.Type == "swarm.aborted" {
				return nil
			}
		}
		if snap, serr := builtin.ReadSwarmStateFile(statePath); serr == nil {
			if snap.State == "completed" || snap.State == "failed" || snap.State == "aborted" {
				// Final tail flush.
				more, _, _ := builtin.TailSwarmEvents(eventsPath, offset)
				for _, ev := range more {
					if jsonFlag {
						_ = json.NewEncoder(os.Stdout).Encode(ev)
					} else {
						fmt.Printf("[%s] %s (%s): %s\n", ev.Timestamp, ev.Type, ev.WorkerID, ev.Message)
					}
				}
				return nil
			}
		}
		if err := poll.wait(ctx); err != nil {
			return err
		}
	}
}

func runSwarmCtlWait(workDir string, args []string) error {
	var until string
	var timeoutSec int
	swarmID, err := parseCtlFlagSet("wait", args, func(fs *flag.FlagSet) {
		fs.StringVar(&until, "until", "", "comma-separated events to wait for")
		fs.IntVar(&timeoutSec, "timeout", 0, "wait timeout in seconds")
	})
	if err != nil {
		return err
	}
	dir, err := builtin.ResolveSwarmDir(workDir, swarmID)
	if err != nil {
		return err
	}
	ctx := context.Background()
	var cancel context.CancelFunc
	if timeoutSec > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	} else {
		ctx, cancel = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	}
	defer cancel()

	if strings.TrimSpace(until) != "" {
		events := splitSwarmCSV(until)
		if len(events) == 0 {
			return fmt.Errorf("agent swarm wait: --until requires at least one event")
		}
		cli, _, cerr := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
		if cerr != nil {
			return cerr
		}
		res, werr := cli.WaitUntil(ctx, events)
		if werr != nil {
			return werr
		}
		if err := encodeCtlJSON(res); err != nil {
			return err
		}
		if !res.Matched && res.Snapshot.State != "completed" {
			if res.Snapshot.Error != "" {
				return fmt.Errorf("swarm %s %s: %s", res.Snapshot.SwarmID, res.Snapshot.State, res.Snapshot.Error)
			}
			return fmt.Errorf("swarm %s %s", res.Snapshot.SwarmID, res.Snapshot.State)
		}
		return nil
	}
	statePath := filepath.Join(dir, "state.json")
	resultPath := filepath.Join(dir, "result.json")
	var poll swarmPoller
	for {
		snap, serr := builtin.ReadSwarmStateFile(statePath)
		if serr == nil && (snap.State == "completed" || snap.State == "failed" || snap.State == "aborted") {
			if rawResult, rerr := os.ReadFile(resultPath); rerr == nil && len(strings.TrimSpace(string(rawResult))) > 0 {
				_, _ = os.Stdout.Write(rawResult)
				if !strings.HasSuffix(string(rawResult), "\n") {
					fmt.Println()
				}
			} else {
				_ = encodeCtlJSON(snap)
			}
			if snap.State != "completed" || snap.Error != "" {
				if snap.Error != "" {
					return fmt.Errorf("swarm %s %s: %s", snap.SwarmID, snap.State, snap.Error)
				}
				return fmt.Errorf("swarm %s %s", snap.SwarmID, snap.State)
			}
			return nil
		}
		if err := poll.wait(ctx); err != nil {
			return err
		}
	}
}

func splitSwarmCSV(value string) []string {
	var out []string
	for _, item := range strings.Split(value, ",") {
		if s := strings.TrimSpace(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func runSwarmCtlDiff(workDir string, args []string) error {
	var worker string
	swarmID, err := parseCtlFlagSet("diff", args, func(fs *flag.FlagSet) {
		fs.StringVar(&worker, "worker", "", "worker id (omit for combined diff)")
	})
	if err != nil {
		return err
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	res, err := cli.Diff(context.Background(), strings.TrimSpace(worker))
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlScratch(workDir string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: buckley agent swarm scratch (put|query) [flags]")
	}
	rest := args
	prefix := ""
	if len(args) > 1 && !strings.HasPrefix(args[0], "-") && (strings.EqualFold(args[1], "put") || strings.EqualFold(args[1], "query")) {
		prefix = args[0]
		rest = args[1:]
	}
	action := strings.ToLower(strings.TrimSpace(rest[0]))
	subArgs := rest[1:]
	if prefix != "" {
		subArgs = append([]string{prefix}, subArgs...)
	}
	switch action {
	case "put":
		return runSwarmCtlScratchPut(workDir, subArgs)
	case "query":
		return runSwarmCtlScratchQuery(workDir, subArgs)
	default:
		return fmt.Errorf("agent swarm scratch: unknown action %q (want put or query)", rest[0])
	}
}

func runSwarmCtlScratchPut(workDir string, args []string) error {
	var text, kind, symbol, file string
	swarmID, err := parseCtlFlagSet("scratch put", args, func(fs *flag.FlagSet) {
		fs.StringVar(&text, "text", "", "scratch note text")
		fs.StringVar(&kind, "kind", "", "scratch entry kind")
		fs.StringVar(&symbol, "symbol", "", "associated symbol")
		fs.StringVar(&file, "file", "", "associated file")
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("agent swarm scratch put: --text is required")
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	entry := scratch.Entry{Kind: strings.TrimSpace(kind), Symbol: strings.TrimSpace(symbol), File: strings.TrimSpace(file), Text: text}
	res, err := cli.ScratchPut(context.Background(), entry)
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlScratchQuery(workDir string, args []string) error {
	var query, kind, symbol, file string
	var limit int
	var lexicalOnly bool
	swarmID, err := parseCtlFlagSet("scratch query", args, func(fs *flag.FlagSet) {
		fs.StringVar(&query, "query", "", "scratch search query")
		fs.StringVar(&kind, "kind", "", "scratch entry kind")
		fs.StringVar(&symbol, "symbol", "", "associated symbol")
		fs.StringVar(&file, "file", "", "associated file")
		fs.IntVar(&limit, "limit", 0, "maximum hits")
		fs.BoolVar(&lexicalOnly, "lexical-only", false, "lexical search only")
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(query) == "" {
		return fmt.Errorf("agent swarm scratch query: --query is required")
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	opts := scratch.QueryOptions{Query: query, Kind: strings.TrimSpace(kind), Symbol: strings.TrimSpace(symbol), File: strings.TrimSpace(file), Limit: limit, LexicalOnly: lexicalOnly}
	res, err := cli.ScratchQuery(context.Background(), opts)
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlGrantScope(workDir string, args []string) error {
	var target, resourcesCSV, message string
	swarmID, err := parseCtlFlagSet("grant-scope", args, func(fs *flag.FlagSet) {
		fs.StringVar(&target, "target", "", "worker target")
		fs.StringVar(&resourcesCSV, "resources", "", "comma-separated resources")
		fs.StringVar(&message, "message", "", "grant message")
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(target) == "" {
		return fmt.Errorf("agent swarm grant-scope: --target is required")
	}
	resources := splitSwarmCSV(resourcesCSV)
	if len(resources) == 0 {
		return fmt.Errorf("agent swarm grant-scope: --resources is required")
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	res, err := cli.GrantScope(context.Background(), builtin.SwarmGrantScopeRequest{
		Target:    strings.TrimSpace(target),
		Resources: resources,
		Message:   message,
	})
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlSteer(workDir string, args []string) error {
	var target, message string
	swarmID, err := parseCtlFlagSet("steer", args, func(fs *flag.FlagSet) {
		fs.StringVar(&target, "target", "", "worker target")
		fs.StringVar(&message, "message", "", "steering message")
	})
	if err != nil {
		return err
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	res, err := cli.Steer(context.Background(), builtin.SwarmSteerRequest{Target: target, Message: message})
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlEnrich(workDir string, args []string) error {
	var target, message string
	var files []string
	var rehydrate bool
	swarmID, err := parseCtlFlagSet("enrich", args, func(fs *flag.FlagSet) {
		fs.StringVar(&target, "target", "", "worker target")
		fs.StringVar(&message, "message", "", "enrichment note")
		fs.Func("file", "workspace file or path:start-end (repeatable)", func(v string) error {
			files = append(files, v)
			return nil
		})
		fs.BoolVar(&rehydrate, "rehydrate", false, "refresh Canopy hydration")
	})
	if err != nil {
		return err
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	res, err := cli.Enrich(context.Background(), builtin.SwarmEnrichRequest{
		Target:    target,
		Message:   message,
		Files:     files,
		Rehydrate: rehydrate,
	})
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlRedirect(workDir string, args []string) error {
	var target, task, model, resourcesCSV, verifyCmd string
	var maxReq int
	var restart bool
	hasMaxReq := false
	swarmID, err := parseCtlFlagSet("redirect", args, func(fs *flag.FlagSet) {
		fs.StringVar(&target, "target", "", "worker target")
		fs.StringVar(&task, "task", "", "updated initial_task")
		fs.StringVar(&model, "model", "", "updated model")
		fs.StringVar(&resourcesCSV, "resources", "", "comma-separated resources")
		fs.StringVar(&verifyCmd, "verification-command", "", "updated verification command")
		fs.Func("max-model-requests", "updated max_model_requests", func(v string) error {
			var n int
			if _, perr := fmt.Sscanf(v, "%d", &n); perr != nil || n < 0 {
				return fmt.Errorf("invalid max-model-requests %q", v)
			}
			maxReq = n
			hasMaxReq = true
			return nil
		})
		fs.BoolVar(&restart, "restart", false, "cancel/discard and relaunch running or finished target")
	})
	if err != nil {
		return err
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	var resources []string
	if strings.TrimSpace(resourcesCSV) != "" {
		for _, item := range strings.Split(resourcesCSV, ",") {
			if s := strings.TrimSpace(item); s != "" {
				resources = append(resources, s)
			}
		}
	}
	var maxPtr *int
	if hasMaxReq {
		maxPtr = &maxReq
	}
	res, err := cli.Redirect(context.Background(), builtin.SwarmRedirectRequest{
		Target:              target,
		Task:                task,
		Model:               model,
		Resources:           resources,
		VerificationCommand: verifyCmd,
		MaxModelRequests:    maxPtr,
		Restart:             restart,
	})
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlRecall(workDir string, args []string) error {
	var target, reason string
	var requeue, noCascade bool
	swarmID, err := parseCtlFlagSet("recall", args, func(fs *flag.FlagSet) {
		fs.StringVar(&target, "target", "", "worker target")
		fs.StringVar(&reason, "reason", "", "recall reason")
		fs.BoolVar(&requeue, "requeue", false, "requeue worker cleanly instead of failing dependents")
		fs.BoolVar(&noCascade, "no-cascade", false, "do not cascade skips to dependents")
	})
	if err != nil {
		return err
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	res, err := cli.Recall(context.Background(), builtin.SwarmRecallRequest{
		Target:    target,
		Reason:    reason,
		Requeue:   requeue,
		NoCascade: noCascade,
	})
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlPause(workDir string, args []string) error {
	var reason string
	swarmID, err := parseCtlFlagSet("pause", args, func(fs *flag.FlagSet) {
		fs.StringVar(&reason, "reason", "", "pause reason")
	})
	if err != nil {
		return err
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	res, err := cli.Pause(context.Background(), builtin.SwarmPauseRequest{Reason: reason})
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlResume(workDir string, args []string) error {
	swarmID, err := parseCtlFlagSet("resume", args, nil)
	if err != nil {
		return err
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	res, err := cli.Resume(context.Background())
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlAdd(workDir string, args []string) error {
	var filePath, id, task, dependsCSV, resourcesCSV, model, role, verifyCmd string
	var maxReq int
	swarmID, err := parseCtlFlagSet("add", args, func(fs *flag.FlagSet) {
		fs.StringVar(&filePath, "file", "", "Eusocia (.eus) worker definition file")
		fs.StringVar(&id, "id", "", "worker id")
		fs.StringVar(&task, "task", "", "worker initial_task")
		fs.StringVar(&dependsCSV, "depends-on", "", "comma-separated dependency ids")
		fs.StringVar(&resourcesCSV, "resources", "", "comma-separated resources")
		fs.StringVar(&model, "model", "", "worker model")
		fs.StringVar(&role, "role", "", "worker role: worker, scout, review, repair")
		fs.StringVar(&verifyCmd, "verification-command", "", "verification command")
		fs.IntVar(&maxReq, "max-model-requests", 0, "max model requests")
	})
	if err != nil {
		return err
	}
	var workers []map[string]any
	if strings.TrimSpace(filePath) != "" {
		raw, rerr := os.ReadFile(filePath)
		if rerr != nil {
			return fmt.Errorf("read worker file %q: %w", filePath, rerr)
		}
		compiled, _, _, cerr := pkgeusocia.CompileWorkers(filePath, raw, pkgeusocia.CompileOptions{
			CheckClaims: true,
			WorkDir:     workDir,
		})
		if cerr != nil {
			return fmt.Errorf("compile worker file %q: %w", filePath, cerr)
		}
		workers = compiled
	} else {
		if strings.TrimSpace(task) == "" {
			return fmt.Errorf("agent swarm add requires --file or --task")
		}
		w := map[string]any{"initial_task": task}
		if strings.TrimSpace(id) != "" {
			w["id"] = strings.TrimSpace(id)
		}
		if strings.TrimSpace(model) != "" {
			w["model"] = strings.TrimSpace(model)
		}
		if strings.TrimSpace(role) != "" {
			w["role"] = strings.TrimSpace(role)
		}
		if strings.TrimSpace(verifyCmd) != "" {
			w["verification_command"] = strings.TrimSpace(verifyCmd)
		}
		if maxReq > 0 {
			w["max_model_requests"] = maxReq
		}
		if strings.TrimSpace(dependsCSV) != "" {
			var deps []string
			for _, d := range strings.Split(dependsCSV, ",") {
				if s := strings.TrimSpace(d); s != "" {
					deps = append(deps, s)
				}
			}
			w["depends_on"] = deps
		}
		if strings.TrimSpace(resourcesCSV) != "" {
			var ress []string
			for _, r := range strings.Split(resourcesCSV, ",") {
				if s := strings.TrimSpace(r); s != "" {
					ress = append(ress, s)
				}
			}
			w["resources"] = ress
		}
		workers = []map[string]any{w}
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	res, err := cli.Add(context.Background(), builtin.SwarmAddRequest{Workers: workers})
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlAbort(workDir string, args []string) error {
	var reason string
	swarmID, err := parseCtlFlagSet("abort", args, func(fs *flag.FlagSet) {
		fs.StringVar(&reason, "reason", "", "abort reason")
	})
	if err != nil {
		return err
	}
	cli, _, err := builtin.NewSwarmControlClientForSwarm(workDir, swarmID)
	if err != nil {
		return err
	}
	res, err := cli.Abort(context.Background(), builtin.SwarmAbortRequest{Reason: reason})
	if err != nil {
		return err
	}
	return encodeCtlJSON(res)
}

func runSwarmCtlPlan(workDir string, args []string) error {
	fs := flag.NewFlagSet("agent swarm plan", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dirFlag := fs.String("dir", workDir, "workspace directory to plan")
	targetsCSV := fs.String("targets", "", "comma-separated target files/directories")
	goal := fs.String("goal", "", "goal description")
	model := fs.String("model", "", "worker model")
	effort := fs.String("effort", "", "reasoning effort level (for example off, minimal, low, medium, high)")
	profileFlag := fs.String("profile", "", "worker profile (for example recon, planner, implementer, tester, auditor)")
	isolation := fs.String("isolation", "", "worker workspace isolation mode (none, shared, overlay, cell, vm)")
	maxConc := fs.Int("max-concurrency", 0, "max concurrency (1..8)")
	maxFiles := fs.Int("max-files-per-worker", 0, "max files per worker (default 3)")
	maxEntities := fs.Int("max-entities", 0, "max entity slices per worker (default 3)")
	fileSlices := fs.Bool("file-slices", false, "plan whole-file slices instead of entity-level ::decl slices")
	noAutoVerify := fs.Bool("no-auto-verify", false, "omit automatic verification commands")
	var outPath string
	fs.StringVar(&outPath, "output", "", "write planned .eus output to FILE")
	fs.StringVar(&outPath, "o", "", "write planned .eus output to FILE")
	execute := fs.Bool("execute", false, "execute the generated plan immediately")
	compact := fs.Bool("compact", false, "compact result JSON when using --execute")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("agent swarm plan: %w", err)
	}
	var targets []string
	for _, part := range strings.Split(*targetsCSV, ",") {
		if s := strings.TrimSpace(part); s != "" {
			targets = append(targets, s)
		}
	}
	targets = append(targets, fs.Args()...)
	if len(targets) == 0 {
		return fmt.Errorf("agent swarm plan requires --targets or positional paths")
	}
	autoVerify := !*noAutoVerify
	resolvedProfile := ""
	if strings.TrimSpace(*profileFlag) != "" {
		prof, ok := pkgeusocia.ResolveWorkerProfile(*profileFlag)
		if !ok {
			return fmt.Errorf("agent swarm plan: unknown --profile %q (valid: %s)", *profileFlag, strings.Join(pkgeusocia.ValidWorkerProfileNames(), ", "))
		}
		resolvedProfile = prof.Name
		if prof.WriteScope == pkgeusocia.ProfileWriteNone && prof.Name != "verifier" && prof.Name != "debugger" {
			autoVerify = false
		}
	}
	opts := overlay.PlanOptions{
		Model:                *model,
		Effort:               *effort,
		Profile:              resolvedProfile,
		Isolation:            *isolation,
		MaxConcurrency:       *maxConc,
		MaxFilesPerWorker:    *maxFiles,
		MaxEntitiesPerWorker: *maxEntities,
		AutoVerify:           autoVerify,
	}
	var (
		plan overlay.SwarmPlan
		err  error
	)
	if *fileSlices {
		plan, err = overlay.PlanSwarmDAG(*dirFlag, *goal, targets, opts)
	} else {
		plan, err = overlay.PlanEntitySlices(*dirFlag, *goal, targets, opts)
	}
	if err != nil {
		return err
	}
	if resolvedProfile != "" {
		if prof, ok := pkgeusocia.ResolveWorkerProfile(resolvedProfile); ok && prof.WriteScope == pkgeusocia.ProfileWriteNone {
			plan.Overlay = false
		}
	}
	eusBytes, err := pkgeusocia.RenderPlanEUS(plan)
	if err != nil {
		return err
	}
	if !*execute {
		if strings.TrimSpace(outPath) != "" {
			return os.WriteFile(outPath, eusBytes, 0o644)
		}
		_, err = os.Stdout.Write(eusBytes)
		return err
	}
	params, compiled, err := compileSwarmRequest("plan.eus", eusBytes, false, *dirFlag, nil)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stores, closeStores, err := openGoalStores()
	if err != nil {
		return fmt.Errorf("swarm storage failure: %w", err)
	}
	defer closeStores()
	started := time.Now()
	result, execErr := executeLocalSwarmParams(ctx, *dirFlag, stores, params)
	finished := time.Now()
	if compiled != nil && compiled.IR != nil {
		if hErr := recordSwarmEusociaHistory(*dirFlag, outPath, compiled.IR, result, execErr, started, finished); hErr != nil {
			fmt.Fprintf(os.Stderr, "warning: record eusocia history: %v\n", hErr)
		}
	}
	return emitSwarmResult(result, *compact, execErr)
}

func launchDetachedSwarm(workDir, swarmID string, params map[string]any, compact bool) error {
	if strings.TrimSpace(swarmID) == "" {
		swarmID = "swarm_" + strings.ToLower(ulid.Make().String()[:12])
	}
	params["swarm_id"] = swarmID

	controlDir, err := builtin.SwarmControlDir(workDir, swarmID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(controlDir, 0o700); err != nil {
		return fmt.Errorf("create detached control dir: %w", err)
	}
	reqBytes, err := pkgeusocia.RenderSwarmEUS(swarmID, params)
	if err != nil {
		return fmt.Errorf("render detached request: %w", err)
	}
	reqPath := filepath.Join(controlDir, "request.eus")
	if err := os.WriteFile(reqPath, reqBytes, 0o600); err != nil {
		return fmt.Errorf("write detached request: %w", err)
	}

	resultPath := filepath.Join(controlDir, "result.json")
	stderrPath := filepath.Join(controlDir, "stderr.log")
	statePath := filepath.Join(controlDir, "state.json")
	eventsPath := filepath.Join(controlDir, "events.jsonl")

	outFile, err := os.OpenFile(resultPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("open detached result file: %w", err)
	}
	errFile, err := os.OpenFile(stderrPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		_ = outFile.Close()
		return fmt.Errorf("open detached stderr file: %w", err)
	}

	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		exe = os.Args[0]
	}
	childArgs := []string{"agent", "swarm", "--detached-child", "--file", reqPath}
	if compact {
		childArgs = append(childArgs, "--compact")
	}
	cmd := exec.Command(exe, childArgs...)
	cmd.Dir = workDir
	cmd.Stdout = outFile
	cmd.Stderr = errFile
	configureDetachedSwarmCmd(cmd)
	if err := cmd.Start(); err != nil {
		_ = outFile.Close()
		_ = errFile.Close()
		return fmt.Errorf("start detached swarm: %w", err)
	}
	_ = outFile.Close()
	_ = errFile.Close()

	childDone := make(chan error, 1)
	go func() {
		childDone <- cmd.Wait()
	}()

	deadline := time.Now().Add(5 * time.Second)
	var snap builtin.SwarmStateSnapshot
	ready := false
	for time.Now().Before(deadline) {
		if s, serr := builtin.ReadSwarmStateFile(statePath); serr == nil && s.SwarmID == swarmID {
			snap = s
			ready = true
			break
		}
		select {
		case werr := <-childDone:
			stderrBytes, _ := os.ReadFile(stderrPath)
			return fmt.Errorf("detached swarm exited before initialization (%v): %s", werr, strings.TrimSpace(string(stderrBytes)))
		case <-time.After(25 * time.Millisecond):
		}
	}
	if !ready {
		return fmt.Errorf("detached swarm %s did not initialize state.json within 5s", swarmID)
	}
	return encodeCtlJSON(map[string]any{
		"swarm_id":    swarmID,
		"pid":         cmd.Process.Pid,
		"control_dir": controlDir,
		"socket":      snap.SocketPath,
		"state_path":  statePath,
		"events_path": eventsPath,
		"result_path": resultPath,
		"stderr_path": stderrPath,
	})
}
