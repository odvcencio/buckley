package gosxui

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"m31labs.dev/gosx"
	"m31labs.dev/gosx/server"
)

func renderSwarmsView(data PageData) gosx.Node {
	active := 0
	totalWorkers := 0
	for _, sw := range data.Swarms {
		if sw.State == "running" || sw.State == "starting" || sw.State == "paused" {
			active++
		}
		totalWorkers += sw.Workers
	}
	costText := "$0.0000"
	cacheText := "0.0%"
	faultText := "0"
	if data.SelectedSwarm != nil {
		costText = formatUSD(data.SelectedSwarm.TotalCostUSD)
		cacheText = formatPercent(data.SelectedSwarm.CacheHitRate)
		faultText = strconv.Itoa(len(data.SelectedSwarm.Faults))
	}

	kpis := gosx.El("section", gosx.Attrs(gosx.Attr("class", "kpi-strip porthole-kpis"), gosx.Attr("aria-label", "Swarm metrics")),
		portholeKPI("kpi-card", "Active swarms", strconv.Itoa(active), fmt.Sprintf("%d discovered", len(data.Swarms))),
		portholeKPI("kpi-card", "Workers across runs", strconv.Itoa(totalWorkers), "total recorded"),
		portholeKPI("kpi-card", "Selected swarm spend", costText, "accumulated USD"),
		portholeKPI("kpi-card", "KV-cache hit rate", cacheText, "prompt prefix reuse"),
		portholeKPI(warnKPIClass(faultText != "0"), "Fault traps", faultText, "scope escalations"),
	)

	var body gosx.Node
	if len(data.Swarms) == 0 {
		body = gosx.El("section", cls("panel"),
			gosx.El("div", cls("panel-head"), gosx.El("h2", gosx.Text("No swarms discovered yet"))),
			gosx.El("p", cls("muted empty"), gosx.Text("Run `buckley agent swarm --file <wave.eus>` to populate live swarm telemetry, worker cost, cache hit rates, and control actions.")),
		)
	} else {
		body = gosx.El("div", cls("porthole-split"),
			renderSwarmListPane(data.Swarms, data.SelectedSwarm),
			renderSwarmInspector(data),
		)
	}

	header := gosx.El("div", cls("session-header porthole-header"),
		gosx.El("div", cls("session-title"),
			gosx.El("h1", gosx.Text("Swarms")),
			gosx.El("p", cls("muted"), gosx.Text("Multi-worker flight deck, DAG stage flow, KV-cache efficiency, overlay promotions, and live controls.")),
		),
		gosx.El("div", cls("session-actions"),
			server.Link("/?view=eusocia", cls("button button-quiet"), gosx.Text("Inspect .eus pipelines")),
		),
	)

	return gosx.El("section", gosx.Attrs(gosx.Attr("id", "mc-swarms"), gosx.Attr("class", "detail porthole-detail")),
		header,
		renderFleetStripForHost(data.SystemPulse, ViewSwarms, data.SelectedHost),
		kpis,
		body,
	)
}

func renderSwarmListPane(swarms []SwarmSummaryView, selected *SwarmDetailView) gosx.Node {
	items := make([]gosx.Node, 0, len(swarms))
	for _, sw := range swarms {
		isSelected := selected != nil && selected.SwarmID == sw.SwarmID
		rowClass := "porthole-item"
		if isSelected {
			rowClass += " selected"
		}
		meta := fmt.Sprintf("%d %s", sw.Workers, pluralWord(sw.Workers, "worker", "workers"))
		if sw.UpdatedAt != "" {
			meta += " · " + shortTimestamp(sw.UpdatedAt)
		}
		items = append(items, server.Link("/?view=swarms&swarm="+url.QueryEscape(sw.SwarmID), cls(rowClass),
			gosx.El("div", cls("porthole-item-top"),
				gosx.El("span", cls("status-dot status-"+safeStatus(sw.State)), gosx.Text("")),
				gosx.El("strong", cls("truncate"), gosx.Text(sw.SwarmID)),
				gosx.El("span", cls("status-label status-text-"+safeStatus(sw.State)), gosx.Text(sw.State)),
			),
			gosx.El("div", cls("muted tiny truncate"), gosx.Text(firstNonEmpty(sw.RepoLabel, sw.WorkDir))),
			gosx.El("div", cls("muted tiny tabular"), gosx.Text(meta)),
		))
	}
	return gosx.El("aside", cls("panel porthole-list-pane"),
		gosx.El("div", cls("panel-head"),
			gosx.El("h2", gosx.Text("Swarm runs")),
			gosx.El("span", cls("count tabular"), gosx.Text(strconv.Itoa(len(swarms)))),
		),
		el("div", cls("porthole-list"), items...),
	)
}

