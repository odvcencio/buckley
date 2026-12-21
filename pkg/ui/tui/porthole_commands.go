package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func (c *Controller) handleArbiterCommand(args []string) {
	eng := c.rulesEngine
	if eng == nil {
		c.app.AddMessage("Arbiter rules engine is unavailable in this session.", "system")
		return
	}
	sub := ""
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch sub {
	case "domains":
		statuses := eng.DomainStatuses()
		var b strings.Builder
		fmt.Fprintf(&b, "Arbiter domains (%d):\n", len(statuses))
		for _, st := range statuses {
			fmt.Fprintf(&b, "  - %s [%s] (%d facts)\n", st.Domain, st.Source, st.FactCount)
		}
		c.app.AddMessage(strings.TrimSpace(b.String()), "system")
	case "eval":
		if len(args) < 3 {
			c.app.AddMessage("Usage: /arbiter eval <domain> <facts-json>", "system")
			return
		}
		domain := strings.TrimSpace(args[1])
		factsRaw := strings.Join(args[2:], " ")
		var facts map[string]any
		if err := json.Unmarshal([]byte(factsRaw), &facts); err != nil {
			c.app.AddMessage("Invalid JSON facts: "+err.Error(), "system")
			return
		}
		c.app.AddMessage(formatArbiterEval(eng, domain, facts), "system")
	case "", "audit":
		domainFilter := ""
		if sub == "audit" && len(args) > 1 {
			domainFilter = strings.TrimSpace(args[1])
		}
		c.app.AddMessage(formatArbiterSummary(eng, domainFilter), "system")
	default:
		c.app.AddMessage("Usage: /arbiter [domains | audit [domain] | eval <domain> <facts-json>]", "system")
	}
}

func formatArbiterSummary(eng *rules.Engine, domainFilter string) string {
	statuses := eng.DomainStatuses()
	overrides := 0
	for _, st := range statuses {
		if st.Source == "override" {
			overrides++
		}
	}
	auditPath := strings.TrimSpace(os.Getenv("BUCKLEY_ARBITER_AUDIT_LOG"))
	if auditPath == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			auditPath = filepath.Join(home, ".buckley", "arbiter-audit.jsonl")
		}
	}
	events := rules.ReadAuditEvents(auditPath, 40)
	var b strings.Builder
	fmt.Fprintf(&b, "Arbiter: %d domains loaded (%d overrides)\n", len(statuses), overrides)
	shown := 0
	for _, ev := range events {
		if domainFilter != "" && ev.Domain != domainFilter {
			continue
		}
		decision := ev.Rule
		if decision == "" {
			decision = ev.Strategy
		}
		outcome := ev.Action
		if outcome == "" {
			outcome = ev.Outcome
		}
		if outcome == "" {
			outcome = ev.Selected
		}
		fmt.Fprintf(&b, "  %s  %s  %s -> %s (%d µs)\n", ev.Timestamp.UTC().Format("15:04:05"), ev.Domain, decision, outcome, ev.DurationUS)
		shown++
		if shown >= 10 {
			break
		}
	}
	if shown == 0 {
		b.WriteString("  (no recent fired audit events)")
	}
	return strings.TrimSpace(b.String())
}

