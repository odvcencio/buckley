package gosxui

import (
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
)

func TestReviewsView_RendersNavigationKPIsHistoryAndDecisions(t *testing.T) {
	backend := &testBackend{data: PageData{
		Authenticated: true,
		PrincipalName: "operator",
		Scope:         "operator",
		CanWrite:      true,
		Current:       &SessionView{ID: "run-42", Project: "/tmp/repo", Branch: "main", Status: "active"},
		ReviewStats: ReviewStatsView{
			TotalReviews:  4,
			ApprovalRate:  0.50,
			TotalCostUSD:  0.1842,
			AvgDurationMS: 12400,
			OpenFindings:  3,
		},
		Reviews: []ReviewView{
			{
				ID:                 "rev-1",
				Repository:         "m31labs/buckley",
				Forge:              "github",
				PRNumber:           101,
				HeadSHA:            "abcdef1234567890",
				Incremental:        true,
				Model:              "deepseek/deepseek-v4-pro",
				Verdict:            "APPROVE",
				Confidence:         0.92,
				VerificationStatus: "PASS",
				OpenFindings:       0,
				TotalFindings:      2,
				Tokens:             14500,
				CostUSD:            0.0312,
				DurationMS:         6200,
				CreatedAt:          "Dec 01 · 09:10:00",
			},
			{
				ID:                 "rev-2",
				Repository:         "m31labs/buckley",
				Forge:              "forgejo",
				PRNumber:           102,
				HeadSHA:            "1234567deadbeef",
				Incremental:        false,
				Model:              "openai/gpt-5.5",
				Verdict:            "CHANGES_REQUESTED",
				Confidence:         0.87,
				VerificationStatus: "FAIL",
				OpenFindings:       3,
				TotalFindings:      4,
				Tokens:             28000,
				CostUSD:            0.0950,
				DurationMS:         18500,
				CreatedAt:          "Dec 01 · 09:05:00",
			},
			{
				ID:                 "rev-3",
				Repository:         "m31labs/other",
				Forge:              "gitlab",
				PRNumber:           7,
				HeadSHA:            "7777777aaaa",
				Incremental:        true,
				Model:              "z-ai/glm-5.2",
				Verdict:            "COMMENT",
				VerificationStatus: "SKIPPED",
				OpenFindings:       0,
				TotalFindings:      1,
				Tokens:             5200,
				CostUSD:            0.0120,
				DurationMS:         4100,
				CreatedAt:          "Dec 01 · 08:50:00",
			},
			{
				ID:                 "rev-4",
				Repository:         "m31labs/other",
				Forge:              "github",
				PRNumber:           8,
				HeadSHA:            "9999999bbbb",
				Model:              "z-ai/glm-5.2",
				Verdict:            "INCOMPLETE",
				VerificationStatus: "UNVERIFIED",
				OpenFindings:       0,
				TotalFindings:      0,
				Tokens:             900,
				CostUSD:            0.0020,
				DurationMS:         800,
				CreatedAt:          "Dec 01 · 08:40:00",
			},
		},
		Decisions: DecisionCalibrationView{
			TotalCalls:            10,
			ReviewDepthCalls:      8,
			ReviewDepthDowngrades: 2,
			ReasoningChoices:      2,
			TotalCostUSD:          0.0045,
			ProbabilityAverages: map[string]float64{
				"trivial":  0.60,
				"light":    0.25,
				"standard": 0.10,
				"deep":     0.05,
			},
			Recent: []DecisionGateView{
				{
					Gate:            "review_depth",
					Outcome:         "trivial",
					Downgraded:      true,
					ReasoningBefore: "high",
					ReasoningAfter:  "medium",
					TopProbability:  0.91,
					Probabilities:   map[string]float64{"trivial": 0.91, "light": 0.09},
					CostUSD:         0.0004,
					At:              "Dec 01 · 09:09:00",
				},
				{
					Gate:          "reasoning_choice",
					Outcome:       "medium",
					Probabilities: map[string]float64{"low": 0.15, "medium": 0.70, "high": 0.15},
					CostUSD:       0.0003,
					At:            "Dec 01 · 09:01:00",
				},
			},
		},
	}}

	handler := NewHandler(backend)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost/?view=reviews", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /?view=reviews status=%d", rec.Code)
	}
	body := rec.Body.String()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse rendered HTML: %v", err)
	}

	// Navigation toggle highlights Reviews & Decisions and links back to Sessions.
	activeTab := doc.Find(`nav.topbar-nav a.nav-tab.active`)
	if activeTab.Length() != 1 || !strings.Contains(activeTab.Text(), "Reviews & Decisions") {
		t.Fatalf("expected active Reviews & Decisions nav tab, got %q", activeTab.Text())
	}
	if current, _ := activeTab.Attr("aria-current"); current != "page" {
		t.Fatalf("active tab aria-current=%q, want page", current)
	}
	if doc.Find(`nav.topbar-nav a[href="/?session=run-42"]`).Length() != 1 {
		t.Fatalf("expected Sessions nav link preserving current session")
	}

	// KPI summary strip renders all 5 KPIs.
	kpis := doc.Find(".kpi-strip .kpi-card")
	if kpis.Length() != 5 {
		t.Fatalf("kpi cards = %d, want 5", kpis.Length())
	}
	for _, want := range []string{"4", "50.0%", "3", "$0.1842", "12.4s"} {
		if !strings.Contains(doc.Find(".kpi-strip").Text(), want) {
			t.Errorf("KPI strip missing %q; text=%q", want, doc.Find(".kpi-strip").Text())
		}
	}

	// Review history table renders rows and verdict/incremental/verification badges.
	if rows := doc.Find(".reviews-panel tbody tr").Length(); rows != 4 {
		t.Fatalf("review rows = %d, want 4", rows)
	}
	for _, selector := range []string{
		".badge-approve",
		".badge-changes-requested",
		".badge-comment",
		".badge-incomplete",
		".badge-incremental",
		".findings-open",
	} {
		if doc.Find(selector).Length() == 0 {
			t.Errorf("expected selector %s in reviews table", selector)
		}
	}
	for _, want := range []string{
		"m31labs/buckley #101",
		"abcdef1",
		"INCREMENTAL",
		"APPROVE",
		"CHANGES_REQUESTED",
		"COMMENT",
		"INCOMPLETE",
		"3 open / 4 total",
		"$0.0312",
		"14.5k tok",
		"Dec 01 · 09:10:00",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reviews view missing %q", want)
		}
	}

	// Decisions API Calibration card renders summary, probability bars, and recent rows.
	decisionsText := doc.Find(".decisions-panel").Text()
	for _, want := range []string{
		"DECISIONS API CALIBRATION",
		"$0.0045",
		"2 (25.0%)",
		"review_depth",
		"high -> medium",
		"reasoning_choice",
		"trivial 91%",
	} {
		if !strings.Contains(decisionsText, want) {
			t.Errorf("decisions card missing %q; text=%q", want, decisionsText)
		}
	}
	if probRows := doc.Find(".decisions-panel .prob-row").Length(); probRows != 4 {
		t.Fatalf("probability distribution rows = %d, want 4", probRows)
	}
	if gateRows := doc.Find(".decisions-panel .decision-table tbody tr").Length(); gateRows != 2 {
		t.Fatalf("decision gate rows = %d, want 2", gateRows)
	}
}