func renderSwarmInspector(data PageData) gosx.Node {
	sw := data.SelectedSwarm
	if sw == nil {
		return gosx.El("div", cls("panel"),
			gosx.El("p", cls("muted empty"), gosx.Text("Select a swarm run to inspect workers, costs, and control events.")),
		)
	}

	var controls []gosx.Node
	if data.CanWrite && (sw.State == "running" || sw.State == "starting" || sw.State == "paused") {
		if sw.Paused || sw.State == "paused" {
			controls = append(controls, swarmControlButton(data.CSRFToken, sw.SwarmID, "resume", "Resume", "button button-primary"))
		} else {
			controls = append(controls, swarmControlButton(data.CSRFToken, sw.SwarmID, "pause", "Pause", "button button-quiet"))
		}
		controls = append(controls, swarmControlButton(data.CSRFToken, sw.SwarmID, "abort", "Abort", "button button-danger"))
	}

	metaParts := []string{"state " + firstNonEmpty(sw.State, "unknown")}
	if sw.ExecutionMode != "" {
		metaParts = append(metaParts, "mode "+sw.ExecutionMode)
	}
	if sw.ScratchBackend != "" {
		metaParts = append(metaParts, "scratch "+sw.ScratchBackend)
	}
	if sw.ElasticScaling {
		metaParts = append(metaParts, fmt.Sprintf("elastic %d/%d..%d (+%d/-%d)", sw.ActiveConcurrencyLimit, sw.MinConcurrency, sw.MaxConcurrency, sw.ScaleUpCount, sw.ScaleDownCount))
	}
	if sw.PID > 0 {
		metaParts = append(metaParts, "pid "+strconv.Itoa(sw.PID))
	}

	parts := []gosx.Node{
		gosx.El("div", cls("inspector-head"),
			gosx.El("div", cls("inspector-title"),
				gosx.El("h2", cls("mono"), gosx.Text(sw.SwarmID)),
				gosx.El("p", cls("muted tiny truncate"), gosx.Text(sw.WorkDir)),
				gosx.El("p", cls("muted tiny tabular"), gosx.Text(strings.Join(metaParts, " · "))),
			),
			el("div", cls("session-actions"), controls...),
		),
	}

	if sw.Error != "" {
		parts = append(parts, gosx.El("div", cls("notice notice-error"), gosx.Text(sw.Error)))
	}
	if sw.PauseReason != "" {
		parts = append(parts, gosx.El("div", cls("notice"), gosx.Text("Paused: "+sw.PauseReason)))
	}
	if len(sw.Faults) > 0 {
		faultItems := make([]gosx.Node, 0, len(sw.Faults))
		for _, f := range sw.Faults {
			line := fmt.Sprintf("%s (%s): %s", f.WorkerID, firstNonEmpty(f.Kind, "scope_fault"), f.Reason)
			itemParts := []gosx.Node{
				gosx.El("div", cls("fault-item-main"), gosx.Text(line)),
			}
			if len(f.RequestedResources) > 0 {
				itemParts = append(itemParts, gosx.El("div", cls("mono tiny muted"), gosx.Text("Requested: "+strings.Join(f.RequestedResources, ", "))))
			}
			if len(f.PausedDependents) > 0 {
				itemParts = append(itemParts, gosx.El("div", cls("mono tiny muted"), gosx.Text("Paused dependents: "+strings.Join(f.PausedDependents, ", "))))
			}
			if data.CanWrite && (sw.State == "running" || sw.State == "starting" || sw.State == "paused") {
				itemParts = append(itemParts, server.Form(
					gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", swarmFaultResolveActionPath), gosx.Attr("class", "inline-form fault-resolve-form")),
					csrfInput(data.CSRFToken),
					gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "swarm_id"), gosx.Attr("value", sw.SwarmID))),
					gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "worker_id"), gosx.Attr("value", f.WorkerID))),
					gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "resources"), gosx.Attr("value", strings.Join(f.RequestedResources, ",")))),
					gosx.El("button", cls("button button-primary fault-resolve-btn"), gosx.Attr("type", "submit"), gosx.Text("Approve & resume subgraph")),
				))
			}
			faultItems = append(faultItems, el("li", cls("fault-item"), itemParts...))
		}
		parts = append(parts, gosx.El("div", cls("notice notice-warn"),
			gosx.El("strong", gosx.Text("Escalated fault traps")),
			el("ul", cls("compact-list fault-list"), faultItems...),
		))
	}

	if len(sw.PromotedFiles) > 0 || len(sw.ConflictFiles) > 0 {
		overlayLine := fmt.Sprintf("%d promoted, %d merged, %d conflicts", len(sw.PromotedFiles), len(sw.MergedFiles), len(sw.ConflictFiles))
		parts = append(parts, gosx.El("div", cls("inline-summary tabular"),
			gosx.El("strong", gosx.Text("Overlay reconciliation: ")),
			gosx.El("span", cls("muted"), gosx.Text(overlayLine)),
		))
	}

	if hasSwarmDAGDependencies(sw.Workers) {
		parts = append(parts, renderSwarmDAGFlow(sw.Workers))
	}

	parts = append(parts, renderSwarmWorkerGrid(sw.Workers))

	if len(sw.Events) > 0 {
		evRows := make([]gosx.Node, 0, len(sw.Events))
		for i := len(sw.Events) - 1; i >= 0; i-- {
			ev := sw.Events[i]
			evRows = append(evRows, gosx.El("tr",
				gosx.El("td", cls("muted tiny tabular"), gosx.Text(shortTimestamp(ev.Timestamp))),
				gosx.El("td", cls("mono tiny"), gosx.Text(ev.Type)),
				gosx.El("td", cls("mono tiny"), gosx.Text(firstNonEmpty(ev.WorkerID, "-"))),
				gosx.El("td", cls("tiny"), gosx.Text(ev.Message)),
			))
		}
		parts = append(parts, gosx.El("details", cls("inspector-fold"),
			gosx.El("summary", gosx.Text(fmt.Sprintf("Control events (%d)", len(sw.Events)))),
			gosx.El("div", cls("review-table-wrap"),
				gosx.El("table", cls("review-table compact-table"),
					gosx.El("thead", gosx.El("tr",
						gosx.El("th", gosx.Text("Time")),
						gosx.El("th", gosx.Text("Event")),
						gosx.El("th", gosx.Text("Worker")),
						gosx.El("th", gosx.Text("Message")),
					)),
					el("tbody", gosx.Attrs(), evRows...),
				),
			),
		))
	}

	return el("section", cls("panel porthole-inspector"), parts...)
}

