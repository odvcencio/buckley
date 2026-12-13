package subagent

import (
	"encoding/base64"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func validEnvelope() DelegationEnvelope {
	return DelegationEnvelope{
		ParentSwarmID:     "swarm-1",
		ParentSocket:      "/tmp/parent.sock",
		TraceID:           "trace-1",
		WorkerID:          "worker-1",
		ScratchDir:        "/tmp/scratch-1",
		ScratchDisabled:   false,
		RemainingRequests: 100,
		RemainingCostUSD:  10.50,
		DeadlineUnix:      2000000000,
		AllowedRoots:      []string{"/work/project", "/work/shared"},
		Depth:             1,
		MaxDepth:          4,
	}
}

func TestDefaultMaxConcurrent_Is32(t *testing.T) {
	if DefaultMaxConcurrent != 32 {
		t.Fatalf("DefaultMaxConcurrent=%d want 32", DefaultMaxConcurrent)
	}
}

func TestEncodeDecodeEnvelope_RoundTrip(t *testing.T) {
	want := validEnvelope()
	want.ScratchDisabled = true

	enc, err := EncodeEnvelope(want)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if enc == "" || strings.Contains(enc, " ") {
		t.Fatalf("encoded envelope %q is empty or contains whitespace", enc)
	}

	got, err := DecodeEnvelope(enc)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("roundtrip mismatch\n got: %+v\nwant: %+v", got, want)
	}
}

func TestEncodeDecodeEnvelope_EmptyRoundTrip(t *testing.T) {
	enc, err := EncodeEnvelope(DelegationEnvelope{})
	if err != nil {
		t.Fatalf("encode empty: %v", err)
	}
	got, err := DecodeEnvelope(enc)
	if err != nil {
		t.Fatalf("decode empty envelope: %v", err)
	}
	if !reflect.DeepEqual(got, DelegationEnvelope{}) {
		t.Fatalf("got %+v want zero envelope", got)
	}
}

func TestDecodeEnvelope_PlainJSON(t *testing.T) {
	got, err := DecodeEnvelope(`{"parent_swarm_id":"s1","trace_id":"t1","remaining_requests":7,"remaining_cost_usd":1.25,"deadline_unix":1700000000,"allowed_roots":["/work"],"depth":2,"max_depth":5}`)
	if err != nil {
		t.Fatalf("decode plain JSON: %v", err)
	}
	want := DelegationEnvelope{
		ParentSwarmID:     "s1",
		TraceID:           "t1",
		RemainingRequests: 7,
		RemainingCostUSD:  1.25,
		DeadlineUnix:      1700000000,
		AllowedRoots:      []string{"/work"},
		Depth:             2,
		MaxDepth:          5,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestDecodeEnvelope_Malformed(t *testing.T) {
	b64 := base64.RawURLEncoding.EncodeToString
	cases := []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"whitespace", "  \n\t"},
		{"not base64 or json", "!!!not-an-envelope!!!"},
		{"base64 of non-json", b64([]byte("not json"))},
		{"base64 of json array", b64([]byte(`[1,2,3]`))},
		{"negative depth", b64([]byte(`{"depth":-1}`))},
		{"negative max depth", b64([]byte(`{"max_depth":-1}`))},
		{"depth exceeding max depth", b64([]byte(`{"depth":3,"max_depth":2}`))},
		{"negative requests", b64([]byte(`{"remaining_requests":-1}`))},
		{"negative cost", b64([]byte(`{"remaining_cost_usd":-0.01}`))},
		{"negative deadline", b64([]byte(`{"deadline_unix":-1}`))},
		{"unknown field", b64([]byte(`{"bogus_field":1}`))},
		{"empty root entry", b64([]byte(`{"allowed_roots":[""]}`))},
		{"trailing data", `{} {}`},
		{"truncated base64 json", b64([]byte(`{"depth":`))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := DecodeEnvelope(tc.value); err == nil {
				t.Fatalf("DecodeEnvelope(%q)=%+v want error", tc.value, got)
			}
		})
	}
}

