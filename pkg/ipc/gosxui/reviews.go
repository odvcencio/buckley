package gosxui

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"m31labs.dev/gosx"
	"m31labs.dev/gosx/server"
)

const (
	defaultMaxRecentDecisions = 20
	maxDecisionsLogReadBytes  = int64(4 << 20)
	maxDecisionsLineBytes     = 1 << 20
	decisionsCalibrationTTL   = 30 * time.Second
	maxDecisionsCalibrationCacheEntries = 64
)

type decisionsCalibrationCacheKey struct {
	path      string
	maxRecent int
}

type decisionsCalibrationCacheEntry struct {
	view     DecisionCalibrationView
	info     os.FileInfo
	size     int64
	modTime  time.Time
	cachedAt time.Time
}

var decisionsCalibrationCache = struct {
	sync.Mutex
	entries map[decisionsCalibrationCacheKey]decisionsCalibrationCacheEntry
}{entries: make(map[decisionsCalibrationCacheKey]decisionsCalibrationCacheEntry)}

func cloneDecisionCalibrationView(v DecisionCalibrationView) DecisionCalibrationView {
	out := v
	out.ProbabilityAverages = maps.Clone(v.ProbabilityAverages)
	out.Recent = slices.Clone(v.Recent)
	for i := range out.Recent {
		out.Recent[i].Probabilities = maps.Clone(v.Recent[i].Probabilities)
	}
	return out
}

func renderTopNav(data PageData) gosx.Node {
	active := parseActiveView(data.ActiveView)

	sessionsHref := "/"
	if data.Current != nil && strings.TrimSpace(data.Current.ID) != "" && active != ViewSessions {
		sessionsHref = "/?session=" + url.QueryEscape(data.Current.ID)
	}

	tab := func(href, label string, isActive bool, count int) gosx.Node {
		attrs := []any{gosx.Attr("class", navTabClass(isActive))}
		if isActive {
			attrs = append(attrs, gosx.Attr("aria-current", "page"))
		}
		children := []any{gosx.Attrs(attrs...), gosx.Text(label)}
		if count > 0 {
			children = append(children, gosx.El("span", cls("nav-count tabular"), gosx.Text(formatNavBadge(count))))
		}
		return server.Link(href, children...)
	}

	swarmCount := data.SystemPulse.ActiveSwarms
	if swarmCount == 0 && len(data.Swarms) > 0 {
		swarmCount = len(data.Swarms)
	}
	pipelineCount := data.SystemPulse.PipelineCount
	if pipelineCount == 0 && len(data.EusociaPipelines) > 0 {
		pipelineCount = len(data.EusociaPipelines)
	}
	agentCount := countActiveAgentViews(data.AllAgentRuns)
	if agentCount == 0 {
		agentCount = len(flattenAgentViews(data.AllAgentRuns))
	}
	arbiterCount := data.SystemPulse.ArbiterFired
	if arbiterCount == 0 && len(data.ArbiterEvents) > 0 {
		arbiterCount = len(data.ArbiterEvents)
	}
	reviewCount := data.ReviewStats.TotalReviews
	if reviewCount == 0 {
		reviewCount = len(data.Reviews)
	}

	return gosx.El("nav", gosx.Attrs(gosx.Attr("class", "topbar-nav"), gosx.Attr("aria-label", "Mission Control views")),
		tab(sessionsHref, "Sessions", active == ViewSessions, 0),
		tab("/?view=swarms", "Swarms", active == ViewSwarms, swarmCount),
		tab("/?view=eusocia", ".eus", active == ViewEusocia, pipelineCount),
		tab("/?view=agents", "Agents", active == ViewAgents, agentCount),
		tab("/?view=arbiter", "Arbiter", active == ViewArbiter, arbiterCount),
		tab("/?view=terminal", "Terminal", active == ViewTerminal, 0),
		tab("/?view=reviews", "Reviews & Decisions", active == ViewReviews, reviewCount),
	)
}

func navTabClass(active bool) string {
	if active {
		return "nav-tab active"
	}
	return "nav-tab"
}

