package model

import "testing"

func TestTotalCostUSD_BYOKFeeOnlyIsUnknown(t *testing.T) {
	ptr := func(f float64) *float64 { return &f }
	cases := []struct {
		name  string
		usage Usage
		want  float64
		known bool
	}{
		{
			name:  "byok fee only without cost details",
			usage: Usage{PromptTokens: 10, CompletionTokens: 5, IsBYOK: true, Cost: ptr(0)},
			want:  0,
			known: false,
		},
		{
			name:  "byok fee only with zero upstream cost",
			usage: Usage{IsBYOK: true, Cost: ptr(0), CostDetails: &UsageCostDetails{UpstreamInferenceCost: 0}},
			want:  0,
			known: false,
		},
		{
			name:  "byok with negative upstream cost",
			usage: Usage{IsBYOK: true, Cost: ptr(0.01), CostDetails: &UsageCostDetails{UpstreamInferenceCost: -0.25}},
			want:  0,
			known: false,
		},
		{
			name:  "byok fee plus upstream cost",
			usage: Usage{IsBYOK: true, Cost: ptr(0.125), CostDetails: &UsageCostDetails{UpstreamInferenceCost: 0.25}},
			want:  0.375,
			known: true,
		},
		{
			name:  "byok zero fee plus upstream cost",
			usage: Usage{IsBYOK: true, Cost: ptr(0), CostDetails: &UsageCostDetails{UpstreamInferenceCost: 0.25}},
			want:  0.25,
			known: true,
		},
		{
			name:  "byok without reported cost stays unknown even with upstream",
			usage: Usage{IsBYOK: true, CostDetails: &UsageCostDetails{UpstreamInferenceCost: 0.25}},
			want:  0,
			known: false,
		},
		{
			name:  "non-byok free model zero cost is known",
			usage: Usage{PromptTokens: 10, CompletionTokens: 5, Cost: ptr(0)},
			want:  0,
			known: true,
		},
		{
			name:  "non-byok reported cost is known and ignores cost details",
			usage: Usage{Cost: ptr(0.12), CostDetails: &UsageCostDetails{UpstreamInferenceCost: 9}},
			want:  0.12,
			known: true,
		},
		{
			name:  "non-byok without reported cost is unknown",
			usage: Usage{PromptTokens: 10, CompletionTokens: 5},
			want:  0,
			known: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, known := tc.usage.TotalCostUSD()
			if got != tc.want || known != tc.known {
				t.Fatalf("TotalCostUSD() = (%v, %v), want (%v, %v)", got, known, tc.want, tc.known)
			}
		})
	}
}