func TestReviewsView_EmptyStates(t *testing.T) {
	backend := &testBackend{data: PageData{
		Authenticated: true,
		PrincipalName: "viewer",
		Scope:         "viewer",
	}}
	handler := NewHandler(backend)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost/?view=reviews", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /?view=reviews status=%d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"No automated pull request reviews recorded yet.",
		"No Decisions API gate records found yet.",
		"0.0%",
		"$0.0000",
		"0ms",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("empty reviews view missing %q", want)
		}
	}
}

func TestReviewsView_EscapesUntrustedHTML(t *testing.T) {
	xss := `<script>alert("xss")</script>`
	attrBreak := `" onmouseover="alert(1)`

	backend := &testBackend{data: PageData{
		Authenticated: true,
		PrincipalName: "operator",
		Scope:         "operator",
		Reviews: []ReviewView{
			{
				ID:                 attrBreak,
				Repository:         xss,
				Forge:              xss,
				PRNumber:           99,
				HeadSHA:            xss,
				Model:              xss,
				Verdict:            xss,
				VerificationStatus: xss,
				CreatedAt:          xss,
			},
		},
		Decisions: DecisionCalibrationView{
			TotalCalls: 1,
			Recent: []DecisionGateView{
				{
					Gate:            xss,
					Outcome:         xss,
					Downgraded:      true,
					ReasoningBefore: xss,
					ReasoningAfter:  xss,
					Error:           xss,
					Probabilities:   map[string]float64{xss: 0.9},
					At:              xss,
				},
			},
		},
	}}

	rec := httptest.NewRecorder()
	NewHandler(backend).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost/?view=reviews", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, `<script>alert("xss")</script>`) {
		t.Fatalf("raw script tag was not escaped in Reviews view")
	}
	if strings.Contains(body, `" onmouseover="alert(1)`) {
		t.Fatalf("raw attribute breakout was not escaped in Reviews view")
	}
	if !strings.Contains(body, "&lt;script&gt;alert") {
		t.Fatalf("expected escaped script text in output")
	}
}