func renderReviewsView(data PageData) gosx.Node {
	stats := effectiveReviewStats(data.ReviewStats, data.Reviews)
	return gosx.El("section", gosx.Attrs(gosx.Attr("id", "mc-reviews"), gosx.Attr("class", "detail reviews-detail")),
		gosx.El("div", cls("session-header"),
			gosx.El("div", cls("session-title"),
				gosx.El("span", cls("eyebrow"), gosx.Text("REVIEWS & DECISIONS")),
				gosx.El("h1", gosx.Text("Review Analytics & Calibration")),
				gosx.El("p", cls("muted"), gosx.Text("Automated pull request review history, open finding pressure, and Decisions API gating telemetry.")),
			),
			gosx.El("div", cls("session-actions"),
				server.Link("/", cls("button button-quiet"), gosx.Text("Back to Sessions")),
			),
		),
		renderReviewKPIStrip(stats),
		renderReviewHistoryPanel(data.Reviews),
		renderDecisionsCalibrationCard(data.Decisions),
	)
}

func renderReviewKPIStrip(stats ReviewStatsView) gosx.Node {
	openClass := "kpi-card"
	if stats.OpenFindings > 0 {
		openClass = "kpi-card kpi-warn"
	}
	return gosx.El("section", gosx.Attrs(gosx.Attr("class", "kpi-strip"), gosx.Attr("aria-label", "Review summary KPIs")),
		kpiCard("kpi-card", "Total reviews", strconv.Itoa(stats.TotalReviews), "recorded PR passes"),
		kpiCard("kpi-card", "Approval rate", formatPercent(normalizeRatio(stats.ApprovalRate)), "approved verdicts"),
		kpiCard(openClass, "Open findings", strconv.Itoa(stats.OpenFindings), "unresolved items"),
		kpiCard("kpi-card", "Total review spend", formatUSD(stats.TotalCostUSD), "accumulated model cost"),
		kpiCard("kpi-card", "Avg latency", formatDurationMS(stats.AvgDurationMS), "mean review duration"),
	)
}

func kpiCard(className, label, value, caption string) gosx.Node {
	return gosx.El("div", cls(className),
		gosx.El("span", cls("eyebrow"), gosx.Text(label)),
		gosx.El("strong", cls("kpi-value mono"), gosx.Text(value)),
		gosx.El("span", cls("muted tiny"), gosx.Text(caption)),
	)
}

func renderReviewHistoryPanel(reviews []ReviewView) gosx.Node {
	head := gosx.El("div", cls("panel-head"),
		gosx.El("div",
			gosx.El("span", cls("eyebrow"), gosx.Text("REVIEW HISTORY")),
			gosx.El("h2", gosx.Text("Pull Request Reviews")),
		),
		gosx.El("span", cls("count"), gosx.Text(strconv.Itoa(len(reviews)))),
	)
	if len(reviews) == 0 {
		return gosx.El("section", cls("panel reviews-panel"),
			head,
			gosx.El("p", cls("muted empty"), gosx.Text("No automated pull request reviews recorded yet. Completed buckbot and webhook reviews will appear here.")),
		)
	}

	rows := make([]gosx.Node, 0, len(reviews))
	for _, rev := range reviews {
		rows = append(rows, renderReviewRow(rev))
	}

	table := gosx.El("div", cls("review-table-wrap"),
		gosx.El("table", cls("review-table"),
			gosx.El("thead",
				gosx.El("tr",
					gosx.El("th", gosx.Text("Pull Request")),
					gosx.El("th", gosx.Text("Verdict")),
					gosx.El("th", gosx.Text("Verification")),
					gosx.El("th", gosx.Text("Findings")),
					gosx.El("th", gosx.Text("Model & Cost")),
					gosx.El("th", gosx.Text("Recorded")),
				),
			),
			el("tbody", gosx.Attrs(), rows...),
		),
	)
	return gosx.El("section", cls("panel reviews-panel"), head, table)
}

