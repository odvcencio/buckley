package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/agentspec"
	artifactv1 "m31labs.dev/buckley/pkg/artifact/v1"
	"m31labs.dev/buckley/pkg/config"
	projectcontext "m31labs.dev/buckley/pkg/context"
	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/runtime"
	"m31labs.dev/buckley/pkg/subagent"
	"m31labs.dev/buckley/pkg/tool"
)

func runAgentCommand(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: buckley agent <init|list|check|show|info|subagent|subagents|swarm|coord|run|context> [args...]")
	}
	switch args[0] {
	case "init":
		return runAgentInit(args[1:])
	case "list":
		return runAgentList(args[1:])
	case "check":
		return runAgentCheck(args[1:])
	case "show":
		return runAgentShow(args[1:])
	case "info":
		return runAgentInfo(args[1:])
	case "subagent", "subagents":
		return runAgentSubagentsCommand(args[1:])
	case "swarm":
		return runAgentSwarm(args[1:])
	case "run", "invoke":
		return runAgentRun(args[1:])
	case "coord":
		return runAgentCoord(args[1:])
	case "context":
		return runAgentContext(args[1:], os.Stdin, os.Stdout)
	default:
		return fmt.Errorf("unknown agent subcommand: %s (use init, list, check, show, info, subagent, subagents, swarm, coord, run, or context)", args[0])
	}
}

func runAgentContext(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("agent context", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	query := fs.String("query", "", "query terms to prioritize content around (required, non-blank)")
	budget := fs.Int("bytes", 1650, "byte budget for packed output (64..65536)")
	spans := fs.Bool("spans", false, "fallback to query-centered span excerpt when whole-line packing misses an exact match on an overlong line")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprintln(out, "Usage: buckley agent context --query <terms> [--bytes <budget>] [--spans]")
			fmt.Fprintln(out, "Reads source from stdin and writes a context pack around the query to stdout.")
			fmt.Fprintln(out, "Example: echo \"some source\" | buckley agent context --query needle --bytes 1650")
			fs.SetOutput(out)
			fs.PrintDefaults()
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("agent context: unexpected positional arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*query) == "" {
		return fmt.Errorf("agent context: --query must be non-blank")
	}
	if *budget < 64 || *budget > 65536 {
		return fmt.Errorf("agent context: --bytes must be between 64 and 65536, got %d", *budget)
	}
	data, err := io.ReadAll(io.LimitReader(in, (1<<20)+1))
	if err != nil {
		return err
	}
	var output string
	if *spans {
		output, err = projectcontext.PackSourceWithSpans(string(data), *query, *budget)
	} else {
		output, err = projectcontext.PackSource(string(data), *query, *budget)
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, output)
	return err
}

func runAgentCoord(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: buckley agent coord status [--path <dir>] [--json]")
	}
	switch args[0] {
	case "status":
		return runAgentCoordStatus(args[1:])
	default:
		return fmt.Errorf("unknown agent coord subcommand: %s (use status)", args[0])
	}
}

func fetchAgentCoordStatus(path string) (*graft.Status, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "."
	}
	return graft.WorkspaceStatus(path)
}

func runAgentCoordStatus(args []string) error {
	fs := flag.NewFlagSet("agent coord status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	pathFlag := fs.String("path", ".", "project root to inspect")
	_ = fs.Bool("json", false, "print machine-readable JSON (default)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: buckley agent coord status [--path <dir>] [--json]")
	}
	status, err := fetchAgentCoordStatus(*pathFlag)
	if err != nil {
		return err
	}
	out, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal coord status: %w", err)
	}
	fmt.Println(string(out))
	return nil
}

type agentInitResult struct {
	Root     string   `json:"root"`
	AgentDir string   `json:"agent_dir"`
	Created  []string `json:"created,omitempty"`
	Existing []string `json:"existing,omitempty"`
	DryRun   bool     `json:"dry_run,omitempty"`
}

func runAgentInit(args []string) error {
	fs := flag.NewFlagSet("agent init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	pathFlag := fs.String("path", ".", "project root where agent/ should be created")
	force := fs.Bool("force", false, "overwrite generated instructions.md if it already exists")
	dryRun := fs.Bool("dry-run", false, "show what would be created without writing files")
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON")
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("usage: buckley agent init [--path <dir>] [--force] [--dry-run] [--json|--format json]")
	}
	target := strings.TrimSpace(*pathFlag)
	if fs.NArg() == 1 {
		if target != "." {
			return fmt.Errorf("usage: buckley agent init [--path <dir>] [--force] [--dry-run] [--json|--format json]")
		}
		target = strings.TrimSpace(fs.Arg(0))
	}
	if target == "" {
		target = "."
	}
	formatValue := strings.ToLower(strings.TrimSpace(*format))
	switch formatValue {
	case "", "text":
	case "json":
		*jsonOutput = true
	default:
		return fmt.Errorf("unknown format %q (use text or json)", *format)
	}

	result, err := initFilesystemAgentLayout(target, *force, *dryRun)
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}
	printAgentInitResult(os.Stdout, result)
	return nil
}

type agentListSnapshot struct {
	Found bool                       `json:"found"`
	Root  string                     `json:"root,omitempty"`
	Count int                        `json:"count"`
	Specs []agentspec.DiscoveredSpec `json:"specs,omitempty"`
}

type agentSubagentsSnapshot struct {
	Source    string                 `json:"source,omitempty"`
	Agent     string                 `json:"agent,omitempty"`
	Count     int                    `json:"count"`
	Subagents []agentSubagentSummary `json:"subagents,omitempty"`
}

type agentSubagentInitResult struct {
	Name        string   `json:"name"`
	Root        string   `json:"root"`
	SubagentDir string   `json:"subagent_dir"`
	Created     []string `json:"created,omitempty"`
	Existing    []string `json:"existing,omitempty"`
	DryRun      bool     `json:"dry_run,omitempty"`
}

type agentInfoSnapshot struct {
	Source      string                     `json:"source,omitempty"`
	Project     bool                       `json:"project,omitempty"`
	Spec        *agentspec.Spec            `json:"spec,omitempty"`
	Valid       bool                       `json:"valid"`
	Diagnostics []agentspec.Diagnostic     `json:"diagnostics,omitempty"`
	Slots       []agentspec.FilesystemSlot `json:"slots,omitempty"`
	Subagents   []agentSubagentSummary     `json:"subagents,omitempty"`
}

type agentSubagentSummary struct {
	Name         string   `json:"name"`
	Model        string   `json:"model"`
	ToolTier     string   `json:"tool_tier"`
	ToolFilter   string   `json:"tool_filter"`
	Persona      string   `json:"persona,omitempty"`
	Skills       []string `json:"skills,omitempty"`
	ApprovalMode string   `json:"approval_mode,omitempty"`
	MaxToolCalls int      `json:"max_tool_calls,omitempty"`
	Instructions bool     `json:"instructions"`
	Invoke       string   `json:"invoke"`
}

func runAgentList(args []string) error {
	fs := flag.NewFlagSet("agent list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON")
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: buckley agent list [--json|--format json]")
	}

	snapshot, err := buildAgentListSnapshot(".")
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(*format)) {
	case "", "text":
	case "json":
		*jsonOutput = true
	default:
		return fmt.Errorf("unknown format %q (use text or json)", *format)
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(snapshot)
	}
	printAgentListText(os.Stdout, snapshot)
	return nil
}

func runAgentSubagents(args []string) error {
	fs := flag.NewFlagSet("agent subagents", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON")
	format := fs.String("format", "text", "output format: text or json")
	projectSpec := fs.Bool("project", false, "use the default discovered project agent spec")
	specSelect := fs.String("spec", "", "project agent spec name, kind, or path to inspect")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := normalizeJSONFormatFlag(*format, jsonOutput); err != nil {
		return err
	}
	path, project, err := resolveAgentDefaultSpecPath("subagents", *projectSpec, *specSelect, fs.Args())
	if err != nil {
		return err
	}
	profile, err := agentspec.LoadRuntimeProfile(path)
	if err != nil {
		return err
	}
	snapshot, err := buildAgentSubagentsSnapshot(profile, project, strings.TrimSpace(*specSelect), path)
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(snapshot)
	}
	printAgentSubagentsText(os.Stdout, snapshot)
	return nil
}

func runAgentInfo(args []string) error {
	fs := flag.NewFlagSet("agent info", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON")
	format := fs.String("format", "text", "output format: text or json")
	projectSpec := fs.Bool("project", false, "use the default discovered project agent spec")
	specSelect := fs.String("spec", "", "project agent spec name, kind, or path to inspect")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := normalizeJSONFormatFlag(*format, jsonOutput); err != nil {
		return err
	}
	path, project, err := resolveAgentDefaultSpecPath("info", *projectSpec, *specSelect, fs.Args())
	if err != nil {
		return err
	}
	snapshot, err := buildAgentInfoSnapshot(path, project, strings.TrimSpace(*specSelect))
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(snapshot)
	}
	printAgentInfoText(os.Stdout, snapshot)
	return nil
}

func runAgentSubagentsCommand(args []string) error {
	if len(args) == 0 {
		return runAgentSubagents(args)
	}
	switch strings.TrimSpace(args[0]) {
	case "init", "create", "new":
		return runAgentSubagentInit(args[1:])
	case "list", "ls":
		return runAgentSubagents(args[1:])
	default:
		return runAgentSubagents(args)
	}
}