func TestComputeReviewStats_FallbackAndEdgeCases(t *testing.T) {
	if got := ComputeReviewStats(nil); got != (ReviewStatsView{}) {
		t.Fatalf("empty stats = %+v, want zero", got)
	}
	stats := ComputeReviewStats([]ReviewView{
		{Verdict: "APPROVE", CostUSD: 0.10, DurationMS: 2000, OpenFindings: 0},
		{Verdict: "CHANGES_REQUESTED", CostUSD: 0.30, DurationMS: 4000, OpenFindings: 2},
		{Verdict: "approve", CostUSD: math.NaN(), DurationMS: -50, OpenFindings: -1},
	})
	if stats.TotalReviews != 3 {
		t.Errorf("TotalReviews = %d, want 3", stats.TotalReviews)
	}
	if math.Abs(stats.ApprovalRate-(2.0/3.0)) > 1e-9 {
		t.Errorf("ApprovalRate = %v, want 2/3", stats.ApprovalRate)
	}
	if math.Abs(stats.TotalCostUSD-0.40) > 1e-9 {
		t.Errorf("TotalCostUSD = %v, want 0.40", stats.TotalCostUSD)
	}
	if stats.AvgDurationMS != 2000 {
		t.Errorf("AvgDurationMS = %d, want 2000", stats.AvgDurationMS)
	}
	if stats.OpenFindings != 2 {
		t.Errorf("OpenFindings = %d, want 2", stats.OpenFindings)
	}
}