func renderReviewRow(rev ReviewView) gosx.Node {
	prTitle := firstNonEmpty(rev.Repository, "unknown-repo")
	if rev.PRNumber > 0 {
		prTitle = fmt.Sprintf("%s #%d", prTitle, rev.PRNumber)
	}

	metaBadges := make([]gosx.Node, 0, 3)
	if strings.TrimSpace(rev.Forge) != "" {
		metaBadges = append(metaBadges, gosx.El("span", cls("badge badge-neutral mono"), gosx.Text(strings.ToLower(strings.TrimSpace(rev.Forge)))))
	}
	if rev.Incremental {
		metaBadges = append(metaBadges, gosx.El("span", cls("badge badge-incremental mono"), gosx.Text("INCREMENTAL")))
	} else {
		metaBadges = append(metaBadges, gosx.El("span", cls("badge badge-neutral mono"), gosx.Text("FULL")))
	}
	if sha := shortSHA(rev.HeadSHA); sha != "" {
		metaBadges = append(metaBadges, gosx.El("span", cls("mono muted tiny"), gosx.Text(sha)))
	}

	verdictLabel, verdictClass := verdictBadge(rev.Verdict)
	verdictNodes := []gosx.Node{
		gosx.El("span", cls("badge "+verdictClass), gosx.Text(verdictLabel)),
	}
	if rev.Confidence > 0 {
		verdictNodes = append(verdictNodes, gosx.El("span", cls("muted tiny mono"), gosx.Text(formatPercent(normalizeRatio(rev.Confidence))+" conf")))
	}

	verifyLabel, verifyClass := verificationBadge(rev.VerificationStatus)

	findingsClass := "mono"
	if rev.OpenFindings > 0 {
		findingsClass = "mono findings-open"
	}
	findingsText := fmt.Sprintf("%d open / %d total", rev.OpenFindings, rev.TotalFindings)

	costParts := []string{formatUSD(rev.CostUSD)}
	if rev.Tokens > 0 {
		costParts = append(costParts, formatTokenCount(rev.Tokens))
	}
	if rev.DurationMS > 0 {
		costParts = append(costParts, formatDurationMS(rev.DurationMS))
	}

	return gosx.El("tr", gosx.Attrs(gosx.Attr("data-review-id", rev.ID)),
		gosx.El("td",
			gosx.El("div", cls("review-pr-title"), gosx.Text(prTitle)),
			el("div", cls("review-badges"), metaBadges...),
		),
		gosx.El("td", el("div", cls("review-stack"), verdictNodes...)),
		gosx.El("td", gosx.El("span", cls("badge "+verifyClass), gosx.Text(verifyLabel))),
		gosx.El("td", gosx.El("span", cls(findingsClass), gosx.Text(findingsText))),
		gosx.El("td",
			gosx.El("div", cls("review-stack"),
				gosx.El("span", cls("truncate tiny"), gosx.Text(firstNonEmpty(rev.Model, "—"))),
				gosx.El("span", cls("mono muted tiny"), gosx.Text(strings.Join(costParts, " · "))),
			),
		),
		gosx.El("td", gosx.El("span", cls("mono muted tiny"), gosx.Text(firstNonEmpty(rev.CreatedAt, "—")))),
	)
}

func renderDecisionsCalibrationCard(cal DecisionCalibrationView) gosx.Node {
	head := gosx.El("div", cls("panel-head"),
		gosx.El("div",
			gosx.El("span", cls("eyebrow"), gosx.Text("DECISIONS API CALIBRATION")),
			gosx.El("h2", gosx.Text("Gating Outcomes & Probabilities")),
		),
		gosx.El("span", cls("scope-pill"), gosx.Text(formatUSD(cal.TotalCostUSD)+" spend")),
	)

	downgradeDenom := cal.ReviewDepthCalls
	if downgradeDenom <= 0 {
		downgradeDenom = cal.TotalCalls
	}
	downgradeRate := 0.0
	if downgradeDenom > 0 {
		downgradeRate = float64(cal.ReviewDepthDowngrades) / float64(downgradeDenom)
	}

	summaryMetrics := gosx.El("div", cls("decision-metrics"),
		metric("gate calls", strconv.Itoa(cal.TotalCalls)),
		metric("depth downgrades", fmt.Sprintf("%d (%s)", cal.ReviewDepthDowngrades, formatPercent(downgradeRate))),
		metric("reasoning choices", strconv.Itoa(cal.ReasoningChoices)),
		metric("decisions spend", formatUSD(cal.TotalCostUSD)),
	)

	children := []gosx.Node{head, summaryMetrics}

	probs := effectiveProbabilityAverages(cal)
	if len(probs) > 0 {
		children = append(children, renderProbabilityDistribution(probs))
	}

	if cal.TotalCalls == 0 && len(cal.Recent) == 0 {
		children = append(children, gosx.El("p", cls("muted empty"), gosx.Text("No Decisions API gate records found yet. Calibration entries from decisions.jsonl will appear here once enabled.")))
		return el("section", cls("panel decisions-panel"), children...)
	}

	if len(cal.Recent) > 0 {
		rows := make([]gosx.Node, 0, len(cal.Recent))
		for _, gate := range cal.Recent {
			rows = append(rows, renderDecisionGateRow(gate))
		}
		children = append(children,
			gosx.El("div", cls("review-table-wrap"),
				gosx.El("table", cls("review-table decision-table"),
					gosx.El("thead",
						gosx.El("tr",
							gosx.El("th", gosx.Text("Gate")),
							gosx.El("th", gosx.Text("Outcome")),
							gosx.El("th", gosx.Text("Probabilities")),
							gosx.El("th", gosx.Text("Cost")),
							gosx.El("th", gosx.Text("Time")),
						),
					),
					el("tbody", gosx.Attrs(), rows...),
				),
			),
		)
	}

	return el("section", cls("panel decisions-panel"), children...)
}

