package main

import (
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/config"
)

func TestParseReviewCommandOptions_TokenBudgets(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
		check   func(t *testing.T, opts reviewCommandOptions)
	}{
		{
			name: "defaults",
			args: nil,
			check: func(t *testing.T, opts reviewCommandOptions) {
				if opts.maxModelRequests != 0 || opts.outputTokenLimit != 0 || !opts.budgetTokens.IsZero() {
					t.Fatalf("got requests=%d output=%d tokens=%+v, want defaults", opts.maxModelRequests, opts.outputTokenLimit, opts.budgetTokens)
				}
			},
		},
		{
			name: "project parsed",
			args: []string{"--project", "--max-model-requests=12", "--max-output-tokens=4096", "--budget-tokens=2M:200k"},
			check: func(t *testing.T, opts reviewCommandOptions) {
				want := config.TokenBudget{Input: 2000000, Output: 200000}
				if !opts.projectMode || opts.maxModelRequests != 12 || opts.outputTokenLimit != 4096 || opts.budgetTokens != want {
					t.Fatalf("got %+v want requests=12 output=4096 tokens=%+v", opts, want)
				}
			},
		},
		{
			name: "branch parsed",
			args: []string{"--max-model-requests=3", "--max-output-tokens=1024", "--budget-tokens=100k:10k"},
			check: func(t *testing.T, opts reviewCommandOptions) {
				want := config.TokenBudget{Input: 100000, Output: 10000}
				if opts.projectMode || opts.maxModelRequests != 3 || opts.outputTokenLimit != 1024 || opts.budgetTokens != want {
					t.Fatalf("got %+v want requests=3 output=1024 tokens=%+v", opts, want)
				}
			},
		},
		{name: "negative requests", args: []string{"--max-model-requests=-1"}, wantErr: "--max-model-requests must be zero or greater"},
		{name: "negative output", args: []string{"--max-output-tokens=-1"}, wantErr: "--max-output-tokens must be zero or greater"},
		{name: "negative budget", args: []string{"--budget=-1"}, wantErr: "--budget must be zero or greater"},
		{name: "nan budget", args: []string{"--budget=NaN"}, wantErr: "--budget must be zero or greater"},
		{name: "inf budget", args: []string{"--budget=+Inf"}, wantErr: "--budget must be zero or greater"},
		{name: "malformed tokens", args: []string{"--budget-tokens=bogus"}, wantErr: "needs the form"},
		{name: "no-budget with tokens", args: []string{"--no-budget", "--budget-tokens=1k:1k"}, wantErr: "--no-budget cannot be combined with --budget-tokens"},
		{name: "no-budget with budget", args: []string{"--no-budget", "--budget=1"}, wantErr: "--no-budget cannot be combined with --budget"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, err := parseReviewCommandOptions(tt.args)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err=%v want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tt.check(t, opts)
		})
	}
}