func TestParseDecisionsLog_Scenarios(t *testing.T) {
	tests := []struct {
		name           string
		content        string
		maxRecent      int
		wantCalls      int
		wantDepthCalls int
		wantDowngrades int
		wantChoices    int
		wantErrors     int
		wantCost       float64
		wantRecentLen  int
		wantFirstGate  string
		wantFirstOut   string
	}{
		{
			name:      "empty log",
			content:   "\n   \n",
			maxRecent: 10,
		},
		{
			name: "mixed gates errors and malformed lines",
			content: strings.Join([]string{
				`not-json-at-all`,
				`{"gate":"review_depth","at":"2026-12-01T09:00:00Z","score":"trivial","probabilities":{"trivial":0.92,"light":0.06,"standard":0.02},"cost":0.0002,"reasoning_before":"high","reasoning_after":"medium"}`,
				`{"gate":"review_depth","at":"2026-12-01T09:01:00Z","score":"deep","probabilities":{"trivial":0.02,"deep":0.88},"cost":0.0003,"reasoning_after":"high"}`,
				`{"gate":"reasoning_choice","at":"2026-12-01T09:02:00Z","choice":"low","probabilities":{"low":0.80,"medium":0.15,"high":0.05},"cost":0.0001}`,
				`{"gate":"review_depth","at":"2026-12-01T09:03:00Z","error":"timeout after 2s"}`,
				`{"missing_gate":true}`,
			}, "\n"),
			maxRecent:      2,
			wantCalls:      4,
			wantDepthCalls: 3,
			wantDowngrades: 1,
			wantChoices:    1,
			wantErrors:     1,
			wantCost:       0.0006,
			wantRecentLen:  2,
			wantFirstGate:  "review_depth",
			wantFirstOut:   "error",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseDecisionsLog(strings.NewReader(tc.content), tc.maxRecent)
			if err != nil {
				t.Fatalf("ParseDecisionsLog error: %v", err)
			}
			if got.TotalCalls != tc.wantCalls {
				t.Errorf("TotalCalls = %d, want %d", got.TotalCalls, tc.wantCalls)
			}
			if got.ReviewDepthCalls != tc.wantDepthCalls {
				t.Errorf("ReviewDepthCalls = %d, want %d", got.ReviewDepthCalls, tc.wantDepthCalls)
			}
			if got.ReviewDepthDowngrades != tc.wantDowngrades {
				t.Errorf("ReviewDepthDowngrades = %d, want %d", got.ReviewDepthDowngrades, tc.wantDowngrades)
			}
			if got.ReasoningChoices != tc.wantChoices {
				t.Errorf("ReasoningChoices = %d, want %d", got.ReasoningChoices, tc.wantChoices)
			}
			if got.ErrorCount != tc.wantErrors {
				t.Errorf("ErrorCount = %d, want %d", got.ErrorCount, tc.wantErrors)
			}
			if math.Abs(got.TotalCostUSD-tc.wantCost) > 1e-9 {
				t.Errorf("TotalCostUSD = %v, want %v", got.TotalCostUSD, tc.wantCost)
			}
			if len(got.Recent) != tc.wantRecentLen {
				t.Fatalf("len(Recent) = %d, want %d", len(got.Recent), tc.wantRecentLen)
			}
			if tc.wantRecentLen > 0 {
				if got.Recent[0].Gate != tc.wantFirstGate || got.Recent[0].Outcome != tc.wantFirstOut {
					t.Errorf("Recent[0] = %+v, want gate=%q outcome=%q", got.Recent[0], tc.wantFirstGate, tc.wantFirstOut)
				}
			}
		})
	}
}

func TestLoadDecisionsCalibration_FileHandling(t *testing.T) {
	dir := t.TempDir()

	// Missing file returns zero calibration gracefully.
	missing, err := LoadDecisionsCalibration(filepath.Join(dir, "does-not-exist.jsonl"), 10)
	if err != nil {
		t.Fatalf("missing file returned error: %v", err)
	}
	if missing.TotalCalls != 0 || len(missing.Recent) != 0 {
		t.Fatalf("missing file returned non-empty calibration: %+v", missing)
	}

	// Existing file loads and computes probability averages.
	logPath := filepath.Join(dir, "decisions.jsonl")
	raw := strings.Join([]string{
		`{"gate":"review_depth","at":"2026-12-01T09:00:00Z","score":"trivial","probabilities":{"trivial":0.90,"light":0.10},"cost":0.0005,"reasoning_before":"high","reasoning_after":"medium"}`,
		`{"gate":"review_depth","at":"2026-12-01T09:05:00Z","score":"light","probabilities":{"trivial":0.30,"light":0.70},"cost":0.0005,"reasoning_after":"high"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write decisions log: %v", err)
	}

	got, err := LoadDecisionsCalibration(logPath, 10)
	if err != nil {
		t.Fatalf("LoadDecisionsCalibration: %v", err)
	}
	if got.TotalCalls != 2 || got.ReviewDepthDowngrades != 1 {
		t.Fatalf("unexpected counts: %+v", got)
	}
	if math.Abs(got.ProbabilityAverages["trivial"]-0.60) > 1e-9 {
		t.Errorf("avg trivial prob = %v, want 0.60", got.ProbabilityAverages["trivial"])
	}
	if math.Abs(got.ProbabilityAverages["light"]-0.40) > 1e-9 {
		t.Errorf("avg light prob = %v, want 0.40", got.ProbabilityAverages["light"])
	}
}
