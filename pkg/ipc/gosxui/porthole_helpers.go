package gosxui

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"m31labs.dev/gosx"
	"m31labs.dev/gosx/server"
)

func portholeKPI(className, label, value, caption string) gosx.Node {
	return gosx.El("div", cls(className),
		gosx.El("span", cls("kpi-label"), gosx.Text(label)),
		gosx.El("strong", cls("kpi-value tabular"), gosx.Text(value)),
		gosx.El("span", cls("muted tiny"), gosx.Text(caption)),
	)
}

func warnKPIClass(warn bool) string {
	if warn {
		return "kpi-card kpi-warn"
	}
	return "kpi-card"
}

func shortTimestamp(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "-"
	}
	s = strings.TrimSuffix(s, " UTC")
	s = strings.Replace(s, "T", " ", 1)
	if idx := strings.IndexByte(s, '.'); idx > 0 {
		s = s[:idx]
	}
	s = strings.TrimSuffix(s, "Z")
	if len(s) > 19 {
		s = s[:19]
	}
	return s
}

func truncateText(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

func renderSystemPulse(pulse SystemPulseView) gosx.Node {
	isoLabel := "unknown"
	if pulse.IsolationBackend != "" {
		isoLabel = fmt.Sprintf("%s · tier %d", pulse.IsolationBackend, pulse.IsolationTier)
		if pulse.Landlock {
			isoLabel += fmt.Sprintf(" · Landlock %d", pulse.LandlockABI)
		}
	}
	mcpEnabled := 0
	for _, s := range pulse.MCPServers {
		if s.Enabled {
			mcpEnabled++
		}
	}
	return gosx.El("div", cls("system-pulse"),
		pulseRow("Host", firstNonEmpty(pulse.Hostname, "localhost")),
		pulseRow("Isolation", isoLabel),
		pulseRow("Swarms", fmt.Sprintf("%d active / %d total", pulse.ActiveSwarms, pulse.TotalSwarms)),
		pulseRow("Pipelines", fmt.Sprintf("%d .eus", pulse.PipelineCount)),
		pulseRow("Arbiter", fmt.Sprintf("%d domains / %d fired", pulse.ArbiterDomains, pulse.ArbiterFired)),
		pulseRow("MCP servers", fmt.Sprintf("%d enabled / %d total", mcpEnabled, len(pulse.MCPServers))),
	)
}

func pulseRow(label, value string) gosx.Node {
	return gosx.El("div", cls("pulse-row"),
		gosx.El("span", cls("muted tiny"), gosx.Text(label)),
		gosx.El("span", cls("tiny tabular truncate"), gosx.Text(value)),
	)
}

func renderTopbarFleetPill(pulse SystemPulseView) (gosx.Node, bool) {
	if len(pulse.Instances) == 0 && pulse.Hostname == "" {
		return gosx.Text(""), false
	}
	localName := firstNonEmpty(pulse.Hostname, "localhost")
	var remote *InstanceView
	for i := range pulse.Instances {
		inst := &pulse.Instances[i]
		if inst.Kind == "local" && inst.Name != "" {
			localName = inst.Name
		} else if remote == nil && inst.Kind != "local" {
			remote = inst
		}
	}
	localLabel := "Local: " + localName
	if pulse.IsolationBackend != "" {
		localLabel += fmt.Sprintf(" · Tier %d", pulse.IsolationTier)
	}
	parts := []gosx.Node{
		gosx.El("span", gosx.Attrs(gosx.Attr("class", "host-dot host-dot-local"), gosx.Attr("aria-hidden", "true")), gosx.Text("")),
		gosx.El("span", gosx.Text(localLabel)),
	}
	if remote != nil {
		dotCls := "host-dot host-dot-remote"
		if remote.Status == "offline" {
			dotCls = "host-dot host-dot-offline"
		} else if remote.Kind == "peer" {
			dotCls = "host-dot host-dot-peer"
		}
		rLabel := "Remote: " + remote.Name
		if remote.LatencyMS > 0 {
			rLabel += fmt.Sprintf(" · %dms", remote.LatencyMS)
		} else if remote.Status != "" {
			rLabel += " · " + remote.Status
		}
		parts = append(parts,
			gosx.El("span", cls("topbar-fleet-sep"), gosx.Text("|")),
			gosx.El("span", gosx.Attrs(gosx.Attr("class", dotCls), gosx.Attr("aria-hidden", "true")), gosx.Text("")),
			gosx.El("span", gosx.Text(rLabel)),
		)
	}
	return el("div", cls("topbar-fleet-pill tabular"), parts...), true
}

func renderFleetStripForHost(pulse SystemPulseView, activeView, selectedHost string) gosx.Node {
	instances := pulse.Instances
	if len(instances) == 0 {
		iso := "shared-host"
		if pulse.IsolationBackend != "" {
			iso = fmt.Sprintf("%s · Tier %d", pulse.IsolationBackend, pulse.IsolationTier)
		}
		instances = []InstanceView{{
			Name:         firstNonEmpty(pulse.Hostname, "localhost"),
			Kind:         "local",
			Status:       "online",
			Isolation:    iso,
			Workers:      pulse.TotalWorkers,
			ActiveSwarms: pulse.ActiveSwarms,
			CacheHitRate: pulse.MeanCacheHitRate,
			TotalCostUSD: pulse.TotalSwarmCostUSD,
		}}
	}
	hasRemote := false
	baseView := parseActiveView(activeView)
	cards := make([]gosx.Node, 0, len(instances))
	for _, inst := range instances {
		if inst.Kind != "local" {
			hasRemote = true
		}
		dotCls := "host-dot host-dot-local"
		kindLabel := "LOCAL"
		badgeCls := "host-badge host-badge-local"
		if inst.Kind == "remote" {
			kindLabel = "REMOTE"
			badgeCls = "host-badge host-badge-remote"
			if inst.Status == "offline" {
				dotCls = "host-dot host-dot-offline"
			} else {
				dotCls = "host-dot host-dot-remote"
			}
		} else if inst.Kind == "peer" {
			kindLabel = "PEER"
			badgeCls = "host-badge host-badge-remote"
			dotCls = "host-dot host-dot-peer"
		}
		metaParts := []string{}
		if inst.Workers > 0 {
			metaParts = append(metaParts, fmt.Sprintf("%d %s", inst.Workers, pluralWord(inst.Workers, "worker", "workers")))
		}
		if inst.Isolation != "" {
			metaParts = append(metaParts, inst.Isolation)
		}
		if inst.CacheHitRate > 0 {
			metaParts = append(metaParts, fmt.Sprintf("%s cache", formatPercent(inst.CacheHitRate)))
		}
		if inst.TotalCostUSD > 0 {
			metaParts = append(metaParts, formatUSD(inst.TotalCostUSD))
		}
		if inst.Kind == "remote" && inst.LatencyMS > 0 {
			metaParts = append(metaParts, fmt.Sprintf("%dms", inst.LatencyMS))
		}
		if len(metaParts) == 0 {
			metaParts = append(metaParts, firstNonEmpty(inst.Status, "online"))
		}
		statusText := firstNonEmpty(inst.Status, "online")
		isSelected := (selectedHost == "" && inst.Kind == "local") || (selectedHost != "" && strings.EqualFold(selectedHost, inst.Name))
		cardCls := "fleet-card"
		if isSelected {
			cardCls += " selected"
		}
		href := "/?view=" + url.QueryEscape(baseView)
		if inst.Kind != "local" {
			href += "&host=" + url.QueryEscape(inst.Name)
		}
		cardInner := []gosx.Node{
			gosx.El("div", cls("fleet-card-head"),
				gosx.El("div", cls("fleet-card-title"),
					gosx.El("span", gosx.Attrs(gosx.Attr("class", dotCls), gosx.Attr("aria-hidden", "true")), gosx.Text("")),
					gosx.El("span", gosx.Text(kindLabel+" · "+inst.Name)),
				),
				gosx.El("span", cls(badgeCls), gosx.Text(statusText)),
			),
			gosx.El("div", cls("fleet-card-meta tabular"), gosx.Text(strings.Join(metaParts, " · "))),
		}
		if activeView == "" {
			cards = append(cards, el("div", cls(cardCls), cardInner...))
		} else {
			linkArgs := make([]any, 0, len(cardInner)+1)
			linkArgs = append(linkArgs, cls(cardCls))
			for _, n := range cardInner {
				linkArgs = append(linkArgs, n)
			}
			cards = append(cards, server.Link(href, linkArgs...))
		}
	}
	strip := el("section", gosx.Attrs(gosx.Attr("class", "fleet-strip"), gosx.Attr("aria-label", "Fleet instances")), cards...)
	if hasRemote {
		return strip
	}
	return gosx.El("div", gosx.Attrs(),
		strip,
		gosx.El("div", cls("fleet-hint"),
			gosx.El("span", gosx.Text("No remote instances configured. Set BUCKLEY_REMOTE_INSTANCES or connect via remote auth to monitor remote hosts.")),
		),
	)
}

func renderSegmentedBar(rate float64, legendLeft, legendRight string) gosx.Node {
	if rate < 0 {
		rate = 0
	}
	if rate > 1 {
		rate = 1
	}
	filled := int(rate*10 + 0.5)
	if filled > 10 {
		filled = 10
	}
	segs := make([]gosx.Node, 0, 10)
	for i := 0; i < 10; i++ {
		c := "seg"
		if i < filled {
			if i < 2 {
				c = "seg seg-accent"
			} else {
				c = "seg seg-success"
			}
		}
		segs = append(segs, gosx.El("span", cls(c), gosx.Text("")))
	}
	return gosx.El("div", gosx.Attrs(),
		el("div", gosx.Attrs(gosx.Attr("class", "segmented-bar"), gosx.Attr("role", "img"), gosx.Attr("aria-label", fmt.Sprintf("Cache hit rate %s", formatPercent(rate)))), segs...),
		gosx.El("div", cls("seg-legend"),
			gosx.El("div", cls("seg-legend-items"),
				gosx.El("span", cls("seg-key"),
					gosx.El("span", cls("seg-dot seg-dot-accent"), gosx.Text("")),
					gosx.Text(legendLeft),
				),
				gosx.El("span", cls("seg-key"),
					gosx.El("span", cls("seg-dot seg-dot-success"), gosx.Text("")),
					gosx.Text(legendRight),
				),
			),
			gosx.El("span", cls("tabular"), gosx.Text(formatPercent(rate)+" overall")),
		),
	)
}

func actionPillClass(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(s, "deny") || strings.Contains(s, "block") || strings.Contains(s, "reject"):
		return "action-pill action-deny"
	case strings.Contains(s, "escalat"):
		return "action-pill action-escalate"
	case strings.Contains(s, "ask") || strings.Contains(s, "warn") || strings.Contains(s, "confirm"):
		return "action-pill action-ask"
	case strings.Contains(s, "allow") || strings.Contains(s, "pass") || strings.Contains(s, "ok") || strings.Contains(s, "approve"):
		return "action-pill action-allow"
	default:
		return "action-pill action-neutral"
	}
}

func parseActiveView(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ViewReviews:
		return ViewReviews
	case ViewSwarms:
		return ViewSwarms
	case ViewEusocia:
		return ViewEusocia
	case ViewAgents:
		return ViewAgents
	case ViewArbiter:
		return ViewArbiter
	case ViewNew:
		return ViewNew
	case ViewTerminal:
		return ViewTerminal
	default:
		return ViewSessions
	}
}

func countActiveAgentViews(nodes []AgentView) int {
	n := 0
	for _, a := range flattenAgentViews(nodes) {
		switch strings.ToLower(strings.TrimSpace(a.Status)) {
		case "running", "pending", "queued", "starting", "working":
			n++
		}
	}
	return n
}

func formatNavBadge(n int) string {
	return strconv.Itoa(n)
}

func pluralWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
