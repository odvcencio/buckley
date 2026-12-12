package commands

import (
	"strings"
	"testing"
)

func TestProjectPRContextEvidenceBodies_TinyCapKeepsFirstOnly(t *testing.T) {
	evidence := []PRContextEvidence{
		{Title: "first", Body: "FAIL"},
		{Title: "second", Body: "PASS"},
		{Title: "third", Body: "PASS"},
	}
	projectPRContextEvidenceBodies(evidence, 1)
	if evidence[0].Body != "FAIL" {
		t.Fatalf("first body = %q, want FAIL", evidence[0].Body)
	}
	if evidence[1].Body != "" || evidence[2].Body != "" {
		t.Fatalf("later bodies = %q, %q, want empty", evidence[1].Body, evidence[2].Body)
	}
}

func TestProjectPRContextEvidenceBodies_LongHighPriorityKeepsUsefulBody(t *testing.T) {
	evidence := []PRContextEvidence{{Title: "high", Body: "bad check " + strings.Repeat("failing detail ", 30)}}
	for i := 0; i < 20; i++ {
		evidence = append(evidence, PRContextEvidence{Title: "lower", Body: strings.Repeat("lower priority detail ", 20)})
	}
	projectPRContextEvidenceBodies(evidence, 32)
	if !strings.Contains(evidence[0].Body, "bad check") {
		t.Fatalf("high-priority body = %q, want useful bad-check text", evidence[0].Body)
	}
	if strings.TrimSpace(evidence[0].Body) == "…" {
		t.Fatalf("high-priority body is a bare ellipsis")
	}
}

func TestProjectPRContextEvidenceBodies_NeverOverrunsOrBareEllipsis(t *testing.T) {
	for _, capTokens := range []int{0, 1, 2, 3, 5, 8, 16, 32, 64} {
		evidence := []PRContextEvidence{
			{Title: "long", Body: strings.Repeat("long failing evidence ", 30)},
			{Title: "short", Body: "ok"},
			{Title: "short2", Body: "fine"},
		}
		projectPRContextEvidenceBodies(evidence, capTokens)
		total := 0
		for _, item := range evidence {
			total += reviewEstimateTokens(item.Body)
			if strings.TrimSpace(item.Body) == "…" {
				t.Fatalf("cap %d produced bare ellipsis evidence", capTokens)
			}
		}
		if total > capTokens {
			t.Fatalf("cap %d total estimate = %d, overrun", capTokens, total)
		}
	}
}

func TestProjectPRContextEvidenceBodies_NoRoomForLongFirstLaterShortIncluded(t *testing.T) {
	evidence := []PRContextEvidence{
		{Title: "long", Body: strings.Repeat("long failing evidence ", 30)},
		{Title: "short", Body: "x"},
	}
	projectPRContextEvidenceBodies(evidence, 1)
	if evidence[0].Body != "" {
		t.Fatalf("long body = %q, want dropped with no room", evidence[0].Body)
	}
	if evidence[1].Body != "x" {
		t.Fatalf("short body = %q, want x", evidence[1].Body)
	}
}