func runAgentSubagentInit(args []string) error {
	fs := flag.NewFlagSet("agent subagent init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	pathFlag := fs.String("path", ".", "project root where agent/subagents should be created")
	description := fs.String("description", "", "model-facing role description for the subagent")
	persona := fs.String("persona", "", "persona to apply when this subagent runs")
	modelID := fs.String("model", "", "model to use for this subagent")
	toolTier := fs.String("tool-tier", "", "tool tier for this subagent: none, read_only, standard, or full")
	allowTools := fs.String("allow-tool", "", "comma-separated tool names this subagent may use")
	denyTools := fs.String("deny-tool", "", "comma-separated tool names this subagent may not use")
	skills := fs.String("skill", "", "comma-separated additional skill names for this subagent")
	approvalMode := fs.String("approval-mode", "", "approval mode for this subagent: ask, safe, auto, or yolo")
	maxToolCalls := fs.Int("max-tool-calls", 0, "maximum tool calls allowed for this subagent")
	force := fs.Bool("force", false, "overwrite generated subagent instructions.md if it already exists")
	dryRun := fs.Bool("dry-run", false, "show what would be created without writing files")
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON")
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: buckley agent subagent init [--path <dir>] [--description <text>] [--persona <id>] [--model <id>] [--tool-tier <tier>] [--allow-tool a,b] [--deny-tool a,b] [--skill a,b] [--approval-mode <mode>] [--max-tool-calls n] [--force] [--dry-run] [--json|--format json] <subagent>")
	}
	if err := normalizeJSONFormatFlag(*format, jsonOutput); err != nil {
		return err
	}
	if *toolTier != "" && !validAgentRunToolTier(*toolTier) {
		return fmt.Errorf("tool tier must be none, read_only, standard, or full")
	}
	if *approvalMode != "" && !validAgentApprovalMode(*approvalMode) {
		return fmt.Errorf("approval mode must be ask, safe, auto, or yolo")
	}
	if *maxToolCalls < 0 {
		return fmt.Errorf("max tool calls must be non-negative")
	}
	result, err := initFilesystemSubagentLayout(agentSubagentInitOptions{
		Root:         *pathFlag,
		Name:         fs.Arg(0),
		Description:  *description,
		Persona:      *persona,
		Model:        *modelID,
		ToolTier:     *toolTier,
		AllowTools:   splitCommaList(*allowTools),
		DenyTools:    splitCommaList(*denyTools),
		Skills:       splitCommaList(*skills),
		ApprovalMode: *approvalMode,
		MaxToolCalls: *maxToolCalls,
		Force:        *force,
		DryRun:       *dryRun,
	})
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}
	printAgentSubagentInitResult(os.Stdout, result)
	return nil
}

func buildAgentListSnapshot(start string) (agentListSnapshot, error) {
	discovery, err := agentspec.DiscoverProjectSpecs(start)
	if err != nil {
		return agentListSnapshot{}, err
	}
	return agentListSnapshot{
		Found: len(discovery.Specs) > 0,
		Root:  discovery.Root,
		Count: len(discovery.Specs),
		Specs: discovery.Specs,
	}, nil
}

func printAgentListText(w io.Writer, snapshot agentListSnapshot) {
	if !snapshot.Found {
		fmt.Fprintln(w, "Agent specs: 0 (not found)")
		return
	}
	fmt.Fprintf(w, "Agent specs: %d (%s)\n", snapshot.Count, snapshot.Root)
	for _, spec := range snapshot.Specs {
		status := "valid"
		if !spec.Valid || spec.Error != "" {
			status = "invalid"
		}
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			name = "(unnamed)"
		}
		fmt.Fprintf(w, "  - %s (%s): %s", name, status, spec.Path)
		if kind := strings.TrimSpace(spec.Kind); kind != "" && kind != agentspec.DiscoveredKindBuckley {
			fmt.Fprintf(w, ", kind=%s", kind)
		}
		if len(spec.Subagents) > 0 {
			fmt.Fprintf(w, ", subagents=%s", strings.Join(spec.Subagents, ","))
		}
		if spec.Summary != "" {
			fmt.Fprintf(w, ", summary=%q", spec.Summary)
		}
		if spec.Error != "" {
			fmt.Fprintf(w, ", error=%s", spec.Error)
		}
		fmt.Fprintln(w)
		if slots := formatAgentFilesystemSlots(spec.Slots); slots != "" {
			fmt.Fprintf(w, "    slots: %s\n", slots)
		}
		printAgentListDiagnostics(w, spec.Diagnostics)
	}
}

func printAgentListDiagnostics(w io.Writer, diagnostics []agentspec.Diagnostic) {
	for _, diagnostic := range diagnostics {
		severity := strings.TrimSpace(diagnostic.Severity)
		if severity == "" {
			severity = "diagnostic"
		}
		path := strings.TrimSpace(diagnostic.Path)
		message := strings.TrimSpace(diagnostic.Message)
		switch {
		case path != "" && message != "":
			fmt.Fprintf(w, "    %s %s: %s\n", severity, path, message)
		case message != "":
			fmt.Fprintf(w, "    %s: %s\n", severity, message)
		case path != "":
			fmt.Fprintf(w, "    %s %s\n", severity, path)
		}
	}
}

func resolveAgentDefaultSpecPath(command string, project bool, selector string, args []string) (string, bool, error) {
	selector = strings.TrimSpace(selector)
	if selector != "" {
		project = true
	}
	command = strings.TrimSpace(command)
	if command == "" {
		command = "info"
	}
	usage := fmt.Sprintf("usage: buckley agent %s [--project|--spec <name|kind|path>] [agent.yaml|agent-dir]", command)
	if len(args) > 1 {
		return "", false, fmt.Errorf("%s", usage)
	}
	if len(args) == 1 {
		if project {
			return "", false, fmt.Errorf("%s", usage)
		}
		path := strings.TrimSpace(args[0])
		if path == "" {
			return "", false, fmt.Errorf("agent spec path is required")
		}
		return path, false, nil
	}
	path, err := resolveProjectAgentSpecPath(selector)
	if err != nil {
		return "", false, err
	}
	return path, true, nil
}

func buildAgentInfoSnapshot(path string, project bool, selector string) (agentInfoSnapshot, error) {
	spec, diagnostics, err := loadAgentSpec(path)
	if err != nil {
		return agentInfoSnapshot{}, err
	}
	snapshot := agentInfoSnapshot{
		Source:      strings.TrimSpace(path),
		Project:     project,
		Spec:        spec,
		Valid:       !hasAgentSpecErrors(diagnostics),
		Diagnostics: diagnostics,
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		surface, err := agentspec.InspectFilesystemSurface(path)
		if err != nil {
			snapshot.Diagnostics = append(snapshot.Diagnostics, agentspec.Diagnostic{
				Severity: agentspec.SeverityWarning,
				Path:     "layout",
				Message:  fmt.Sprintf("could not inspect filesystem slots: %v", err),
			})
		} else {
			snapshot.Slots = surface.Slots
		}
	}
	if snapshot.Valid {
		profile, err := agentspec.LoadRuntimeProfile(path)
		if err != nil {
			return agentInfoSnapshot{}, err
		}
		subagents, err := buildAgentSubagentsSnapshot(profile, project, selector, path)
		if err != nil {
			return agentInfoSnapshot{}, err
		}
		snapshot.Source = strings.TrimSpace(subagents.Source)
		snapshot.Subagents = subagents.Subagents
	}
	return snapshot, nil
}

func buildAgentSubagentsSnapshot(profile *agentspec.RuntimeProfile, project bool, selector string, path string) (agentSubagentsSnapshot, error) {
	if profile == nil || profile.Spec == nil {
		return agentSubagentsSnapshot{}, fmt.Errorf("agent profile is required")
	}
	names := agentspec.SubagentNames(profile.Spec)
	snapshot := agentSubagentsSnapshot{
		Source: strings.TrimSpace(profile.SourcePath),
		Agent:  strings.TrimSpace(profile.Spec.Name),
		Count:  len(names),
	}
	for _, name := range names {
		subProfile, err := profile.SubagentProfile(name)
		if err != nil {
			return agentSubagentsSnapshot{}, err
		}
		summary := agentSubagentSummary{
			Name:         name,
			Model:        previewAgentRunModel(agentRunOptions{}, subProfile),
			ToolTier:     previewAgentRunToolTier(subProfile),
			ToolFilter:   previewAgentRunToolFilter(subProfile),
			Skills:       append([]string(nil), subProfile.Spec.Skills...),
			ApprovalMode: strings.TrimSpace(subProfile.Spec.Policies.ApprovalMode),
			MaxToolCalls: subProfile.Spec.Policies.MaxToolCalls,
			Instructions: len(subProfile.InstructionFiles) > 0 || strings.TrimSpace(subProfile.Spec.Instructions.Prompt) != "",
			Invoke:       agentSubagentInvokeExample(project, selector, path, name),
		}
		if strings.TrimSpace(subProfile.Spec.Persona) != strings.TrimSpace(profile.Spec.Persona) {
			summary.Persona = strings.TrimSpace(subProfile.Spec.Persona)
		}
		sort.Strings(summary.Skills)
		snapshot.Subagents = append(snapshot.Subagents, summary)
	}
	return snapshot, nil
}