func hasSwarmDAGDependencies(workers []SwarmWorkerView) bool {
	for _, w := range workers {
		if len(w.DependsOn) > 0 {
			return true
		}
	}
	return false
}

func renderSwarmDAGFlow(workers []SwarmWorkerView) gosx.Node {
	specs := make([]EusociaWorkerSpecView, 0, len(workers))
	stateByID := make(map[string]string, len(workers))
	for _, w := range workers {
		id := firstNonEmpty(w.ID, fmt.Sprintf("worker-%d", w.Index))
		specs = append(specs, EusociaWorkerSpecView{
			ID:        id,
			Profile:   firstNonEmpty(w.Profile, w.Role),
			DependsOn: w.DependsOn,
		})
		stateByID[id] = w.State
	}
	buckets := computeEusociaStageBuckets(specs)
	lanes := make([]gosx.Node, 0, len(buckets))
	for stage, list := range buckets {
		cards := make([]gosx.Node, 0, len(list))
		for _, w := range list {
			st := firstNonEmpty(stateByID[w.ID], "idle")
			cards = append(cards, gosx.El("div", cls("dag-card"),
				gosx.El("div", cls("worker-card-head"),
					gosx.El("span", cls("dag-card-title mono truncate"), gosx.Text(w.ID)),
					gosx.El("span", cls("status-dot status-"+safeStatus(st)), gosx.Text("")),
				),
				gosx.El("div", cls("muted tiny"), gosx.Text(firstNonEmpty(w.Profile, st))),
			))
		}
		lanes = append(lanes, gosx.El("div", cls("dag-lane"),
			gosx.El("div", cls("dag-lane-head"), gosx.Text(fmt.Sprintf("Stage %d", stage+1))),
			el("div", cls("dag-lane-body"), cards...),
		))
	}
	return el("div", cls("dag-lanes"), lanes...)
}