func TestEncodeEnvelope_Invalid(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*DelegationEnvelope)
	}{
		{"negative requests", func(e *DelegationEnvelope) { e.RemainingRequests = -1 }},
		{"negative cost", func(e *DelegationEnvelope) { e.RemainingCostUSD = -1 }},
		{"NaN cost", func(e *DelegationEnvelope) { e.RemainingCostUSD = math.NaN() }},
		{"infinite cost", func(e *DelegationEnvelope) { e.RemainingCostUSD = math.Inf(1) }},
		{"negative depth", func(e *DelegationEnvelope) { e.Depth = -1 }},
		{"negative max depth", func(e *DelegationEnvelope) { e.MaxDepth = -1 }},
		{"depth exceeding max depth", func(e *DelegationEnvelope) { e.Depth = 5 }},
		{"negative deadline", func(e *DelegationEnvelope) { e.DeadlineUnix = -1 }},
		{"empty root", func(e *DelegationEnvelope) { e.AllowedRoots = []string{"  "} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := validEnvelope()
			tc.mutate(&e)
			if enc, err := EncodeEnvelope(e); err == nil {
				t.Fatalf("EncodeEnvelope=%q want error", enc)
			}
		})
	}
}

func TestEnvelopeFromEnv_Absent(t *testing.T) {
	orig, hadOrig := os.LookupEnv(ChildEnvelopeEnv)
	if err := os.Unsetenv(ChildEnvelopeEnv); err != nil {
		t.Fatalf("unsetenv: %v", err)
	}
	t.Cleanup(func() {
		if hadOrig {
			_ = os.Setenv(ChildEnvelopeEnv, orig)
		} else {
			_ = os.Unsetenv(ChildEnvelopeEnv)
		}
	})

	got, present, err := EnvelopeFromEnv()
	if err != nil || present {
		t.Fatalf("EnvelopeFromEnv present=%v err=%v want absent", present, err)
	}
	if !reflect.DeepEqual(got, DelegationEnvelope{}) {
		t.Fatalf("got %+v want zero envelope", got)
	}
}