func agentSubagentInvokeExample(project bool, selector string, path string, name string) string {
	name = strings.TrimSpace(name)
	if project {
		parts := []string{"buckley", "agent", "run", "--project"}
		if selector = strings.TrimSpace(selector); selector != "" {
			parts = append(parts, "--spec", shellQuote(selector))
		}
		parts = append(parts, shellQuote(name), shellQuote("<task>"))
		return strings.Join(parts, " ")
	}
	return strings.Join([]string{"buckley", "agent", "run", shellQuote(path), shellQuote(name), shellQuote("<task>")}, " ")
}

func shellQuote(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return `""`
	}
	if strings.ContainsAny(value, " \t\n\"'\\$`") {
		return strconv.Quote(value)
	}
	return value
}

func printAgentSubagentsText(w io.Writer, snapshot agentSubagentsSnapshot) {
	fmt.Fprintf(w, "Agent subagents: %d", snapshot.Count)
	if snapshot.Agent != "" {
		fmt.Fprintf(w, " (%s)", snapshot.Agent)
	}
	if snapshot.Source != "" {
		fmt.Fprintf(w, " %s", snapshot.Source)
	}
	fmt.Fprintln(w)
	for _, sub := range snapshot.Subagents {
		fmt.Fprintf(w, "  - %s: model=%s, tool_tier=%s, tools=%s", sub.Name, sub.Model, sub.ToolTier, sub.ToolFilter)
		if sub.Persona != "" {
			fmt.Fprintf(w, ", persona=%s", sub.Persona)
		}
		if len(sub.Skills) > 0 {
			fmt.Fprintf(w, ", skills=%s", strings.Join(sub.Skills, ","))
		}
		if sub.ApprovalMode != "" {
			fmt.Fprintf(w, ", approval=%s", sub.ApprovalMode)
		}
		if sub.MaxToolCalls > 0 {
			fmt.Fprintf(w, ", max_tool_calls=%d", sub.MaxToolCalls)
		}
		if sub.Instructions {
			fmt.Fprint(w, ", instructions=true")
		}
		if sub.Invoke != "" {
			fmt.Fprintf(w, "\n    invoke: %s", sub.Invoke)
		}
		fmt.Fprintln(w)
	}
}

func printAgentInfoText(w io.Writer, snapshot agentInfoSnapshot) {
	fmt.Fprintln(w, "Agent info")
	if snapshot.Source != "" {
		fmt.Fprintf(w, "Source: %s\n", snapshot.Source)
	}
	fmt.Fprintf(w, "Valid: %t\n\n", snapshot.Valid)
	fmt.Fprint(w, agentspec.RenderText(snapshot.Spec, snapshot.Diagnostics))
	if slots := formatAgentFilesystemSlots(snapshot.Slots); slots != "" {
		fmt.Fprintln(w)
		fmt.Fprintf(w, "Filesystem slots: %s\n", slots)
	}
	if len(snapshot.Subagents) == 0 {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Runnable subagents:")
	for _, sub := range snapshot.Subagents {
		fmt.Fprintf(w, "  - %s: model=%s, tool_tier=%s, tools=%s", sub.Name, sub.Model, sub.ToolTier, sub.ToolFilter)
		if sub.Persona != "" {
			fmt.Fprintf(w, ", persona=%s", sub.Persona)
		}
		if len(sub.Skills) > 0 {
			fmt.Fprintf(w, ", skills=%s", strings.Join(sub.Skills, ","))
		}
		if sub.ApprovalMode != "" {
			fmt.Fprintf(w, ", approval=%s", sub.ApprovalMode)
		}
		if sub.MaxToolCalls > 0 {
			fmt.Fprintf(w, ", max_tool_calls=%d", sub.MaxToolCalls)
		}
		if sub.Instructions {
			fmt.Fprint(w, ", instructions=true")
		}
		if sub.Invoke != "" {
			fmt.Fprintf(w, "\n    invoke: %s", sub.Invoke)
		}
		fmt.Fprintln(w)
	}
}

func formatAgentFilesystemSlots(slots []agentspec.FilesystemSlot) string {
	if len(slots) == 0 {
		return ""
	}
	supported := []string{}
	unsupported := []string{}
	for _, slot := range slots {
		item := strings.TrimSpace(slot.Name)
		if item == "" {
			continue
		}
		if slot.Count > 0 {
			item = fmt.Sprintf("%s=%d", item, slot.Count)
		}
		if slot.Supported {
			supported = append(supported, item)
		} else {
			unsupported = append(unsupported, item)
		}
	}
	sort.Strings(supported)
	sort.Strings(unsupported)
	parts := []string{}
	if len(supported) > 0 {
		parts = append(parts, strings.Join(supported, ", "))
	}
	if len(unsupported) > 0 {
		parts = append(parts, "unsupported: "+strings.Join(unsupported, ", "))
	}
	return strings.Join(parts, "; ")
}

type agentSubagentInitOptions struct {
	Root         string
	Name         string
	Description  string
	Persona      string
	Model        string
	ToolTier     string
	AllowTools   []string
	DenyTools    []string
	Skills       []string
	ApprovalMode string
	MaxToolCalls int
	Force        bool
	DryRun       bool
}

func initFilesystemSubagentLayout(opts agentSubagentInitOptions) (agentSubagentInitResult, error) {
	name, err := cleanAgentSubagentName(opts.Name)
	if err != nil {
		return agentSubagentInitResult{}, err
	}
	root := strings.TrimSpace(opts.Root)
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return agentSubagentInitResult{}, fmt.Errorf("resolve subagent init path: %w", err)
	}
	if info, err := os.Stat(absRoot); err == nil {
		if !info.IsDir() {
			return agentSubagentInitResult{}, fmt.Errorf("subagent init path is not a directory: %s", absRoot)
		}
	} else if !os.IsNotExist(err) {
		return agentSubagentInitResult{}, fmt.Errorf("stat subagent init path: %w", err)
	}

	subagentDir := filepath.Join(absRoot, "agent", "subagents", name)
	result := agentSubagentInitResult{
		Name:        name,
		Root:        absRoot,
		SubagentDir: subagentDir,
		DryRun:      opts.DryRun,
	}
	if _, _, err := ensureAgentInitPath(absRoot, "", true, false, opts.DryRun); err != nil {
		return agentSubagentInitResult{}, err
	}
	paths := []struct {
		path    string
		content string
		dir     bool
		force   bool
	}{
		{path: filepath.Join(absRoot, "agent"), dir: true},
		{path: filepath.Join(absRoot, "agent", "instructions.md"), content: defaultAgentInstructions()},
		{path: filepath.Join(absRoot, "agent", "skills"), dir: true},
		{path: filepath.Join(absRoot, "agent", "subagents"), dir: true},
		{path: filepath.Join(absRoot, projectEvalScenarioDir), dir: true},
		{path: subagentDir, dir: true},
		{path: filepath.Join(subagentDir, "instructions.md"), content: renderSubagentInstructions(name, opts.Description), force: opts.Force},
		{path: filepath.Join(subagentDir, "skills"), dir: true},
	}
	if filesystemSubagentConfigRequested(opts) {
		paths = append(paths, struct {
			path    string
			content string
			dir     bool
			force   bool
		}{
			path:    filepath.Join(subagentDir, "agent.yaml"),
			content: renderSubagentConfigYAML(opts),
			force:   opts.Force,
		})
	}
	for _, item := range paths {
		created, existing, err := ensureAgentInitPath(item.path, item.content, item.dir, item.force, opts.DryRun)
		if err != nil {
			return agentSubagentInitResult{}, err
		}
		rel := agentInitRelativePath(absRoot, item.path, item.dir)
		if created {
			result.Created = append(result.Created, rel)
		} else if existing {
			result.Existing = append(result.Existing, rel)
		}
	}
	return result, nil
}

func filesystemSubagentConfigRequested(opts agentSubagentInitOptions) bool {
	return strings.TrimSpace(opts.Persona) != "" ||
		strings.TrimSpace(opts.Model) != "" ||
		strings.TrimSpace(opts.ToolTier) != "" ||
		len(cleanToolNames(opts.AllowTools)) > 0 ||
		len(cleanToolNames(opts.DenyTools)) > 0 ||
		len(cleanToolNames(opts.Skills)) > 0 ||
		strings.TrimSpace(opts.ApprovalMode) != "" ||
		opts.MaxToolCalls > 0
}