func renderSwarmWorkerGrid(workers []SwarmWorkerView) gosx.Node {
	if len(workers) == 0 {
		return gosx.El("p", cls("muted empty"), gosx.Text("No worker records persisted yet."))
	}
	cards := make([]gosx.Node, 0, len(workers))
	for _, w := range workers {
		label := firstNonEmpty(w.ID, fmt.Sprintf("worker-%d", w.Index))
		state := firstNonEmpty(w.State, "unknown")
		cachePct := int(w.CacheHitRate * 100)
		if cachePct < 0 {
			cachePct = 0
		}
		if cachePct > 100 {
			cachePct = 100
		}
		barPct := cachePct
		if barPct == 0 && (state == "completed" || state == "done") {
			barPct = 100
		}
		meta := fmt.Sprintf("%s · %d req / %d tools · %s", formatPercent(w.CacheHitRate), w.ModelRequests, w.ToolCalls, formatUSD(w.CostUSD))
		sub := firstNonEmpty(w.Model, w.Profile, w.Role, w.ExecutionMode)
		if w.Promoted {
			sub = strings.TrimSpace(sub + " · promoted")
		}
		parts := []gosx.Node{
			gosx.El("div", cls("worker-card-head"),
				gosx.El("div", cls("worker-card-id"),
					gosx.El("span", cls("status-dot status-"+safeStatus(state)), gosx.Text("")),
					gosx.El("span", cls("mono truncate"), gosx.Text(label)),
				),
				gosx.El("span", cls("status-label status-text-"+safeStatus(state)), gosx.Text(state)),
			),
			gosx.El("div", cls("muted tiny truncate"), gosx.Text(firstNonEmpty(sub, "-"))),
			gosx.El("div", cls("worker-card-meta tabular"), gosx.Text(meta)),
			gosx.El("div", cls("worker-card-bar"),
				gosx.El("div", gosx.Attrs(
					gosx.Attr("class", "worker-card-bar-fill fill-"+safeStatus(state)),
					gosx.Attr("style", fmt.Sprintf("width:%d%%", barPct)),
				)),
			),
		}
		if w.Error != "" || w.Answer != "" {
			summaryLabel := "Output"
			text := w.Answer
			if w.Error != "" {
				summaryLabel = "Error"
				text = w.Error
			}
			parts = append(parts, gosx.El("details", cls("inline-details"),
				gosx.El("summary", gosx.Text(summaryLabel)),
				gosx.El("pre", gosx.Text(truncateText(text, 800))),
			))
		}
		cards = append(cards, el("div", cls("worker-card"), parts...))
	}
	return gosx.El("div", gosx.Attrs(),
		gosx.El("div", cls("panel-head"),
			gosx.El("h3", cls("eyebrow"), gosx.Text(fmt.Sprintf("Swarm worker grid (%d %s)", len(workers), pluralWord(len(workers), "worker", "workers")))),
		),
		el("div", cls("worker-grid"), cards...),
	)
}

func swarmControlButton(csrfToken, swarmID, action, label, className string) gosx.Node {
	return server.Form(
		gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", swarmControlActionPath), gosx.Attr("class", "inline-form")),
		csrfInput(csrfToken),
		gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "swarm_id"), gosx.Attr("value", swarmID))),
		gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "action"), gosx.Attr("value", action))),
		gosx.El("button", cls(className), gosx.Attr("type", "submit"), gosx.Text(label)),
	)
}