func formatArbiterEval(eng *rules.Engine, domain string, facts map[string]any) string {
	isStrat := false
	found := false
	for _, st := range eng.DomainStatuses() {
		if st.Domain == domain {
			found = true
			isStrat = st.HasStrats && !st.HasRules
			break
		}
	}
	if !found {
		return fmt.Sprintf("Unknown Arbiter domain %q", domain)
	}
	start := time.Now()
	if isStrat {
		res, err := eng.EvalStrategy(domain, domain, facts)
		dur := time.Since(start).Microseconds()
		if err != nil {
			return "Eval failed: " + err.Error()
		}
		return fmt.Sprintf("%s strategy outcome=%q selected=%q (%d µs)", domain, res.Outcome, res.Selected, dur)
	}
	matched, err := rules.EvalMap(eng, domain, facts)
	dur := time.Since(start).Microseconds()
	if err != nil {
		return "Eval failed: " + err.Error()
	}
	if len(matched) == 0 {
		return fmt.Sprintf("No rules matched in %s (%d µs)", domain, dur)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s matched %d rule(s) (%d µs):\n", domain, len(matched), dur)
	for _, m := range matched {
		fmt.Fprintf(&b, "  - %s -> %s (priority %d)\n", m.Name, m.Action, m.Priority)
	}
	return strings.TrimSpace(b.String())
}

func (c *Controller) handleFleetCommand() {
	host, _ := os.Hostname()
	if strings.TrimSpace(host) == "" {
		host = "localhost"
	}
	root := c.workDir
	if root == "" {
		root = "."
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	caps, err := overlay.ProbeCellCapabilities(ctx, root)
	iso := "unknown"
	if err == nil {
		iso = fmt.Sprintf("%s · tier %d (Landlock %v/%d, KVM %v, OverlayFS %v)", caps.Backend, caps.MaxTier, caps.Landlock, caps.LandlockABI, caps.KVM, caps.OverlayFS)
	}
	swarms, _ := builtin.ListAllSwarms(20)
	active := 0
	totalWorkers := 0
	for _, sw := range swarms {
		if sw.State == "running" || sw.State == "starting" || sw.State == "paused" {
			active++
		}
		totalWorkers += sw.Workers
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Fleet status\n")
	fmt.Fprintf(&b, "  LOCAL %s: %s\n", host, iso)
	fmt.Fprintf(&b, "  Swarms: %d active / %d recent (%d workers)\n", active, len(swarms), totalWorkers)
	if remotes := strings.TrimSpace(os.Getenv("BUCKLEY_REMOTE_INSTANCES")); remotes != "" {
		fmt.Fprintf(&b, "  Remotes: %s\n", remotes)
	}
	if peers := strings.TrimSpace(os.Getenv("BUCKLEY_SWARM_PEERS")); peers != "" {
		fmt.Fprintf(&b, "  Tailnet peers: %s\n", peers)
	}
	c.app.AddMessage(strings.TrimSpace(b.String()), "system")
}

func formatSwarmListDirect(limit int) string {
	items, err := builtin.ListAllSwarms(limit)
	if err != nil {
		return "Failed to list swarms: " + err.Error()
	}
	if len(items) == 0 {
		return "No swarms found."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Swarms (%d):\n", len(items))
	for _, sw := range items {
		fmt.Fprintf(&b, "  - %s [%s] %d worker(s) · %s\n", sw.SwarmID, sw.State, sw.Workers, sw.WorkDir)
	}
	return strings.TrimSpace(b.String())
}

func formatSwarmInspectDirect(swarmID string) string {
	items, err := builtin.ListAllSwarms(200)
	if err != nil {
		return "Failed to list swarms: " + err.Error()
	}
	dir := ""
	for _, sw := range items {
		if sw.SwarmID == swarmID {
			dir = sw.ControlDir
			break
		}
	}
	if dir == "" {
		return fmt.Sprintf("Swarm %q not found.", swarmID)
	}
	snap, err := builtin.InspectSwarm(dir)
	if err != nil {
		return "Failed to inspect swarm: " + err.Error()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Swarm %s [%s] · %d worker(s) · %.1f%% cache · $%.4f\n", snap.SwarmID, snap.State, len(snap.Workers), snap.CacheHitRate*100, snap.TotalCostUSD)
	for _, w := range snap.Workers {
		fmt.Fprintf(&b, "  - %s [%s] %s · %d req / %d tools · %.1f%% cache · $%.4f\n", w.ID, w.State, w.Model, w.Usage.ModelRequests, w.Usage.ToolCalls, w.CacheHitRate*100, w.CostUSD)
	}
	if len(snap.Faults) > 0 {
		fmt.Fprintf(&b, "Faults (%d):\n", len(snap.Faults))
		for _, f := range snap.Faults {
			fmt.Fprintf(&b, "  - %s (%s): %s\n", f.WorkerID, f.Kind, f.Reason)
		}
	}
	return strings.TrimSpace(b.String())
}