func TestEnvelopeFromEnv_Present(t *testing.T) {
	want := validEnvelope()
	enc, err := EncodeEnvelope(want)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	t.Setenv(ChildEnvelopeEnv, enc)

	got, present, err := EnvelopeFromEnv()
	if err != nil || !present {
		t.Fatalf("EnvelopeFromEnv present=%v err=%v", present, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestEnvelopeFromEnv_MalformedFailsClosed(t *testing.T) {
	t.Setenv(ChildEnvelopeEnv, "!!!not-an-envelope!!!")

	got, present, err := EnvelopeFromEnv()
	if err == nil {
		t.Fatalf("EnvelopeFromEnv=%+v present=%v want error", got, present)
	}
	if !present {
		t.Fatalf("present=false want true for a set-but-malformed envelope")
	}
	if !reflect.DeepEqual(got, DelegationEnvelope{}) {
		t.Fatalf("got %+v want zero envelope on error", got)
	}
}

func TestDelegationEnvelopeAttenuate_TightensAllBounds(t *testing.T) {
	parent := validEnvelope()
	childDeadline := time.Unix(parent.DeadlineUnix-3600, 0).UTC()

	got, err := parent.Attenuate(40, 2.50, childDeadline, []string{"/work/project/pkg"})
	if err != nil {
		t.Fatalf("attenuate: %v", err)
	}

	want := parent
	want.RemainingRequests = 40
	want.RemainingCostUSD = 2.50
	want.DeadlineUnix = parent.DeadlineUnix - 3600
	want.AllowedRoots = []string{"/work/project/pkg"}
	want.Depth = parent.Depth + 1
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestDelegationEnvelopeAttenuate_ClampsExceedingNumericBounds(t *testing.T) {
	parent := validEnvelope()
	future := time.Unix(parent.DeadlineUnix+9999, 0).UTC()

	got, err := parent.Attenuate(250, 99.50, future, nil)
	if err != nil {
		t.Fatalf("attenuate: %v", err)
	}
	if got.RemainingRequests != parent.RemainingRequests {
		t.Fatalf("RemainingRequests=%d want clamped to parent %d", got.RemainingRequests, parent.RemainingRequests)
	}
	if got.RemainingCostUSD != parent.RemainingCostUSD {
		t.Fatalf("RemainingCostUSD=%v want clamped to parent %v", got.RemainingCostUSD, parent.RemainingCostUSD)
	}
	if got.DeadlineUnix != parent.DeadlineUnix {
		t.Fatalf("DeadlineUnix=%d want clamped to parent %d", got.DeadlineUnix, parent.DeadlineUnix)
	}
	if got.Depth != parent.Depth+1 {
		t.Fatalf("Depth=%d want %d", got.Depth, parent.Depth+1)
	}
}

func TestDelegationEnvelopeAttenuate_ZeroChildLimitsInheritParent(t *testing.T) {
	parent := validEnvelope()

	got, err := parent.Attenuate(0, 0, time.Time{}, nil)
	if err != nil {
		t.Fatalf("attenuate: %v", err)
	}
	if got.RemainingRequests != parent.RemainingRequests ||
		got.RemainingCostUSD != parent.RemainingCostUSD ||
		got.DeadlineUnix != parent.DeadlineUnix {
		t.Fatalf("zero child limits did not inherit parent bounds: %+v vs parent %+v", got, parent)
	}
	if !reflect.DeepEqual(got.AllowedRoots, parent.AllowedRoots) {
		t.Fatalf("AllowedRoots=%v want inherited %v", got.AllowedRoots, parent.AllowedRoots)
	}
}

func TestDelegationEnvelopeAttenuate_ChainedClampsToIntermediate(t *testing.T) {
	parent := validEnvelope() // 100 requests, $10.50

	child, err := parent.Attenuate(40, 3.00, time.Time{}, nil)
	if err != nil {
		t.Fatalf("attenuate child: %v", err)
	}
	grandchild, err := child.Attenuate(80, 9.00, time.Time{}, nil)
	if err != nil {
		t.Fatalf("attenuate grandchild: %v", err)
	}
	if grandchild.RemainingRequests != 40 || grandchild.RemainingCostUSD != 3.00 {
		t.Fatalf("grandchild bounds=%d/%v want clamped to child 40/3", grandchild.RemainingRequests, grandchild.RemainingCostUSD)
	}
	if grandchild.Depth != parent.Depth+2 {
		t.Fatalf("Depth=%d want %d", grandchild.Depth, parent.Depth+2)
	}
}

func TestDelegationEnvelopeAttenuate_DepthLimit(t *testing.T) {
	cases := []struct {
		name       string
		depth      int
		maxDepth   int
		wantErr    bool
		wantDepth  int
	}{
		{name: "at limit cannot delegate", depth: 4, maxDepth: 4, wantErr: true},
		{name: "below limit delegates to limit", depth: 3, maxDepth: 4, wantDepth: 4},
		{name: "zero max depth is unlimited", depth: 99, maxDepth: 0, wantDepth: 100},
		{name: "root delegates", depth: 0, maxDepth: 1, wantDepth: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := validEnvelope()
			parent.Depth = tc.depth
			parent.MaxDepth = tc.maxDepth

			got, err := parent.Attenuate(1, 0, time.Time{}, nil)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("attenuate depth=%d maxDepth=%d =%+v want error", tc.depth, tc.maxDepth, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("attenuate: %v", err)
			}
			if got.Depth != tc.wantDepth {
				t.Fatalf("Depth=%d want %d", got.Depth, tc.wantDepth)
			}
			if got.MaxDepth != tc.maxDepth {
				t.Fatalf("MaxDepth=%d want inherited %d", got.MaxDepth, tc.maxDepth)
			}
		})
	}
}

func TestDelegationEnvelopeAttenuate_RootContainment(t *testing.T) {
	cases := []struct {
		name        string
		parentRoots []string
		childRoots  []string
		wantErr     bool
		wantRoots   []string
	}{
		{name: "equal root allowed", parentRoots: []string{"/work/project"}, childRoots: []string{"/work/project"}, wantRoots: []string{"/work/project"}},
		{name: "subdirectory allowed", parentRoots: []string{"/work/project"}, childRoots: []string{"/work/project/pkg/subagent"}, wantRoots: []string{"/work/project/pkg/subagent"}},
		{name: "trailing slash subdirectory allowed", parentRoots: []string{"/work/project/"}, childRoots: []string{"/work/project/pkg/"}, wantErr: false},
		{name: "second parent root allowed", parentRoots: []string{"/work/project", "/work/shared"}, childRoots: []string{"/work/shared"}, wantRoots: []string{"/work/shared"}},
		{name: "sibling with common prefix rejected", parentRoots: []string{"/work/project"}, childRoots: []string{"/work/project2"}, wantErr: true},
		{name: "outside root rejected", parentRoots: []string{"/work/project"}, childRoots: []string{"/etc"}, wantErr: true},
		{name: "dotdot escape rejected", parentRoots: []string{"/work/project"}, childRoots: []string{"/work/project/../secret"}, wantErr: true},
		{name: "parent of root rejected", parentRoots: []string{"/work/project/pkg"}, childRoots: []string{"/work/project"}, wantErr: true},
		{name: "mixed inside and outside rejected", parentRoots: []string{"/work/project"}, childRoots: []string{"/work/project/pkg", "/etc"}, wantErr: true},
		{name: "relative subdirectory allowed", parentRoots: []string{"pkg/subagent"}, childRoots: []string{"pkg/subagent/nested"}, wantRoots: []string{"pkg/subagent/nested"}},
		{name: "relative sibling rejected", parentRoots: []string{"pkg/subagent"}, childRoots: []string{"pkg/other"}, wantErr: true},
		{name: "relative root cannot absorb absolute child", parentRoots: []string{"pkg"}, childRoots: []string{"/etc"}, wantErr: true},
		{name: "empty child roots inherit parent", parentRoots: []string{"/work/project"}, childRoots: nil, wantRoots: []string{"/work/project"}},
		{name: "empty parent roots accept any child", parentRoots: nil, childRoots: []string{"/anywhere/at/all"}, wantRoots: []string{"/anywhere/at/all"}},
		{name: "both empty stays empty", parentRoots: nil, childRoots: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := validEnvelope()
			parent.AllowedRoots = tc.parentRoots

			got, err := parent.Attenuate(1, 0, time.Time{}, tc.childRoots)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("attenuate roots=%v =%+v want error", tc.childRoots, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("attenuate roots=%v: %v", tc.childRoots, err)
			}
			if tc.wantRoots != nil && !reflect.DeepEqual(got.AllowedRoots, tc.wantRoots) {
				t.Fatalf("AllowedRoots=%v want %v", got.AllowedRoots, tc.wantRoots)
			}
		})
	}
}

func TestDelegationEnvelopeAttenuate_DoesNotAliasRoots(t *testing.T) {
	parent := validEnvelope()

	child, err := parent.Attenuate(1, 0, time.Time{}, nil)
	if err != nil {
		t.Fatalf("attenuate: %v", err)
	}
	child.AllowedRoots[0] = "/mutated"
	if parent.AllowedRoots[0] == "/mutated" {
		t.Fatalf("mutating child AllowedRoots mutated parent: %v", parent.AllowedRoots)
	}

	childRoots := []string{"/work/project/pkg"}
	child2, err := parent.Attenuate(1, 0, time.Time{}, childRoots)
	if err != nil {
		t.Fatalf("attenuate with roots: %v", err)
	}
	childRoots[0] = "/mutated"
	if child2.AllowedRoots[0] == "/mutated" {
		t.Fatalf("mutating input childRoots mutated envelope: %v", child2.AllowedRoots)
	}
}

func TestDelegationEnvelopeAttenuate_InvalidInputs(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*DelegationEnvelope)
		childReq   int
		childCost  float64
		childRoots []string
	}{
		{name: "negative child requests", childReq: -1},
		{name: "negative child cost", childCost: -0.01},
		{name: "NaN child cost", childCost: math.NaN()},
		{name: "infinite child cost", childCost: math.Inf(1)},
		{name: "empty child root entry", childRoots: []string{"/work/project", " "}},
		{name: "invalid parent requests", mutate: func(e *DelegationEnvelope) { e.RemainingRequests = -1 }},
		{name: "invalid parent depth beyond max", mutate: func(e *DelegationEnvelope) { e.Depth = 9 }},
		{name: "invalid parent cost", mutate: func(e *DelegationEnvelope) { e.RemainingCostUSD = math.NaN() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := validEnvelope()
			if tc.mutate != nil {
				tc.mutate(&parent)
			}
			if got, err := parent.Attenuate(tc.childReq, tc.childCost, time.Time{}, tc.childRoots); err == nil {
				t.Fatalf("attenuate=%+v want error", got)
			}
		})
	}
}

func TestDelegationEnvelopeAttenuate_UnlimitedParentBounds(t *testing.T) {
	parent := DelegationEnvelope{Depth: 0, MaxDepth: 0}
	deadline := time.Unix(1800000000, 0).UTC()

	got, err := parent.Attenuate(25, 4.25, deadline, []string{"/work"})
	if err != nil {
		t.Fatalf("attenuate: %v", err)
	}
	if got.RemainingRequests != 25 || got.RemainingCostUSD != 4.25 || got.DeadlineUnix != 1800000000 {
		t.Fatalf("got %+v want child-set bounds on unlimited parent", got)
	}
	if got.Depth != 1 {
		t.Fatalf("Depth=%d want 1", got.Depth)
	}
}

func TestDelegationEnvelopeAttenuate_ZeroParentDeadlineStaysUnset(t *testing.T) {
	parent := validEnvelope()
	parent.DeadlineUnix = 0

	got, err := parent.Attenuate(1, 0, time.Time{}, nil)
	if err != nil {
		t.Fatalf("attenuate: %v", err)
	}
	if got.DeadlineUnix != 0 {
		t.Fatalf("DeadlineUnix=%d want 0 (unset)", got.DeadlineUnix)
	}
}