func renderProbabilityDistribution(probs map[string]float64) gosx.Node {
	keys := sortedProbabilityKeys(probs)
	bars := make([]gosx.Node, 0, len(keys))
	for _, key := range keys {
		val := clampUnit(probs[key])
		pct := formatPercent(val)
		widthStyle := fmt.Sprintf("width: %.1f%%", val*100)
		bars = append(bars, gosx.El("div", cls("prob-row"),
			gosx.El("span", cls("prob-label mono"), gosx.Text(key)),
			gosx.El("div", cls("prob-track"),
				gosx.El("div", gosx.Attrs(gosx.Attr("class", "prob-fill"), gosx.Attr("style", widthStyle))),
			),
			gosx.El("span", cls("prob-val mono muted"), gosx.Text(pct)),
		))
	}
	return gosx.El("div", cls("prob-card"),
		gosx.El("div", cls("eyebrow"), gosx.Text("MEAN PROBABILITY DISTRIBUTION")),
		el("div", cls("prob-grid"), bars...),
	)
}

func renderDecisionGateRow(gate DecisionGateView) gosx.Node {
	outcomeNodes := make([]gosx.Node, 0, 2)
	if strings.TrimSpace(gate.Error) != "" {
		outcomeNodes = append(outcomeNodes, gosx.El("span", cls("badge badge-changes-requested mono"), gosx.Text("ERROR")))
		outcomeNodes = append(outcomeNodes, gosx.El("span", cls("muted tiny truncate"), gosx.Text(gate.Error)))
	} else {
		badgeClass := "badge-neutral"
		if gate.Downgraded {
			badgeClass = "badge-incremental"
		}
		outcomeNodes = append(outcomeNodes, gosx.El("span", cls("badge "+badgeClass+" mono"), gosx.Text(firstNonEmpty(gate.Outcome, "—"))))
		if gate.Downgraded && gate.ReasoningBefore != "" && gate.ReasoningAfter != "" {
			outcomeNodes = append(outcomeNodes, gosx.El("span", cls("muted tiny mono"), gosx.Text(gate.ReasoningBefore+" -> "+gate.ReasoningAfter)))
		} else if gate.ReasoningAfter != "" {
			outcomeNodes = append(outcomeNodes, gosx.El("span", cls("muted tiny mono"), gosx.Text("effort "+gate.ReasoningAfter)))
		}
	}

	probText := formatProbabilitySummary(gate.Probabilities)
	if probText == "" && gate.TopProbability > 0 {
		probText = formatPercent(clampUnit(gate.TopProbability))
	}
	if probText == "" {
		probText = "—"
	}

	return gosx.El("tr",
		gosx.El("td", gosx.El("span", cls("mono tiny"), gosx.Text(firstNonEmpty(gate.Gate, "unknown")))),
		gosx.El("td", el("div", cls("review-badges"), outcomeNodes...)),
		gosx.El("td", gosx.El("span", cls("mono muted tiny"), gosx.Text(probText))),
		gosx.El("td", gosx.El("span", cls("mono tiny"), gosx.Text(formatUSD(gate.CostUSD)))),
		gosx.El("td", gosx.El("span", cls("mono muted tiny"), gosx.Text(firstNonEmpty(gate.At, "—")))),
	)
}

