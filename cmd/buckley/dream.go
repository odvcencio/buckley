package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"m31labs.dev/buckley/pkg/dream"
)

// runDreamCommand analyzes a codebase and suggests architectural improvements.
func runDreamCommand(args []string) error {
	return runDreamCommandTo(args, os.Stdout)
}

func runDreamCommandTo(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("dream", flag.ContinueOnError)
	fs.SetOutput(out)
	rootDir := fs.String("dir", "", "Root directory to analyze (default: current directory)")
	showIdeas := fs.Bool("ideas", false, "Generate improvement ideas based on analysis")
	showPlan := fs.Bool("plan", false, "Generate a prioritized actionable improvement plan summary")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Determine root directory
	dir := *rootDir
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("get working directory: %w", err)
		}
	}

	// Create analyzer
	analyzer := dream.NewAnalyzer(dir)

	// Run analysis
	fmt.Fprintf(out, "Analyzing codebase at %s...\n\n", dir)
	analysis, err := analyzer.Analyze()
	if err != nil {
		return fmt.Errorf("analysis failed: %w", err)
	}

	// Display results
	fmt.Fprintln(out, "📊 Codebase Analysis")
	fmt.Fprintln(out, strings.Repeat("─", 50))
	fmt.Fprintf(out, "\n📁 Structure:\n")
	fmt.Fprintf(out, "   Total files: %d\n", analysis.TotalFiles)
	fmt.Fprintf(out, "   Total lines: %d\n", analysis.TotalLines)
	fmt.Fprintf(out, "   Packages: %d\n", len(analysis.PackageStructure))

	if len(analysis.Languages) > 0 {
		fmt.Fprintf(out, "\n💻 Languages:\n")
		langs := make([]string, 0, len(analysis.Languages))
		for lang := range analysis.Languages {
			langs = append(langs, lang)
		}
		sort.Strings(langs)
		for _, lang := range langs {
			fmt.Fprintf(out, "   %s: %d files\n", lang, analysis.Languages[lang])
		}
	}

	if len(analysis.EntryPoints) > 0 {
		fmt.Fprintf(out, "\n🚀 Entry Points:\n")
		for _, ep := range analysis.EntryPoints {
			fmt.Fprintf(out, "   %s\n", ep)
		}
	}

	fmt.Fprintf(out, "\n🏗  Architecture:\n")
	fmt.Fprintf(out, "   Type: %s (confidence: %.0f%%)\n", analysis.Architecture.Type, analysis.Architecture.Confidence*100)
	if len(analysis.Architecture.Indicators) > 0 {
		fmt.Fprintf(out, "   Indicators:\n")
		for _, ind := range analysis.Architecture.Indicators {
			fmt.Fprintf(out, "     - %s\n", ind)
		}
	}

	if len(analysis.Gaps) > 0 {
		fmt.Fprintf(out, "\n⚠️  Gaps Identified:\n")
		for _, gap := range analysis.Gaps {
			icon := "○"
			switch gap.Severity {
			case "critical":
				icon = "🔴"
			case "important":
				icon = "🟡"
			case "nice-to-have":
				icon = "🟢"
			}
			fmt.Fprintf(out, "   %s [%s] %s: %s\n", icon, gap.Category, gap.Severity, gap.Description)
			fmt.Fprintf(out, "      → %s\n", gap.Suggestion)
		}
	} else {
		fmt.Fprintln(out, "\n✅ No significant gaps detected!")
	}

	var ideas []dream.DreamIdea
	if *showIdeas || *showPlan {
		generator := dream.NewGenerator(analysis)
		ideas = generator.GenerateIdeas()
	}

	// Generate improvement ideas if requested
	if *showIdeas && len(ideas) > 0 {
		fmt.Fprintf(out, "\n💡 Improvement Ideas\n")
		fmt.Fprintln(out, strings.Repeat("─", 50))
		for _, idea := range ideas {
			fmt.Fprintf(out, "\n%s\n", dream.FormatIdea(idea))
		}
	}

	// Generate actionable prioritized plan summary if requested
	if *showPlan {
		renderDreamPlanSummary(out, analysis, ideas)
	}

	return nil
}

func renderDreamPlanSummary(out io.Writer, analysis *dream.CodebaseAnalysis, ideas []dream.DreamIdea) {
	fmt.Fprintf(out, "\n🗺  Actionable Improvement Plan\n")
	fmt.Fprintln(out, strings.Repeat("─", 50))

	step := 1
	severityRank := map[string]int{
		"critical":     0,
		"important":    1,
		"nice-to-have": 2,
	}

	sortedGaps := append([]dream.Gap(nil), analysis.Gaps...)
	sort.SliceStable(sortedGaps, func(i, j int) bool {
		ri, okI := severityRank[sortedGaps[i].Severity]
		if !okI {
			ri = 3
		}
		rj, okJ := severityRank[sortedGaps[j].Severity]
		if !okJ {
			rj = 3
		}
		return ri < rj
	})

	for _, gap := range sortedGaps {
		fmt.Fprintf(out, "%d. [%s/%s] %s\n", step, strings.ToUpper(gap.Severity), gap.Category, gap.Description)
		if strings.TrimSpace(gap.Suggestion) != "" {
			fmt.Fprintf(out, "   Action: %s\n", gap.Suggestion)
		}
		step++
	}

	maxIdeas := 3
	if len(ideas) < maxIdeas {
		maxIdeas = len(ideas)
	}
	for _, idea := range ideas[:maxIdeas] {
		effort := idea.Effort
		if effort == "" {
			effort = "medium"
		}
		fmt.Fprintf(out, "%d. [%s · effort:%s] %s — %s\n", step, idea.Category, effort, idea.Title, idea.Description)
		step++
	}

	if step == 1 {
		fmt.Fprintln(out, "No immediate plan actions required.")
		return
	}

	fmt.Fprintln(out, "\nNext step: run `buckley plan <feature-name> \"<goal>\"` to turn any item into a tracked execution plan.")
}
