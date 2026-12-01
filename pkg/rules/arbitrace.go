package rules

import (
	"log/slog"
	"strings"

	"m31labs.dev/arbiter/govern"
)

// ArbitraceSummary is a structured summary of a governed Arbiter evaluation trace.
type ArbitraceSummary struct {
	Domain        string                 `json:"domain"`
	TotalSteps    int                    `json:"total_steps"`
	PassedSteps   int                    `json:"passed_steps"`
	FailedSteps   int                    `json:"failed_steps"`
	DeferredSteps int                    `json:"deferred_steps"`
	Steps         []govern.ArbitraceStep `json:"steps,omitempty"`
}

// ArbitraceSink receives structured summaries emitted for governed rule evaluations.
type ArbitraceSink func(ArbitraceSummary)

// SummarizeArbitrace converts an Arbiter governance trace into a detached summary.
func SummarizeArbitrace(domain string, trace *govern.Arbitrace) ArbitraceSummary {
	summary := ArbitraceSummary{
		Domain: strings.TrimSpace(domain),
	}
	if trace == nil {
		return summary
	}
	cloned := trace.Clone()
	summary.TotalSteps = len(cloned.Steps)
	summary.Steps = cloned.Steps
	for _, step := range cloned.Steps {
		switch {
		case strings.EqualFold(strings.TrimSpace(step.Disposition), "deferred"):
			summary.DeferredSteps++
		case step.Result:
			summary.PassedSteps++
		default:
			summary.FailedSteps++
		}
	}
	return summary
}

// RecordArbitrace logs a structured Arbitrace summary and forwards it to sink if set.
func RecordArbitrace(domain string, trace *govern.Arbitrace, sink ArbitraceSink) ArbitraceSummary {
	summary := SummarizeArbitrace(domain, trace)
	slog.Debug("arbiter governed evaluation trace",
		"domain", summary.Domain,
		"total_steps", summary.TotalSteps,
		"passed_steps", summary.PassedSteps,
		"failed_steps", summary.FailedSteps,
		"deferred_steps", summary.DeferredSteps,
	)
	if sink != nil {
		sink(summary)
	}
	return summary
}