// ComputeReviewStats derives aggregate ReviewStatsView metrics from a slice of
// ReviewView records when the backend does not supply pre-aggregated totals.
func ComputeReviewStats(reviews []ReviewView) ReviewStatsView {
	if len(reviews) == 0 {
		return ReviewStatsView{}
	}
	var approved int
	var totalCost float64
	var totalDuration int64
	var openFindings int
	for _, r := range reviews {
		if strings.EqualFold(strings.TrimSpace(r.Verdict), "APPROVE") {
			approved++
		}
		if r.CostUSD > 0 && !math.IsNaN(r.CostUSD) && !math.IsInf(r.CostUSD, 0) {
			totalCost += r.CostUSD
		}
		if r.DurationMS > 0 {
			totalDuration += r.DurationMS
		}
		if r.OpenFindings > 0 {
			openFindings += r.OpenFindings
		}
	}
	return ReviewStatsView{
		TotalReviews:  len(reviews),
		ApprovalRate:  float64(approved) / float64(len(reviews)),
		TotalCostUSD:  totalCost,
		AvgDurationMS: totalDuration / int64(len(reviews)),
		OpenFindings:  openFindings,
	}
}

func effectiveReviewStats(stats ReviewStatsView, reviews []ReviewView) ReviewStatsView {
	if stats.TotalReviews == 0 && len(reviews) > 0 {
		return ComputeReviewStats(reviews)
	}
	return stats
}

type decisionsLogLine struct {
	Gate            string             `json:"gate"`
	At              time.Time          `json:"at"`
	Score           string             `json:"score"`
	Choice          string             `json:"choice"`
	Probabilities   map[string]float64 `json:"probabilities"`
	Cost            float64            `json:"cost"`
	ReasoningBefore string             `json:"reasoning_before"`
	ReasoningAfter  string             `json:"reasoning_after"`
	Downgraded      bool               `json:"downgraded"`
	Error           string             `json:"error"`
}

// LoadDecisionsCalibration reads and aggregates a decisions.jsonl calibration
// log. Missing files return a zero DecisionCalibrationView and a nil error so
// Mission Control degrades gracefully when Decisions gating is unused.
func LoadDecisionsCalibration(path string, maxRecent int) (DecisionCalibrationView, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return DecisionCalibrationView{}, nil
	}
	if maxRecent <= 0 {
		maxRecent = defaultMaxRecentDecisions
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DecisionCalibrationView{}, nil
		}
		return DecisionCalibrationView{}, fmt.Errorf("open decisions log %s: %w", path, err)
	}
	defer f.Close()
	preInfo, err := f.Stat()
	if err != nil {
		return DecisionCalibrationView{}, fmt.Errorf("stat decisions log %s: %w", path, err)
	}
	key := decisionsCalibrationCacheKey{path: path, maxRecent: maxRecent}
	decisionsCalibrationCache.Lock()
	if e, ok := decisionsCalibrationCache.entries[key]; ok {
		if time.Since(e.cachedAt) >= decisionsCalibrationTTL || !os.SameFile(e.info, preInfo) || e.size != preInfo.Size() || !e.modTime.Equal(preInfo.ModTime()) {
			delete(decisionsCalibrationCache.entries, key)
		} else {
			v := cloneDecisionCalibrationView(e.view)
			decisionsCalibrationCache.Unlock()
			return v, nil
		}
	}
	decisionsCalibrationCache.Unlock()

	reader := io.LimitReader(f, maxDecisionsLogReadBytes)
	if preInfo.Size() > maxDecisionsLogReadBytes {
		if _, err := f.Seek(preInfo.Size()-maxDecisionsLogReadBytes, io.SeekStart); err != nil {
			return DecisionCalibrationView{}, fmt.Errorf("seek decisions log: %w", err)
		}
		br := bufio.NewReader(reader)
		_, _ = br.ReadBytes('\n') // drop leading truncated line
		reader = br
	}

	view, err := ParseDecisionsLog(reader, maxRecent)
	if err != nil {
		return view, err
	}
	postInfo, statErr := f.Stat()
	if statErr == nil && os.SameFile(preInfo, postInfo) && preInfo.Size() == postInfo.Size() && preInfo.ModTime().Equal(postInfo.ModTime()) {
		decisionsCalibrationCache.Lock()
		for cacheKey, entry := range decisionsCalibrationCache.entries {
			if time.Since(entry.cachedAt) >= decisionsCalibrationTTL {
				delete(decisionsCalibrationCache.entries, cacheKey)
			}
		}
		if len(decisionsCalibrationCache.entries) >= maxDecisionsCalibrationCacheEntries {
			var oldestKey decisionsCalibrationCacheKey
			var oldest time.Time
			for cacheKey, entry := range decisionsCalibrationCache.entries {
				if oldest.IsZero() || entry.cachedAt.Before(oldest) {
					oldestKey, oldest = cacheKey, entry.cachedAt
				}
			}
			delete(decisionsCalibrationCache.entries, oldestKey)
		}
		decisionsCalibrationCache.entries[key] = decisionsCalibrationCacheEntry{view: cloneDecisionCalibrationView(view), info: postInfo, size: postInfo.Size(), modTime: postInfo.ModTime(), cachedAt: time.Now()}
		decisionsCalibrationCache.Unlock()
		return view, nil
	}
	return view, nil
}