func cleanAgentSubagentName(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("subagent name is required")
	}
	if filepath.ToSlash(value) != value || strings.Contains(value, "/") || strings.Contains(value, `\`) {
		return "", fmt.Errorf("invalid subagent name %q: filesystem subagents must be immediate agent/subagents/<name> directories", value)
	}
	if value == "." || value == ".." {
		return "", fmt.Errorf("invalid subagent name %q", value)
	}
	if value == "agent" {
		return "", fmt.Errorf("subagent name %q is reserved for the built-in self-copy agent", value)
	}
	for _, r := range value {
		if r == '-' || r == '_' || r == '.' || (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
			continue
		}
		return "", fmt.Errorf("invalid subagent name %q: use letters, digits, dots, dashes, or underscores", value)
	}
	return value, nil
}

func renderSubagentConfigYAML(opts agentSubagentInitOptions) string {
	var b strings.Builder
	if persona := strings.TrimSpace(opts.Persona); persona != "" {
		fmt.Fprintf(&b, "persona: %s\n", quoteYAMLString(persona))
	}
	if model := strings.TrimSpace(opts.Model); model != "" {
		fmt.Fprintf(&b, "model: %s\n", quoteYAMLString(model))
	}
	if tier := strings.TrimSpace(opts.ToolTier); tier != "" {
		fmt.Fprintf(&b, "tool_tier: %s\n", quoteYAMLString(tier))
	}
	allowTools := cleanToolNames(opts.AllowTools)
	denyTools := cleanToolNames(opts.DenyTools)
	sort.Strings(allowTools)
	sort.Strings(denyTools)
	if len(allowTools) > 0 || len(denyTools) > 0 {
		b.WriteString("tools:\n")
		if len(allowTools) > 0 {
			b.WriteString("  allow:\n")
			for _, toolName := range allowTools {
				fmt.Fprintf(&b, "    - %s\n", quoteYAMLString(toolName))
			}
		}
		if len(denyTools) > 0 {
			b.WriteString("  deny:\n")
			for _, toolName := range denyTools {
				fmt.Fprintf(&b, "    - %s\n", quoteYAMLString(toolName))
			}
		}
	}
	skills := cleanToolNames(opts.Skills)
	sort.Strings(skills)
	if len(skills) > 0 {
		b.WriteString("skills:\n")
		for _, skillName := range skills {
			fmt.Fprintf(&b, "  - %s\n", quoteYAMLString(skillName))
		}
	}
	if mode := strings.TrimSpace(opts.ApprovalMode); mode != "" || opts.MaxToolCalls > 0 {
		b.WriteString("policies:\n")
		if mode != "" {
			fmt.Fprintf(&b, "  approval_mode: %s\n", quoteYAMLString(mode))
		}
		if opts.MaxToolCalls > 0 {
			fmt.Fprintf(&b, "  max_tool_calls: %d\n", opts.MaxToolCalls)
		}
	}
	return b.String()
}

func renderSubagentInstructions(name, description string) string {
	description = strings.TrimSpace(description)
	if description == "" {
		description = defaultSubagentDescription(name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are the %s subagent.\n\n", skillTitle(name))
	b.WriteString(description)
	b.WriteString("\n\n")
	b.WriteString("Work on focused delegated tasks. Inspect the relevant context, keep changes scoped, and report validation performed plus any remaining risks.\n")
	return b.String()
}

func defaultSubagentDescription(name string) string {
	label := strings.ToLower(skillTitle(name))
	return fmt.Sprintf("Handle focused %s tasks for this Buckley project.", label)
}

func validAgentApprovalMode(mode string) bool {
	switch strings.TrimSpace(mode) {
	case "ask", "safe", "auto", "yolo":
		return true
	default:
		return false
	}
}

func printAgentSubagentInitResult(w io.Writer, result agentSubagentInitResult) {
	action := "Created"
	createdLabel := "Created"
	if result.DryRun {
		action = "Would create"
		createdLabel = "Would create"
	}
	fmt.Fprintf(w, "%s filesystem subagent %s at %s\n", action, result.Name, result.SubagentDir)
	if len(result.Created) > 0 {
		fmt.Fprintf(w, "%s:\n", createdLabel)
		for _, path := range result.Created {
			fmt.Fprintf(w, "  - %s\n", path)
		}
	}
	if len(result.Existing) > 0 {
		fmt.Fprintln(w, "Existing:")
		for _, path := range result.Existing {
			fmt.Fprintf(w, "  - %s\n", path)
		}
	}
	fmt.Fprintf(w, "Next: buckley agent run --project %s <task>\n", shellQuote(result.Name))
}

func initFilesystemAgentLayout(target string, force, dryRun bool) (agentInitResult, error) {
	root, err := filepath.Abs(strings.TrimSpace(target))
	if err != nil {
		return agentInitResult{}, fmt.Errorf("resolve agent init path: %w", err)
	}
	if info, err := os.Stat(root); err == nil {
		if !info.IsDir() {
			return agentInitResult{}, fmt.Errorf("agent init path is not a directory: %s", root)
		}
	} else if !os.IsNotExist(err) {
		return agentInitResult{}, fmt.Errorf("stat agent init path: %w", err)
	}

	result := agentInitResult{
		Root:     root,
		AgentDir: filepath.Join(root, "agent"),
		DryRun:   dryRun,
	}
	if _, _, err := ensureAgentInitPath(root, "", true, false, dryRun); err != nil {
		return agentInitResult{}, err
	}
	paths := []struct {
		path    string
		content string
		dir     bool
		force   bool
	}{
		{path: result.AgentDir, dir: true},
		{path: filepath.Join(result.AgentDir, "instructions.md"), content: defaultAgentInstructions(), force: force},
		{path: filepath.Join(result.AgentDir, "skills"), dir: true},
		{path: filepath.Join(result.AgentDir, "subagents"), dir: true},
		{path: filepath.Join(root, projectEvalScenarioDir), dir: true},
	}
	for _, item := range paths {
		created, existing, err := ensureAgentInitPath(item.path, item.content, item.dir, item.force, dryRun)
		if err != nil {
			return agentInitResult{}, err
		}
		rel := agentInitRelativePath(root, item.path, item.dir)
		if created {
			result.Created = append(result.Created, rel)
		} else if existing {
			result.Existing = append(result.Existing, rel)
		}
	}
	return result, nil
}

func ensureAgentInitPath(path, content string, dir, force, dryRun bool) (created bool, existing bool, err error) {
	info, statErr := os.Stat(path)
	if statErr == nil {
		if dir {
			if !info.IsDir() {
				return false, false, fmt.Errorf("agent init path exists and is not a directory: %s", path)
			}
			return false, true, nil
		}
		if info.IsDir() {
			return false, false, fmt.Errorf("agent init path exists and is a directory: %s", path)
		}
		if !force {
			return false, true, nil
		}
		if dryRun {
			return true, false, nil
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return false, false, fmt.Errorf("write agent init file: %w", err)
		}
		return true, false, nil
	}
	if !os.IsNotExist(statErr) {
		return false, false, fmt.Errorf("stat agent init path: %w", statErr)
	}
	if dryRun {
		return true, false, nil
	}
	if dir {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return false, false, fmt.Errorf("create agent init directory: %w", err)
		}
		return true, false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, false, fmt.Errorf("create agent init parent directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return false, false, fmt.Errorf("write agent init file: %w", err)
	}
	return true, false, nil
}

func agentInitRelativePath(root, path string, dir bool) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." {
		rel = path
	}
	rel = filepath.ToSlash(rel)
	if dir && !strings.HasSuffix(rel, "/") {
		rel += "/"
	}
	return rel
}

func defaultAgentInstructions() string {
	return strings.TrimSpace(`You are a careful coding agent for this repository.

Inspect the current state before editing. Prefer small, well-tested changes. Follow repository instructions, use project-local skills when relevant, and report validation plus any remaining risks.`) + "\n"
}

func printAgentInitResult(w io.Writer, result agentInitResult) {
	action := "Created"
	createdLabel := "Created"
	if result.DryRun {
		action = "Would create"
		createdLabel = "Would create"
	}
	fmt.Fprintf(w, "%s filesystem agent layout at %s\n", action, result.AgentDir)
	if len(result.Created) > 0 {
		fmt.Fprintf(w, "%s:\n", createdLabel)
		for _, path := range result.Created {
			fmt.Fprintf(w, "  - %s\n", path)
		}
	}
	if len(result.Existing) > 0 {
		fmt.Fprintln(w, "Existing:")
		for _, path := range result.Existing {
			fmt.Fprintf(w, "  - %s\n", path)
		}
	}
	fmt.Fprintln(w, "Next: buckley agent show --project")
}

func runAgentCheck(args []string) error {
	fs := flag.NewFlagSet("agent check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	projectSpec := fs.Bool("project", false, "check the default discovered project agent spec")
	specSelect := fs.String("spec", "", "project agent spec name, kind, or path to check")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path, err := resolveAgentCommandSpecPath("check", *projectSpec, *specSelect, fs.Args())
	if err != nil {
		return err
	}
	spec, diagnostics, err := loadAgentSpec(path)
	if err != nil {
		return err
	}
	if hasAgentSpecErrors(diagnostics) {
		fmt.Print(agentspec.RenderText(spec, diagnostics))
		return fmt.Errorf("agent spec has validation errors")
	}
	fmt.Printf("OK: %s is a valid Buckley agent spec\n", path)
	if len(diagnostics) > 0 {
		fmt.Print(agentspec.RenderText(spec, diagnostics))
	}
	return nil
}

type agentRunOptions struct {
	requiredSourceText []string

	agentPath         string
	project           bool
	specSelect        string
	subagent          string
	task              string
	model             string
	effort            string
	toolTier          string
	maxOutputTokens   int
	maxToolCalls      int
	maxElapsedSeconds int
	maxModelRequests  int
	maxCostUSD        float64
	allowShell        bool
	taskIntent        agentloop.TaskIntent
	taskIntentSet     bool
	dryRun            bool
	jsonOutput        bool
}

type agentRunPreviewSnapshot struct {
	RequiredSourceText []string `json:"required_source_text,omitempty"`

	Source            string   `json:"source,omitempty"`
	Agent             string   `json:"agent,omitempty"`
	Subagent          string   `json:"subagent"`
	Project           bool     `json:"project,omitempty"`
	SpecSelector      string   `json:"spec_selector,omitempty"`
	AgentPath         string   `json:"agent_path,omitempty"`
	Model             string   `json:"model"`
	ToolTier          string   `json:"tool_tier"`
	ToolFilter        string   `json:"tool_filter"`
	AllowedTools      []string `json:"allowed_tools"`
	DeniedTools       []string `json:"denied_tools,omitempty"`
	MaxOutputTokens   int      `json:"max_output_tokens"`
	Skills            []string `json:"skills,omitempty"`
	ApprovalMode      string   `json:"approval_mode,omitempty"`
	MaxToolCalls      int      `json:"max_tool_calls,omitempty"`
	MaxElapsedSeconds int      `json:"max_elapsed_seconds,omitempty"`
	MaxModelRequests  int      `json:"max_model_requests,omitempty"`
	MaxCostUSD        float64  `json:"max_cost_usd,omitempty"`
	AllowShell        bool     `json:"allow_shell,omitempty"`
	ResolvedTier      string   `json:"resolved_tier,omitempty"`
	ReasoningEffort   string   `json:"reasoning_effort,omitempty"`
	StepCap           int      `json:"step_cap,omitempty"`
	OutputSchema      string   `json:"output_schema,omitempty"`
	TaskIntent        string   `json:"task_intent,omitempty"`
	Instructions      bool     `json:"instructions"`
	Task              string   `json:"task"`
}

func runAgentRun(args []string) error {
	opts, err := parseAgentRunArgs(args)
	if err != nil {
		return err
	}

	profile, err := loadAgentRunProfile(opts)
	if err != nil {
		return err
	}
	subProfile, err := profile.SubagentProfile(opts.subagent)
	if err != nil {
		return err
	}
	childContract, contractPresent, err := subagent.DecodeChildContract(os.Getenv(subagent.ChildContractEnv))
	if err != nil {
		return err
	}
	if contractPresent {
		if err := applyAgentRunChildContract(subProfile, childContract); err != nil {
			return err
		}
		if childContract.Effort != "" {
			opts.effort = childContract.Effort
		}
		if err := resolveAgentRunStdinTask(&opts, contractPresent, os.Stdin); err != nil {
			return err
		}
	}
	if len(opts.requiredSourceText) > 0 && strings.TrimSpace(subProfile.Spec.Metadata["buckley.output_schema"]) != artifactv1.SchemaVersion {
		return fmt.Errorf("--require-source-text requires the buckley.artifact/v1 output schema")
	}
	if opts.toolTier != "" && !(contractPresent && strings.TrimSpace(subProfile.Spec.Tools.Tier) == "none") {
		subProfile.Spec.Tools.Tier = opts.toolTier
	}
	opts.taskIntent = agentRunTaskIntent(opts, subProfile)
	if opts.allowShell && !slices.Contains(agentRunAllowedTools(subProfile), "run_shell") {
		return fmt.Errorf("--allow-shell requires run_shell in the agent's allowed tools")
	}
	if opts.dryRun {
		if opts.jsonOutput {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(buildAgentRunPreviewSnapshot(opts, subProfile))
		}
		fmt.Print(renderAgentRunPreview(opts, subProfile))
		return nil
	}

	modelOverride := strings.TrimSpace(subProfile.Spec.Models.Execution)
	if opts.model != "" {
		modelOverride = opts.model
	} else if modelOverrideFlag != "" {
		modelOverride = modelOverrideFlag
	}
	// initDependencies constructs and initializes provider routing. Put the
	// resolved child pin into the startup override before that boundary so a
	// native provider is available and an OpenRouter fallback chain cannot
	// silently substitute another model.
	restoreModelOverride := applyCommandModelOverride(modelOverride)
	defer restoreModelOverride()

	cfg, mgr, store, err := initAgentRunDependencies(modelOverride)
	if err != nil {
		return err
	}
	defer store.Close()

	subProfile.ApplyToConfig(cfg)
	if opts.effort != "" {
		cfg.Models.Reasoning = opts.effort
	}
	modelOverride = normalizeModelIDWithReasoning(cfg, modelOverride)
	disableConfiguredModelFallbacks(cfg, modelOverride)

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	projectCtx, err := projectcontext.NewLoader(cwd).Load()
	if err != nil {
		projectCtx = nil
	}
	allowedTools := append([]string(nil), subProfile.Spec.Tools.Allow...)
	limits, err := resolveAgentRunLoopLimits(subProfile, childContract, contractPresent)
	if err != nil {
		return err
	}
	outputSchema := ""
	if contractPresent {
		outputSchema = strings.TrimSpace(childContract.OutputSchema)
	}
	limits.RequiredSourceText = append([]string(nil), opts.requiredSourceText...)
	limits.MaxOutputTokens = opts.maxOutputTokens
	limits.TaskIntent = opts.taskIntent
	limits = applyAgentRunExplicitLimits(limits, opts)
	if opts.allowShell {
		status, trustRoot, _, err := projectTrustStatusForPath(cwd)
		if err != nil {
			return err
		}
		if status != projectTrustTrusted {
			shell := decideOneShotShell(oneShotShellRequest{Flag: true, Intent: agentloop.MutationIntent, Trust: status})
			return shellPreflightError(shell, true, nil, agentloop.MutationIntent, trustRoot, status)
		}
	}
	if outputSchema == "" && subProfile != nil && subProfile.Spec != nil {
		outputSchema = strings.TrimSpace(subProfile.Spec.Metadata["buckley.output_schema"])
	}
	exitCode := executeOneShot(formatSubagentTask(opts.subagent, opts.task), cfg, mgr, store, projectCtx, oneShotOptions{
		AgentProfile:  subProfile,
		ModelOverride: modelOverride,
		AllowedTools:  allowedTools,
		AllowShell:    opts.allowShell,
		Limits:        limits,
		OutputSchema:  outputSchema,
	})
	if exitCode != 0 {
		return withExitCode(fmt.Errorf("agent run failed"), exitCode)
	}
	return nil
}

func resolveAgentRunStdinTask(opts *agentRunOptions, contractPresent bool, stdin io.Reader) error {
	if !contractPresent || opts == nil {
		return nil
	}
	if _, ok := subagent.ParseChildTaskSentinel(opts.task); !ok {
		return nil
	}
	marker := os.Getenv(subagent.ChildTaskStdinEnv)
	_ = os.Unsetenv(subagent.ChildTaskStdinEnv)
	if marker != subagent.ChildTaskStdinMarker {
		return fmt.Errorf("subagent stdin task marker missing or invalid")
	}
	task, err := subagent.ResolveChildTaskFromStdin(opts.task, marker, stdin)
	if err != nil {
		return err
	}
	opts.task = task
	return nil
}

func applyAgentRunExplicitLimits(limits acpLoopLimits, opts agentRunOptions) acpLoopLimits {
	if opts.maxModelRequests > 0 {
		limits.MaxModelRequests = minPositiveLimit(limits.MaxModelRequests, opts.maxModelRequests)
	}
	if opts.maxCostUSD > 0 && (limits.MaxCostUSD == 0 || opts.maxCostUSD < limits.MaxCostUSD) {
		limits.MaxCostUSD = opts.maxCostUSD
	}
	if opts.maxToolCalls > 0 {
		limits.MaxToolCalls = minPositiveLimit(limits.MaxToolCalls, opts.maxToolCalls)
	}
	if opts.maxElapsedSeconds > 0 {
		limits.MaxElapsedSeconds = minPositiveLimit(limits.MaxElapsedSeconds, opts.maxElapsedSeconds)
	}
	return limits
}

func acpLoopLimitsFromChildContract(contract subagent.ChildContract) (acpLoopLimits, error) {
	if contract.Budget.MaxCostUSD < 0 || math.IsNaN(contract.Budget.MaxCostUSD) || math.IsInf(contract.Budget.MaxCostUSD, 0) {
		return acpLoopLimits{}, fmt.Errorf("subagent child contract max_cost_usd must be finite and non-negative")
	}
	return acpLoopLimits{
		StepCap:             contract.StepCap,
		MaxToolCalls:        contract.Budget.MaxToolCalls,
		MaxModelRequests:    contract.Budget.MaxModelRequests,
		MaxElapsedSeconds:   minPositiveLimit(contract.TimeoutSeconds, contract.Budget.MaxElapsedSecond),
		MaxCostUSD:          contract.Budget.MaxCostUSD,
		VerificationCommand: strings.TrimSpace(contract.VerificationCommand),
		RunID:               strings.TrimSpace(contract.RunID),
		ParentRunID:         strings.TrimSpace(contract.ParentRunID),
		TaskID:              strings.TrimSpace(contract.TaskID),
		ParentSessionID:     strings.TrimSpace(contract.ParentSessionID),
		ChildContract:       true,
		SourceScope:         agentcoord.CloneSourceScope(contract.SourceScope),
		GraftAgentID:        strings.TrimSpace(contract.GraftAgentID),
		GraftResources:      append([]string(nil), contract.GraftResources...),
		AutoGraft:           contract.SchemaVersion == subagent.ChildContractAutoVersion,
	}, nil
}

// resolveAgentRunLoopLimits resolves the tool-call budget for an agent run.
// Without a child contract, the profile policy cap applies on its own with
// legacy governor semantics. With a child contract, the contract budget is
// narrowed by the profile policy: a positive profile cap can only tighten the
// contract, and zero on either side means "no explicit limit at that layer".
func resolveAgentRunLoopLimits(profile *agentspec.RuntimeProfile, contract subagent.ChildContract, contractPresent bool) (acpLoopLimits, error) {
	profileCap := 0
	if profile != nil && profile.Spec != nil {
		profileCap = profile.Spec.Policies.MaxToolCalls
	}
	if profileCap < 0 {
		return acpLoopLimits{}, fmt.Errorf("subagent profile max_tool_calls must not be negative")
	}
	if !contractPresent {
		return acpLoopLimits{MaxToolCalls: profileCap}, nil
	}
	if contract.Budget.MaxToolCalls < 0 {
		return acpLoopLimits{}, fmt.Errorf("subagent child contract max_tool_calls must not be negative")
	}
	limits, err := acpLoopLimitsFromChildContract(contract)
	if err != nil {
		return acpLoopLimits{}, err
	}
	limits.MaxToolCalls = minPositiveLimit(profileCap, contract.Budget.MaxToolCalls)
	return limits, nil
}

func parseAgentRunArgs(args []string) (agentRunOptions, error) {
	fs := flag.NewFlagSet("agent run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var requiredSourceText []string
	fs.Func("require-source-text", "require an exact literal in returned captured source (repeatable; not semantic verification)", func(value string) error {
		requiredSourceText = append(requiredSourceText, value)
		return validateSourceTextRequirements(requiredSourceText)
	})
	projectSpec := fs.Bool("project", false, "use a discovered project agent spec from .buckley/agent.yaml or .buckley/agents")
	specSelect := fs.String("spec", "", "project agent spec name or path to use with --project")
	subagent := fs.String("subagent", "", "subagent name from the agent spec")
	modelID := fs.String("model", "", "override model for this subagent task")
	effort := ""
	fs.Func("effort", "reasoning effort: "+config.ReasoningEffortChoices, func(value string) error {
		selected, err := config.ParseReasoningEffort(value)
		if err == nil {
			effort = selected
		}
		return err
	})
	toolTier := fs.String("tool-tier", "", "override tool tier: none, read_only, standard, or full")
	maxOutputTokens := fs.Int("max-output-tokens", 0, "maximum output tokens per model request (0 = unlimited)")
	maxToolCalls := fs.Int("max-tool-calls", 0, "maximum tool calls for this run (0 = no additional limit)")
	maxElapsedSeconds := fs.Int("max-elapsed-seconds", 0, "maximum wall-clock seconds for this run (0 = no additional limit)")
	maxModelRequests := fs.Int("max-model-requests", 0, "maximum model requests for this run (0 = no additional limit)")
	maxCostUSD := fs.Float64("budget", 0, "hard model spend ceiling in USD (0 = no additional limit)")
	allowShell := fs.Bool("allow-shell", false, "allow the explicitly listed run_shell tool in a trusted workspace")
	taskIntentFlag := fs.String("task-intent", "", "task intent: unknown, read_only, or mutation")
	noTools := fs.Bool("no-tools", false, "run without tools")
	dryRun := fs.Bool("dry-run", false, "show resolved subagent invocation without calling the model")
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON dry-run preview")
	format := fs.String("format", "text", "output format for dry-run preview: text or json")
	if err := fs.Parse(args); err != nil {
		return agentRunOptions{}, err
	}
	if *maxOutputTokens < 0 {
		return agentRunOptions{}, fmt.Errorf("--max-output-tokens must be zero or greater")
	}
	if *maxToolCalls < 0 {
		return agentRunOptions{}, fmt.Errorf("--max-tool-calls must be zero or greater")
	}
	if *maxElapsedSeconds < 0 {
		return agentRunOptions{}, fmt.Errorf("--max-elapsed-seconds must be zero or greater")
	}
	if *maxModelRequests < 0 {
		return agentRunOptions{}, fmt.Errorf("--max-model-requests must be zero or greater")
	}
	if *maxCostUSD < 0 || math.IsNaN(*maxCostUSD) || math.IsInf(*maxCostUSD, 0) {
		return agentRunOptions{}, fmt.Errorf("--budget must be finite and non-negative")
	}
	taskIntentSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "task-intent" {
			taskIntentSet = true
		}
	})
	if taskIntentSet && strings.TrimSpace(*taskIntentFlag) == "" {
		return agentRunOptions{}, fmt.Errorf("--task-intent requires a value: unknown, read_only, or mutation")
	}
	taskIntent, err := agentloop.ParseTaskIntent(*taskIntentFlag)
	if err != nil {
		return agentRunOptions{}, fmt.Errorf("invalid --task-intent: %w", err)
	}
	if err := normalizeJSONFormatFlag(*format, jsonOutput); err != nil {
		return agentRunOptions{}, err
	}

	rest := fs.Args()
	opts := agentRunOptions{
		requiredSourceText: append([]string(nil), requiredSourceText...),
		project:            *projectSpec || strings.TrimSpace(*specSelect) != "",
		specSelect:         strings.TrimSpace(*specSelect),
		subagent:           strings.TrimSpace(*subagent),
		model:              strings.TrimSpace(*modelID),
		effort:             effort,
		toolTier:           strings.TrimSpace(*toolTier),
		maxOutputTokens:    *maxOutputTokens,
		maxToolCalls:       *maxToolCalls,
		maxElapsedSeconds:  *maxElapsedSeconds,
		maxModelRequests:   *maxModelRequests,
		maxCostUSD:         *maxCostUSD,
		allowShell:         *allowShell,
		taskIntent:         taskIntent,
		taskIntentSet:      taskIntentSet,
		dryRun:             *dryRun,
		jsonOutput:         *jsonOutput,
	}
	if opts.jsonOutput && !opts.dryRun {
		return agentRunOptions{}, fmt.Errorf("agent run --json requires --dry-run")
	}
	if *noTools {
		if opts.toolTier != "" && opts.toolTier != "none" {
			return agentRunOptions{}, fmt.Errorf("--no-tools conflicts with --tool-tier %s", opts.toolTier)
		}
		opts.toolTier = "none"
	}
	if opts.toolTier != "" && !validAgentRunToolTier(opts.toolTier) {
		return agentRunOptions{}, fmt.Errorf("tool tier must be none, read_only, standard, or full")
	}
	if opts.project {
		if opts.subagent != "" {
			if len(rest) < 1 {
				return agentRunOptions{}, fmt.Errorf("usage: buckley agent run --project --subagent <name> <task...>")
			}
			opts.task = strings.TrimSpace(strings.Join(rest, " "))
		} else {
			if len(rest) < 2 {
				return agentRunOptions{}, fmt.Errorf("usage: buckley agent run --project <subagent> <task...>")
			}
			opts.subagent = strings.TrimSpace(rest[0])
			opts.task = strings.TrimSpace(strings.Join(rest[1:], " "))
		}
	} else if opts.subagent != "" {
		if len(rest) < 2 {
			return agentRunOptions{}, fmt.Errorf("usage: buckley agent run --subagent <name> <agent.yaml> <task...>")
		}
		opts.agentPath = strings.TrimSpace(rest[0])
		opts.task = strings.TrimSpace(strings.Join(rest[1:], " "))
	} else {
		if len(rest) < 3 {
			return agentRunOptions{}, fmt.Errorf("usage: buckley agent run <agent.yaml> <subagent> <task...>")
		}
		opts.agentPath = strings.TrimSpace(rest[0])
		opts.subagent = strings.TrimSpace(rest[1])
		opts.task = strings.TrimSpace(strings.Join(rest[2:], " "))
	}
	if opts.agentPath == "" {
		if !opts.project {
			return agentRunOptions{}, fmt.Errorf("agent spec path is required")
		}
	}
	if opts.subagent == "" {
		return agentRunOptions{}, fmt.Errorf("subagent name is required")
	}
	if opts.task == "" {
		return agentRunOptions{}, fmt.Errorf("subagent task is required")
	}
	return opts, nil
}

func loadAgentRunProfile(opts agentRunOptions) (*agentspec.RuntimeProfile, error) {
	if !opts.project {
		return agentspec.LoadRuntimeProfile(opts.agentPath)
	}
	path, err := resolveProjectAgentSpecPath(opts.specSelect)
	if err != nil {
		return nil, err
	}
	return agentspec.LoadRuntimeProfile(path)
}

// applyAgentRunChildContract applies a parent-resolved child contract after a
// named project subagent profile has been resolved. Every applied setting can
// only narrow or pin the child: the parent cannot use this overlay to remove
// an existing deny rule or turn a no-tools tier back on.
func applyAgentRunChildContract(profile *agentspec.RuntimeProfile, contract subagent.ChildContract) error {
	if profile == nil || profile.Spec == nil {
		return fmt.Errorf("subagent child contract requires an agent profile")
	}
	spec := profile.Spec
	if modelID := strings.TrimSpace(contract.Model); modelID != "" {
		spec.Models.Chat = modelID
		spec.Models.Execution = modelID
	}
	if effort := strings.ToLower(strings.TrimSpace(contract.Effort)); effort != "" {
		if !validAgentRunReasoningEffort(effort) {
			return fmt.Errorf("invalid subagent child contract reasoning effort %q", contract.Effort)
		}
		contract.Effort = effort
	}
	if contract.StepCap < 0 {
		return fmt.Errorf("subagent child contract step cap must not be negative")
	}
	if contract.ToolsConstrained {
		allowed := cleanToolNames(contract.AllowedTools)
		if len(allowed) == 0 {
			spec.Tools.Tier = "none"
			spec.Tools.Allow = []string{}
		} else if strings.TrimSpace(spec.Tools.Tier) != "none" {
			existing := cleanToolNames(spec.Tools.Allow)
			if len(existing) == 0 {
				spec.Tools.Allow = allowed
			} else {
				spec.Tools.Allow = intersectAgentRunTools(existing, allowed)
				if len(spec.Tools.Allow) == 0 {
					spec.Tools.Tier = "none"
				}
			}
		}
	}
	if posture := strings.TrimSpace(contract.ApprovalPosture); posture != "" {
		if !validAgentApprovalMode(posture) {
			return fmt.Errorf("invalid subagent child contract approval posture %q", contract.ApprovalPosture)
		}
		spec.Policies.ApprovalMode = posture
	}
	if spec.Metadata == nil {
		spec.Metadata = make(map[string]string)
	}
	if tier := strings.TrimSpace(contract.Tier); tier != "" {
		spec.Metadata["buckley.resolved_tier"] = tier
	}
	if contract.Effort != "" {
		spec.Metadata["buckley.reasoning_effort"] = contract.Effort
	}
	if contract.StepCap > 0 {
		spec.Metadata["buckley.step_cap"] = strconv.Itoa(contract.StepCap)
	}
	if contract.Budget.MaxToolCalls > 0 {
		spec.Policies.MaxToolCalls = minPositiveLimit(spec.Policies.MaxToolCalls, contract.Budget.MaxToolCalls)
	}

	if outputSchema := strings.TrimSpace(contract.OutputSchema); outputSchema != "" {
		spec.Metadata["buckley.output_schema"] = outputSchema
		spec.Instructions.Prompt = appendAgentRunPrompt(spec.Instructions.Prompt, agentRunOutputSchemaPrompt(outputSchema))
	}
	if prompt := strings.TrimSpace(contract.SystemPrompt); prompt != "" {
		spec.Instructions.Prompt = appendAgentRunPrompt(spec.Instructions.Prompt, prompt)
	}
	return nil
}

func agentRunOutputSchemaPrompt(schema string) string {
	if schema == artifactv1.SchemaVersion {
		return "Final-output contract: use the buckley.artifact/v1 output protocol exposed by the harness. If submit_artifact is available, call it exactly once; otherwise return exactly one JSON object with no surrounding prose."
	}
	return "Final-output contract: return a result conforming to the requested schema " + schema + "."
}

func appendAgentRunPrompt(existing, addition string) string {
	existing = strings.TrimSpace(existing)
	addition = strings.TrimSpace(addition)
	switch {
	case existing == "":
		return addition
	case addition == "":
		return existing
	default:
		return existing + "\n\n" + addition
	}
}

func intersectAgentRunTools(left, right []string) []string {
	rightSet := make(map[string]struct{}, len(right))
	for _, name := range cleanToolNames(right) {
		rightSet[name] = struct{}{}
	}
	out := make([]string, 0, len(left))
	for _, name := range cleanToolNames(left) {
		if _, ok := rightSet[name]; ok {
			out = append(out, name)
		}
	}
	return out
}

func validAgentRunReasoningEffort(value string) bool {
	_, err := config.ParseReasoningEffort(value)
	return err == nil
}

func resolveProjectAgentSpecPath(selector string) (string, error) {
	selector = strings.TrimSpace(selector)
	discovery, err := agentspec.DiscoverProjectSpecs(".")
	if err != nil {
		return "", err
	}
	if len(discovery.Specs) == 0 {
		return "", fmt.Errorf("project agent specs not found; create .buckley/agent.yaml or agent/instructions.md, then run `buckley agent list`")
	}
	if selector == "" {
		for _, spec := range discovery.Specs {
			base := strings.ToLower(filepath.Base(spec.Path))
			parent := strings.ToLower(filepath.Base(filepath.Dir(spec.Path)))
			if (base == "agent.yaml" || base == "agent.yml") && parent == ".buckley" {
				return spec.Path, nil
			}
		}
		if len(discovery.Specs) == 1 {
			return discovery.Specs[0].Path, nil
		}
		return "", fmt.Errorf("multiple project agent specs found; pass --spec <name|path> or run `buckley agent list`")
	}

	matches := []agentspec.DiscoveredSpec{}
	for _, spec := range discovery.Specs {
		if projectAgentSpecMatches(spec, selector) {
			matches = append(matches, spec)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("project agent spec %q not found; run `buckley agent list`", selector)
	case 1:
		return matches[0].Path, nil
	default:
		return "", fmt.Errorf("project agent spec %q is ambiguous; pass a more specific --spec value", selector)
	}
}

func projectAgentSpecMatches(spec agentspec.DiscoveredSpec, selector string) bool {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return false
	}
	path := strings.TrimSpace(spec.Path)
	if path == selector || filepath.ToSlash(path) == filepath.ToSlash(selector) {
		return true
	}
	if strings.TrimSpace(spec.Name) == selector {
		return true
	}
	if strings.TrimSpace(spec.Kind) == selector {
		return true
	}
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if stem == selector {
		return true
	}
	for _, rel := range projectAgentSpecRelativePaths(path) {
		if rel == selector || strings.TrimSuffix(rel, filepath.Ext(rel)) == selector {
			return true
		}
	}
	return false
}

func projectAgentSpecRelativePaths(path string) []string {
	path = filepath.ToSlash(strings.TrimSpace(path))
	marker := "/.buckley/"
	idx := strings.LastIndex(path, marker)
	if idx < 0 {
		return []string{filepath.Base(path)}
	}
	rel := path[idx+len(marker):]
	return []string{rel, strings.TrimPrefix(rel, "agents/")}
}

func renderAgentRunPreview(opts agentRunOptions, profile *agentspec.RuntimeProfile) string {
	snapshot := buildAgentRunPreviewSnapshot(opts, profile)
	var b strings.Builder
	b.WriteString("Agent run preview\n")
	if snapshot.Source != "" {
		fmt.Fprintf(&b, "Source: %s\n", snapshot.Source)
	}
	if snapshot.Agent != "" {
		fmt.Fprintf(&b, "Agent: %s\n", snapshot.Agent)
	}
	fmt.Fprintf(&b, "Subagent: %s\n", snapshot.Subagent)
	fmt.Fprintf(&b, "Model: %s\n", snapshot.Model)
	fmt.Fprintf(&b, "Tool tier: %s\n", snapshot.ToolTier)
	fmt.Fprintf(&b, "Tool filter: %s\n", snapshot.ToolFilter)
	if len(snapshot.DeniedTools) > 0 {
		fmt.Fprintf(&b, "Denied tools: %s\n", strings.Join(snapshot.DeniedTools, ", "))
	}
	if len(snapshot.Skills) > 0 {
		fmt.Fprintf(&b, "Skills: %s\n", strings.Join(snapshot.Skills, ", "))
	}
	if snapshot.ApprovalMode != "" {
		fmt.Fprintf(&b, "Approval mode: %s\n", snapshot.ApprovalMode)
	}
	if snapshot.MaxToolCalls > 0 {
		fmt.Fprintf(&b, "Max tool calls: %d\n", snapshot.MaxToolCalls)
	}
	if snapshot.MaxElapsedSeconds > 0 {
		fmt.Fprintf(&b, "Max elapsed seconds: %d\n", snapshot.MaxElapsedSeconds)
	}
	if snapshot.MaxModelRequests > 0 {
		fmt.Fprintf(&b, "Max model requests: %d\n", snapshot.MaxModelRequests)
	}
	if snapshot.MaxCostUSD > 0 {
		fmt.Fprintf(&b, "Max cost (USD): %g\n", snapshot.MaxCostUSD)
	}
	if snapshot.AllowShell {
		b.WriteString("Shell opt-in: requested\n")
	}
	fmt.Fprintf(&b, "Max output tokens: %d\n", snapshot.MaxOutputTokens)
	if snapshot.ResolvedTier != "" {
		fmt.Fprintf(&b, "Resolved tier: %s\n", snapshot.ResolvedTier)
	}
	if snapshot.ReasoningEffort != "" {
		fmt.Fprintf(&b, "Reasoning effort: %s\n", snapshot.ReasoningEffort)
	}
	if snapshot.StepCap > 0 {
		fmt.Fprintf(&b, "Step cap: %d\n", snapshot.StepCap)
	}
	if snapshot.OutputSchema != "" {
		fmt.Fprintf(&b, "Output schema: %s\n", snapshot.OutputSchema)
	}
	if snapshot.TaskIntent != "" {
		fmt.Fprintf(&b, "Task intent: %s\n", snapshot.TaskIntent)
	}
	for _, text := range snapshot.RequiredSourceText {
		fmt.Fprintf(&b, "Required source text (literal): %q\n", text)
	}
	if snapshot.Instructions {
		b.WriteString("Instructions: yes\n")
	}
	fmt.Fprintf(&b, "Task: %s\n", snapshot.Task)
	return b.String()
}

func buildAgentRunPreviewSnapshot(opts agentRunOptions, profile *agentspec.RuntimeProfile) agentRunPreviewSnapshot {
	taskIntent := agentRunTaskIntent(opts, profile)
	snapshot := agentRunPreviewSnapshot{
		RequiredSourceText: append([]string(nil), opts.requiredSourceText...),
		Subagent:           strings.TrimSpace(opts.subagent),
		Project:            opts.project,
		SpecSelector:       strings.TrimSpace(opts.specSelect),
		AgentPath:          strings.TrimSpace(opts.agentPath),
		Model:              previewAgentRunModel(opts, profile),
		ReasoningEffort:    opts.effort,
		ToolTier:           previewAgentRunToolTier(profile),
		MaxOutputTokens:    opts.maxOutputTokens,
		MaxModelRequests:   opts.maxModelRequests,
		MaxCostUSD:         opts.maxCostUSD,
		AllowShell:         opts.allowShell,
		TaskIntent:         string(taskIntent),
		Task:               strings.TrimSpace(opts.task),
	}
	if profile != nil {
		snapshot.Source = strings.TrimSpace(profile.SourcePath)
	}
	if profile != nil && profile.Spec != nil {
		snapshot.Agent = strings.TrimSpace(profile.Spec.Name)
		snapshot.AllowedTools = agentRunAllowedTools(profile)
		snapshot.ToolFilter = summarizeAgentRunAllowedTools(snapshot.AllowedTools)
		snapshot.DeniedTools = cleanToolNames(profile.Spec.Tools.Deny)
		sort.Strings(snapshot.DeniedTools)
		snapshot.Skills = append([]string(nil), profile.Spec.Skills...)
		sort.Strings(snapshot.Skills)
		snapshot.ApprovalMode = strings.TrimSpace(profile.Spec.Policies.ApprovalMode)
		snapshot.MaxToolCalls = minPositiveLimit(profile.Spec.Policies.MaxToolCalls, opts.maxToolCalls)
		snapshot.MaxElapsedSeconds = opts.maxElapsedSeconds
		snapshot.ResolvedTier = strings.TrimSpace(profile.Spec.Metadata["buckley.resolved_tier"])
		if snapshot.ReasoningEffort == "" {
			snapshot.ReasoningEffort = strings.TrimSpace(profile.Spec.Metadata["buckley.reasoning_effort"])
		}
		snapshot.OutputSchema = strings.TrimSpace(profile.Spec.Metadata["buckley.output_schema"])
		if value := strings.TrimSpace(profile.Spec.Metadata["buckley.step_cap"]); value != "" {
			snapshot.StepCap, _ = strconv.Atoi(value)
		}
		snapshot.Instructions = strings.TrimSpace(profile.Spec.Instructions.Prompt) != ""
	} else {
		snapshot.ToolFilter = "unrestricted"
	}
	previewLimits := applyOneShotTaskIntentDefaults(acpLoopLimits{
		MaxToolCalls:      snapshot.MaxToolCalls,
		MaxElapsedSeconds: snapshot.MaxElapsedSeconds,
		MaxOutputTokens:   snapshot.MaxOutputTokens,
		TaskIntent:        taskIntent,
	})
	snapshot.MaxToolCalls = previewLimits.MaxToolCalls
	snapshot.MaxElapsedSeconds = previewLimits.MaxElapsedSeconds
	snapshot.MaxOutputTokens = previewLimits.MaxOutputTokens

	return snapshot
}

func agentRunTaskIntent(opts agentRunOptions, profile *agentspec.RuntimeProfile) agentloop.TaskIntent {
	if opts.taskIntentSet || (opts.taskIntent != "" && opts.taskIntent != agentloop.UnknownIntent) {
		return opts.taskIntent
	}
	switch previewAgentRunToolTier(profile) {
	case "none", "read_only":
		return agentloop.ReadOnlyIntent
	default:
		return agentloop.UnknownIntent
	}
}

func previewAgentRunModel(opts agentRunOptions, profile *agentspec.RuntimeProfile) string {
	if opts.model != "" {
		return opts.model + " (flag override)"
	}
	if modelOverrideFlag != "" {
		return strings.TrimSpace(modelOverrideFlag) + " (global override)"
	}
	if profile != nil && profile.Spec != nil {
		if modelID := strings.TrimSpace(profile.Spec.Models.Execution); modelID != "" {
			return modelID
		}
		if modelID := strings.TrimSpace(profile.Spec.Models.Chat); modelID != "" {
			return modelID
		}
	}
	return "(configured execution model)"
}

func previewAgentRunToolTier(profile *agentspec.RuntimeProfile) string {
	if profile == nil || profile.Spec == nil {
		return "full"
	}
	if tier := strings.TrimSpace(profile.Spec.Tools.Tier); tier != "" {
		return tier
	}
	return "full"
}

func previewAgentRunToolFilter(profile *agentspec.RuntimeProfile) string {
	return summarizeAgentRunAllowedTools(agentRunAllowedTools(profile))
}

func buildAgentToolRegistry(ctx context.Context, cfg *config.Config, workDir string, configure ...func(*runtime.RegistryOptions)) (*tool.Registry, *runtime.RegistryHandles, error) {
	registry := tool.NewRegistry()
	opts := runtime.RegistryOptions{
		Config:  cfg,
		WorkDir: workDir,
	}
	for _, fn := range configure {
		if fn != nil {
			fn(&opts)
		}
	}
	handles, err := runtime.ConfigureToolRegistry(ctx, registry, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("configure agent tool registry: %w", err)
	}
	return registry, handles, nil
}

func agentRunAllowedTools(profile *agentspec.RuntimeProfile) []string {
	if profile == nil || profile.Spec == nil {
		return nil
	}
	cwd, _ := os.Getwd()
	registry, handles, err := buildAgentToolRegistry(context.Background(), nil, cwd, func(opts *runtime.RegistryOptions) {
		opts.SkipPlugins = true
		opts.SkipHooks = true
		opts.SkipMCP = true
		opts.SkipDynamicDiscovery = true
	})
	if err != nil {
		registry = tool.NewRegistry()
	} else if handles != nil {
		_ = handles.Close()
	}
	allowed := resolveOneShotToolFilter(profile, registry, append([]string(nil), profile.Spec.Tools.Allow...))
	if allowed != nil {
		sort.Strings(allowed)
	}
	return allowed
}

func summarizeAgentRunAllowedTools(allowed []string) string {
	switch {
	case allowed == nil:
		return "unrestricted"
	case len(allowed) == 0:
		return "none"
	default:
		return summarizeToolNames(allowed)
	}
}

func summarizeToolNames(names []string) string {
	names = cleanToolNames(names)
	sort.Strings(names)
	const maxPreviewTools = 12
	if len(names) <= maxPreviewTools {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%d tools (%s, ...)", len(names), strings.Join(names[:maxPreviewTools], ", "))
}

func validAgentRunToolTier(tier string) bool {
	switch strings.TrimSpace(tier) {
	case "none", "read_only", "standard", "full":
		return true
	default:
		return false
	}
}

func formatSubagentTask(subagent, task string) string {
	return fmt.Sprintf("Subagent %q task:\n\n%s\n\nComplete the task directly. If you use tools, inspect files, run commands, or change anything, report what you did, validation performed, and remaining risks. If the task only needs an answer, answer directly and do not claim unperformed actions.", strings.TrimSpace(subagent), strings.TrimSpace(task))
}

func runAgentShow(args []string) error {
	fs := flag.NewFlagSet("agent show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON")
	format := fs.String("format", "text", "output format: text or json")
	projectSpec := fs.Bool("project", false, "show the default discovered project agent spec")
	specSelect := fs.String("spec", "", "project agent spec name, kind, or path to show")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path, err := resolveAgentCommandSpecPath("show", *projectSpec, *specSelect, fs.Args())
	if err != nil {
		return err
	}
	spec, diagnostics, err := loadAgentSpec(path)
	if err != nil {
		return err
	}
	formatValue := strings.ToLower(strings.TrimSpace(*format))
	switch formatValue {
	case "", "text":
	case "json":
		*jsonOutput = true
	default:
		return fmt.Errorf("unknown format %q (use text or json)", *format)
	}
	if *jsonOutput {
		data, err := agentspec.JSON(spec, diagnostics)
		if err != nil {
			return fmt.Errorf("encoding agent spec: %w", err)
		}
		fmt.Println(string(data))
		return nil
	}
	fmt.Print(agentspec.RenderText(spec, diagnostics))
	return nil
}

func resolveAgentCommandSpecPath(command string, project bool, selector string, args []string) (string, error) {
	selector = strings.TrimSpace(selector)
	if selector != "" {
		project = true
	}
	usage := fmt.Sprintf("usage: buckley agent %s [--project|--spec <name|kind|path>] <agent.yaml|agent-dir>", command)
	if project {
		if len(args) != 0 {
			return "", fmt.Errorf("%s", usage)
		}
		return resolveProjectAgentSpecPath(selector)
	}
	if len(args) != 1 {
		return "", fmt.Errorf("%s", usage)
	}
	path := strings.TrimSpace(args[0])
	if path == "" {
		return "", fmt.Errorf("%s", usage)
	}
	return path, nil
}

func loadAgentSpec(path string) (*agentspec.Spec, []agentspec.Diagnostic, error) {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		spec, extraDiagnostics, err := agentspec.LoadFilesystemSpec(path)
		if err != nil {
			return nil, nil, err
		}
		diagnostics := append([]agentspec.Diagnostic{}, spec.Validate()...)
		diagnostics = append(diagnostics, extraDiagnostics...)
		return spec, diagnostics, nil
	}
	spec, err := agentspec.LoadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return spec, spec.Validate(), nil
}

func hasAgentSpecErrors(diagnostics []agentspec.Diagnostic) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == agentspec.SeverityError {
			return true
		}
	}
	return false
}