// ParseDecisionsLog parses newline-delimited JSON calibration records from r.
// Malformed lines are skipped so partial writes never break dashboard loading.
func ParseDecisionsLog(r io.Reader, maxRecent int) (DecisionCalibrationView, error) {
	if r == nil {
		return DecisionCalibrationView{}, nil
	}
	if maxRecent <= 0 {
		maxRecent = defaultMaxRecentDecisions
	}

	var result DecisionCalibrationView
	probSum := make(map[string]float64)
	probCount := make(map[string]int)
	recentCap := maxRecent
	if recentCap > 256 {
		recentCap = 256
	}
	recent := make([]DecisionGateView, 0, recentCap)

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxDecisionsLineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec decisionsLogLine
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		gate := strings.TrimSpace(rec.Gate)
		if gate == "" {
			continue
		}

		result.TotalCalls++
		if rec.Cost > 0 && !math.IsNaN(rec.Cost) && !math.IsInf(rec.Cost, 0) {
			result.TotalCostUSD += rec.Cost
		}
		if strings.TrimSpace(rec.Error) != "" {
			result.ErrorCount++
		}

		before := strings.TrimSpace(rec.ReasoningBefore)
		after := strings.TrimSpace(rec.ReasoningAfter)
		downgraded := rec.Downgraded || (before != "" && after != "" && !strings.EqualFold(before, after))

		switch gate {
		case "review_depth":
			result.ReviewDepthCalls++
			if downgraded {
				result.ReviewDepthDowngrades++
			}
		case "reasoning_choice":
			if strings.TrimSpace(rec.Choice) != "" && strings.TrimSpace(rec.Error) == "" {
				result.ReasoningChoices++
			}
		}

		outcome := firstNonEmpty(rec.Score, rec.Choice)
		if outcome == "" && strings.TrimSpace(rec.Error) != "" {
			outcome = "error"
		}

		var cleanProbs map[string]float64
		var topProb float64
		if len(rec.Probabilities) > 0 {
			cleanProbs = make(map[string]float64, len(rec.Probabilities))
			for k, v := range rec.Probabilities {
				key := strings.TrimSpace(k)
				if key == "" || math.IsNaN(v) || math.IsInf(v, 0) {
					continue
				}
				clamped := clampUnit(v)
				cleanProbs[key] = clamped
				probSum[key] += clamped
				probCount[key]++
				if clamped > topProb {
					topProb = clamped
				}
			}
		}
		if outcome != "" {
			if p, ok := cleanProbs[outcome]; ok {
				topProb = p
			}
		}

		entry := DecisionGateView{
			Gate:            gate,
			Outcome:         outcome,
			Downgraded:      downgraded,
			ReasoningBefore: before,
			ReasoningAfter:  after,
			TopProbability:  topProb,
			Probabilities:   cleanProbs,
			CostUSD:         sanitizeNonNegative(rec.Cost),
			Error:           strings.TrimSpace(rec.Error),
			At:              formatTime(rec.At),
		}
		recent = append(recent, entry)
		if len(recent) > maxRecent {
			recent = recent[len(recent)-maxRecent:]
		}
	}
	if err := scanner.Err(); err != nil {
		return result, fmt.Errorf("scan decisions log: %w", err)
	}

	if len(probSum) > 0 {
		result.ProbabilityAverages = make(map[string]float64, len(probSum))
		for k, sum := range probSum {
			if count := probCount[k]; count > 0 {
				result.ProbabilityAverages[k] = sum / float64(count)
			}
		}
	}

	// Present most recent decisions first.
	for i, j := 0, len(recent)-1; i < j; i, j = i+1, j-1 {
		recent[i], recent[j] = recent[j], recent[i]
	}
	result.Recent = recent
	return result, nil
}

func effectiveProbabilityAverages(cal DecisionCalibrationView) map[string]float64 {
	if len(cal.ProbabilityAverages) > 0 {
		return cal.ProbabilityAverages
	}
	if len(cal.Recent) == 0 {
		return nil
	}
	sums := make(map[string]float64)
	counts := make(map[string]int)
	for _, entry := range cal.Recent {
		for k, v := range entry.Probabilities {
			key := strings.TrimSpace(k)
			if key == "" || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			sums[key] += clampUnit(v)
			counts[key]++
		}
	}
	if len(sums) == 0 {
		return nil
	}
	avg := make(map[string]float64, len(sums))
	for k, sum := range sums {
		avg[k] = sum / float64(counts[k])
	}
	return avg
}

func verdictBadge(verdict string) (string, string) {
	norm := strings.ToUpper(strings.TrimSpace(verdict))
	switch norm {
	case "APPROVE", "APPROVED":
		return "APPROVE", "badge-approve"
	case "CHANGES_REQUESTED", "REQUEST_CHANGES":
		return "CHANGES_REQUESTED", "badge-changes-requested"
	case "COMMENT", "COMMENTED":
		return "COMMENT", "badge-comment"
	case "INCOMPLETE":
		return "INCOMPLETE", "badge-incomplete"
	case "":
		return "UNKNOWN", "badge-neutral"
	default:
		return norm, "badge-neutral"
	}
}

func verificationBadge(status string) (string, string) {
	norm := strings.ToUpper(strings.TrimSpace(status))
	switch norm {
	case "PASS", "PASSED", "VERIFIED":
		return norm, "badge-approve"
	case "FAIL", "FAILED":
		return norm, "badge-changes-requested"
	case "SKIPPED", "PARTIAL", "UNVERIFIED", "INCOMPLETE":
		return norm, "badge-incomplete"
	case "":
		return "UNVERIFIED", "badge-neutral"
	default:
		return norm, "badge-neutral"
	}
}

func shortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func normalizeRatio(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return 0
	}
	if value > 1.0 && value <= 100.0 {
		value = value / 100.0
	}
	if value > 1.0 {
		return 1.0
	}
	return value
}

func clampUnit(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

func sanitizeNonNegative(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	return value
}

func formatPercent(ratio float64) string {
	return fmt.Sprintf("%.1f%%", clampUnit(ratio)*100)
}

func formatUSD(amount float64) string {
	return fmt.Sprintf("$%.4f", sanitizeNonNegative(amount))
}

func formatDurationMS(ms int64) string {
	if ms <= 0 {
		return "0ms"
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60_000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	}
	totalSec := ms / 1000
	return fmt.Sprintf("%dm %ds", totalSec/60, totalSec%60)
}

func formatTokenCount(tokens int) string {
	if tokens >= 1_000_000 {
		return fmt.Sprintf("%.1fM tok", float64(tokens)/1_000_000.0)
	}
	if tokens >= 1000 {
		return fmt.Sprintf("%.1fk tok", float64(tokens)/1000.0)
	}
	return fmt.Sprintf("%d tok", tokens)
}

var canonicalProbabilityOrder = map[string]int{
	"trivial":  1,
	"light":    2,
	"standard": 3,
	"deep":     4,
	"minimal":  5,
	"low":      6,
	"medium":   7,
	"high":     8,
	"xhigh":    9,
}

func sortedProbabilityKeys(probs map[string]float64) []string {
	keys := make([]string, 0, len(probs))
	for k := range probs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		oi, okI := canonicalProbabilityOrder[strings.ToLower(keys[i])]
		oj, okJ := canonicalProbabilityOrder[strings.ToLower(keys[j])]
		if okI && okJ && oi != oj {
			return oi < oj
		}
		if okI != okJ {
			return okI
		}
		return keys[i] < keys[j]
	})
	return keys
}

func formatProbabilitySummary(probs map[string]float64) string {
	if len(probs) == 0 {
		return ""
	}
	keys := sortedProbabilityKeys(probs)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %.0f%%", k, clampUnit(probs[k])*100))
	}
	return strings.Join(parts, " · ")
}
