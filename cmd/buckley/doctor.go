package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/odvcencio/cells"
	"m31labs.dev/buckley/pkg/chatcheck"
	"m31labs.dev/buckley/pkg/overlay"
)

const envBuckleyChatCheckModel = "BUCKLEY_CHAT_CHECK_MODEL"
const projectChatCheckScenarioDir = ".buckley/chatchecks"
const projectEvalScenarioDir = "evals"
const defaultChatCheckArtifactRoot = ".buckley/chatchecks/runs"

type doctorChatProjectResolver func(string) (string, error)

type doctorChatDisplay struct {
	Command                string
	ScenarioHeading        string
	RunsHeading            string
	RunHeading             string
	ModelHelp              string
	ScenarioPathHelp       string
	ProjectHelp            string
	ListHelp               string
	JSONReportHelp         string
	OutReportHelp          string
	JUnitHelp              string
	ArtifactsHelp          string
	ArtifactsDirHelp       string
	ArtifactsDirDefault    string
	ArtifactsOnFailureHelp string
	StartSingle            string
	StartSuite             string
	PassedSingle           string
	PassedSuite            string
}

var doctorChatDisplayLabels = doctorChatDisplay{
	Command:                "doctor chat",
	ScenarioHeading:        "Chat check scenarios",
	RunsHeading:            "Chat check runs",
	RunHeading:             "Chat check run",
	ModelHelp:              "model to use for the multi-turn chat check",
	ScenarioPathHelp:       "JSON scenario file or directory for the chat check",
	ProjectHelp:            "use project chat check scenarios from .buckley/chatchecks",
	ListHelp:               "list resolved chat check scenarios and exit without running them",
	JSONReportHelp:         "print machine-readable JSON report",
	OutReportHelp:          "write machine-readable JSON report to a file",
	JUnitHelp:              "write JUnit XML report to a file",
	ArtifactsHelp:          "write run artifacts under .buckley/chatchecks/runs",
	ArtifactsDirHelp:       "directory for chat check run artifacts",
	ArtifactsDirDefault:    defaultChatCheckArtifactRoot,
	ArtifactsOnFailureHelp: "write run artifacts automatically when a chat check fails",
	StartSingle:            "Running chat health check with %s (%d turns)\n",
	StartSuite:             "Running chat health check suite with %d scenarios\n",
	PassedSingle:           "Chat health check passed",
	PassedSuite:            "Chat health check suite passed",
}

var evalDisplayLabels = doctorChatDisplay{
	Command:                "eval",
	ScenarioHeading:        "Eval scenarios",
	RunsHeading:            "Eval runs",
	RunHeading:             "Eval run",
	ModelHelp:              "model to use for the eval",
	ScenarioPathHelp:       "JSON/YAML eval scenario file or directory",
	ProjectHelp:            "use project eval scenarios from evals/",
	ListHelp:               "list resolved eval scenarios and exit without running them",
	JSONReportHelp:         "print machine-readable JSON eval report",
	OutReportHelp:          "write machine-readable JSON eval report to a file",
	JUnitHelp:              "write JUnit XML eval report to a file",
	ArtifactsHelp:          "write eval run artifacts",
	ArtifactsDirHelp:       "directory for eval run artifacts",
	ArtifactsDirDefault:    filepath.ToSlash(filepath.Join(projectEvalScenarioDir, "runs")),
	ArtifactsOnFailureHelp: "write eval artifacts automatically when a run fails",
	StartSingle:            "Running eval with %s (%d turns)\n",
	StartSuite:             "Running eval suite with %d scenarios\n",
	PassedSingle:           "Eval passed",
	PassedSuite:            "Eval suite passed",
}

func normalizeDoctorChatDisplay(display doctorChatDisplay) doctorChatDisplay {
	if display.Command == "" {
		display.Command = doctorChatDisplayLabels.Command
	}
	if display.ScenarioHeading == "" {
		display.ScenarioHeading = doctorChatDisplayLabels.ScenarioHeading
	}
	if display.RunsHeading == "" {
		display.RunsHeading = doctorChatDisplayLabels.RunsHeading
	}
	if display.RunHeading == "" {
		display.RunHeading = doctorChatDisplayLabels.RunHeading
	}
	if display.ModelHelp == "" {
		display.ModelHelp = doctorChatDisplayLabels.ModelHelp
	}
	if display.ScenarioPathHelp == "" {
		display.ScenarioPathHelp = doctorChatDisplayLabels.ScenarioPathHelp
	}
	if display.ProjectHelp == "" {
		display.ProjectHelp = doctorChatDisplayLabels.ProjectHelp
	}
	if display.ListHelp == "" {
		display.ListHelp = doctorChatDisplayLabels.ListHelp
	}
	if display.JSONReportHelp == "" {
		display.JSONReportHelp = doctorChatDisplayLabels.JSONReportHelp
	}
	if display.OutReportHelp == "" {
		display.OutReportHelp = doctorChatDisplayLabels.OutReportHelp
	}
	if display.JUnitHelp == "" {
		display.JUnitHelp = doctorChatDisplayLabels.JUnitHelp
	}
	if display.ArtifactsHelp == "" {
		display.ArtifactsHelp = doctorChatDisplayLabels.ArtifactsHelp
	}
	if display.ArtifactsDirHelp == "" {
		display.ArtifactsDirHelp = doctorChatDisplayLabels.ArtifactsDirHelp
	}
	if display.ArtifactsDirDefault == "" {
		display.ArtifactsDirDefault = doctorChatDisplayLabels.ArtifactsDirDefault
	}
	if display.ArtifactsOnFailureHelp == "" {
		display.ArtifactsOnFailureHelp = doctorChatDisplayLabels.ArtifactsOnFailureHelp
	}
	if display.StartSingle == "" {
		display.StartSingle = doctorChatDisplayLabels.StartSingle
	}
	if display.StartSuite == "" {
		display.StartSuite = doctorChatDisplayLabels.StartSuite
	}
	if display.PassedSingle == "" {
		display.PassedSingle = doctorChatDisplayLabels.PassedSingle
	}
	if display.PassedSuite == "" {
		display.PassedSuite = doctorChatDisplayLabels.PassedSuite
	}
	return display
}

func runDoctorCommand(args []string) error {
	subCmd := "check"
	if len(args) > 0 {
		subCmd = strings.TrimSpace(args[0])
	}

	switch subCmd {
	case "", "check", "config":
		return runConfigCommand([]string{"check"})
	case "isolation", "sandbox":
		return runDoctorIsolationCommand(args[1:])
	case "chat":
		if len(args) > 1 {
			switch strings.TrimSpace(args[1]) {
			case "init":
				return runDoctorChatInitCommand(args[2:])
			case "runs", "artifacts":
				return runDoctorChatRunsCommand(args[2:])
			}
		}
		return runDoctorChatCommand(args[1:])
	default:
		return fmt.Errorf("unknown doctor command: %s (use check, isolation, or chat)", subCmd)
	}
}

func runDoctorIsolationCommand(args []string) error {
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("doctor isolation: getwd: %w", err)
	}
	return runDoctorIsolationCommandWithIO(context.Background(), args, workDir, os.Stdout, os.Stderr)
}

func runDoctorIsolationCommandWithIO(ctx context.Context, args []string, workDir string, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	fs := flag.NewFlagSet("doctor isolation", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonOut := fs.Bool("json", false, "print machine-readable JSON capabilities")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("doctor isolation: unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	caps, err := overlay.ProbeCellCapabilities(ctx, workDir)
	if err != nil {
		return fmt.Errorf("doctor isolation: %w", err)
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(caps)
	}

	fmt.Fprintf(stdout, "Backend:                 %s\n", caps.Backend)
	fmt.Fprintf(stdout, "Max tier:                %d\n", caps.MaxTier)
	fmt.Fprintf(stdout, "Trust boundary:          %s\n", caps.TrustBoundary)
	fmt.Fprintf(stdout, "Multi-tenant safe:       %t\n", caps.MultiTenantSafe)
	fmt.Fprintf(stdout, "KVM:                     %t\n", caps.KVM)
	fmt.Fprintf(stdout, "VirtualizationFramework: %t\n", caps.VirtualizationFramework)
	fmt.Fprintf(stdout, "Landlock:                %t (ABI %d)\n", caps.Landlock, caps.LandlockABI)
	fmt.Fprintf(stdout, "OverlayFS:               %t\n", caps.OverlayFS)
	if caps.Hypervisor != "" {
		fmt.Fprintf(stdout, "Hypervisor:              %s\n", caps.Hypervisor)
	}
	if caps.UnavailableReason != "" {
		fmt.Fprintf(stdout, "Unavailable reason:      %s\n", caps.UnavailableReason)
	}
	if caps.MaxTier < uint8(cells.TierDedicatedVM) {
		fmt.Fprintln(stdout, "\nTier-2 hardware VM setup hints:")
		fmt.Fprintln(stdout, "  Linux (KVM):    CELLS_VM_HYPERVISOR=firecracker|cloud-hypervisor CELLS_VM_KERNEL=... CELLS_VM_ROOTFS=...")
		fmt.Fprintln(stdout, "  macOS (VZ):     CELLS_VZ_HELPER=vfkit|cells-vz-helper CELLS_VZ_KERNEL=... CELLS_VZ_ROOTFS=...")
	}
	return nil
}

func runEvalCommand(args []string) error {
	if len(args) == 0 {
		return runDoctorChatCommand(evalDoctorChatArgs(nil))
	}
	switch strings.TrimSpace(args[0]) {
	case "init":
		return runEvalInitCommand(args[1:])
	case "commit":
		return runEvalCommitCommand(args[1:])
	case "list":
		return runDoctorChatCommandWithOptions(evalDoctorChatArgs(append([]string{"-list"}, args[1:]...)), findProjectEvalScenarioDir, evalDisplayLabels)
	case "run":
		return runDoctorChatCommandWithOptions(evalDoctorChatArgs(args[1:]), findProjectEvalScenarioDir, evalDisplayLabels)
	case "runs", "artifacts":
		rest := args[1:]
		if len(rest) > 0 && strings.TrimSpace(rest[0]) == "show" {
			return runDoctorChatRunShowCommandWithOptions(evalDoctorChatRunsArgs(rest[1:]), findProjectEvalScenarioDir, evalDisplayLabels)
		}
		return runDoctorChatRunsCommandWithOptions(evalDoctorChatRunsArgs(rest), findProjectEvalScenarioDir, evalDisplayLabels)
	case "show":
		return runDoctorChatRunShowCommandWithOptions(evalDoctorChatRunsArgs(args[1:]), findProjectEvalScenarioDir, evalDisplayLabels)
	default:
		return runDoctorChatCommandWithOptions(evalDoctorChatArgs(args), findProjectEvalScenarioDir, evalDisplayLabels)
	}
}

func evalDoctorChatArgs(args []string) []string {
	out := append([]string(nil), args...)
	if doctorChatArgsSpecifyScenarioRoot(out) {
		return out
	}
	return append([]string{"-project"}, out...)
}

func evalDoctorChatRunsArgs(args []string) []string {
	out := append([]string(nil), args...)
	if doctorChatRunsArgsSpecifyRoot(out) {
		return out
	}
	return append([]string{"-project"}, out...)
}

func doctorChatArgsSpecifyScenarioRoot(args []string) bool {
	for _, arg := range args {
		switch {
		case arg == "-project" || arg == "--project":
			return true
		case arg == "-scenario" || arg == "--scenario":
			return true
		case strings.HasPrefix(arg, "-scenario=") || strings.HasPrefix(arg, "--scenario="):
			return true
		case strings.HasPrefix(arg, "-project=") || strings.HasPrefix(arg, "--project="):
			return true
		}
	}
	return false
}

func doctorChatRunsArgsSpecifyRoot(args []string) bool {
	for _, arg := range args {
		switch {
		case arg == "-project" || arg == "--project":
			return true
		case arg == "-path" || arg == "--path":
			return true
		case strings.HasPrefix(arg, "-project=") || strings.HasPrefix(arg, "--project="):
			return true
		case strings.HasPrefix(arg, "-path=") || strings.HasPrefix(arg, "--path="):
			return true
		}
	}
	return false
}

type doctorChatInitResult struct {
	Name        string   `json:"name"`
	Root        string   `json:"root"`
	Path        string   `json:"path"`
	Created     []string `json:"created,omitempty"`
	Existing    []string `json:"existing,omitempty"`
	Overwritten []string `json:"overwritten,omitempty"`
	DryRun      bool     `json:"dry_run,omitempty"`
}

type doctorChatInitOptions struct {
	Root        string
	ScenarioDir string
	Name        string
	Description string
	Model       string
	Tags        []string
	Force       bool
	DryRun      bool
}

type doctorChatRunsInventory struct {
	Root  string                 `json:"root"`
	Count int                    `json:"count"`
	Runs  []doctorChatRunSummary `json:"runs,omitempty"`
}

type doctorChatRunSummary struct {
	ID              string `json:"id"`
	Path            string `json:"path"`
	GeneratedAt     string `json:"generated_at,omitempty"`
	Passed          bool   `json:"passed"`
	Project         bool   `json:"project,omitempty"`
	ScenarioCount   int    `json:"scenario_count"`
	PassedScenarios int    `json:"passed_scenarios"`
	FailedScenarios int    `json:"failed_scenarios"`
	Report          string `json:"report,omitempty"`
	Summary         string `json:"summary,omitempty"`
	FirstTranscript string `json:"first_transcript,omitempty"`
	Error           string `json:"error,omitempty"`
}

type doctorChatRunDetail struct {
	Run         doctorChatRunSummary        `json:"run"`
	Manifest    doctorChatArtifactsManifest `json:"manifest"`
	Transcripts []doctorChatTranscriptView  `json:"transcripts,omitempty"`
}

type doctorChatTranscriptView struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Content string `json:"content,omitempty"`
}

func runDoctorChatInitCommand(args []string) error {
	fs := flag.NewFlagSet("doctor chat init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	pathFlag := fs.String("path", ".", "project root where .buckley/chatchecks should be created")
	description := fs.String("description", "", "scenario description")
	modelID := fs.String("model", chatcheck.DefaultModel, "model to use when running this scenario")
	var tags stringListFlag
	fs.Var(&tags, "tag", "scenario tag (repeatable, comma-separated)")
	force := fs.Bool("force", false, "overwrite scenario file if it already exists")
	dryRun := fs.Bool("dry-run", false, "show what would be created without writing files")
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON")
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: buckley doctor chat init [--path <dir>] [--description <text>] [--model <id>] [--tag <tag>] [--force] [--dry-run] [--json|--format json] <scenario>")
	}
	if err := normalizeJSONFormatFlag(*format, jsonOutput); err != nil {
		return err
	}
	result, err := initProjectChatCheck(doctorChatInitOptions{
		Root:        *pathFlag,
		ScenarioDir: projectChatCheckScenarioDir,
		Name:        fs.Arg(0),
		Description: *description,
		Model:       *modelID,
		Tags:        tags.Values(),
		Force:       *force,
		DryRun:      *dryRun,
	})
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}
	printDoctorChatInitResult(os.Stdout, result)
	return nil
}

func runEvalInitCommand(args []string) error {
	fs := flag.NewFlagSet("eval init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	pathFlag := fs.String("path", ".", "project root where evals should be created")
	description := fs.String("description", "", "scenario description")
	modelID := fs.String("model", chatcheck.DefaultModel, "model to use when running this scenario")
	var tags stringListFlag
	fs.Var(&tags, "tag", "scenario tag (repeatable, comma-separated)")
	force := fs.Bool("force", false, "overwrite scenario file if it already exists")
	dryRun := fs.Bool("dry-run", false, "show what would be created without writing files")
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON")
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: buckley eval init [--path <dir>] [--description <text>] [--model <id>] [--tag <tag>] [--force] [--dry-run] [--json|--format json] <scenario>")
	}
	if err := normalizeJSONFormatFlag(*format, jsonOutput); err != nil {
		return err
	}
	result, err := initProjectChatCheck(doctorChatInitOptions{
		Root:        *pathFlag,
		ScenarioDir: projectEvalScenarioDir,
		Name:        fs.Arg(0),
		Description: *description,
		Model:       *modelID,
		Tags:        tags.Values(),
		Force:       *force,
		DryRun:      *dryRun,
	})
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}
	printEvalInitResult(os.Stdout, result)
	return nil
}

func runDoctorChatRunsCommand(args []string) error {
	return runDoctorChatRunsCommandWithOptions(args, findProjectChatCheckScenarioDir, doctorChatDisplayLabels)
}

func runDoctorChatRunsCommandWithOptions(args []string, resolver doctorChatProjectResolver, display doctorChatDisplay) error {
	if len(args) > 0 && strings.TrimSpace(args[0]) == "show" {
		return runDoctorChatRunShowCommandWithOptions(args[1:], resolver, display)
	}
	display = normalizeDoctorChatDisplay(display)

	fs := flag.NewFlagSet(display.Command+" runs", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	pathFlag := fs.String("path", "", "run artifact root to inspect")
	projectRuns := fs.Bool("project", false, "inspect project run artifacts")
	limit := fs.Int("limit", 10, "maximum runs to list (0 for all)")
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON")
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: buckley %s runs [--project|--path <dir>] [--limit n] [--json|--format json]", display.Command)
	}
	if strings.TrimSpace(*pathFlag) != "" && *projectRuns {
		return fmt.Errorf("%s runs --path cannot be combined with --project", display.Command)
	}
	if *limit < 0 {
		return fmt.Errorf("%s runs --limit cannot be negative", display.Command)
	}
	if err := normalizeJSONFormatFlag(*format, jsonOutput); err != nil {
		return err
	}
	root, err := resolveDoctorChatRunsRootWithResolver(*pathFlag, *projectRuns, resolver)
	if err != nil {
		return err
	}
	inventory, err := listDoctorChatRuns(root, *limit)
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(inventory)
	}
	printDoctorChatRunsInventoryWithHeading(os.Stdout, inventory, display.RunsHeading)
	return nil
}

func runDoctorChatRunShowCommandWithOptions(args []string, resolver doctorChatProjectResolver, display doctorChatDisplay) error {
	display = normalizeDoctorChatDisplay(display)
	fs := flag.NewFlagSet(display.Command+" runs show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	pathFlag := fs.String("path", "", "run artifact root to inspect")
	projectRuns := fs.Bool("project", false, "inspect project run artifacts")
	includeTranscript := fs.Bool("transcript", false, "include transcript content in the output")
	jsonOutput := fs.Bool("json", false, "print machine-readable JSON")
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("usage: buckley %s runs show [--project|--path <dir>] [--transcript] [--json|--format json] [run-id|latest]", display.Command)
	}
	if strings.TrimSpace(*pathFlag) != "" && *projectRuns {
		return fmt.Errorf("%s runs show --path cannot be combined with --project", display.Command)
	}
	if err := normalizeJSONFormatFlag(*format, jsonOutput); err != nil {
		return err
	}
	runID := "latest"
	if fs.NArg() == 1 {
		runID = fs.Arg(0)
	}
	root, err := resolveDoctorChatRunsRootWithResolver(*pathFlag, *projectRuns, resolver)
	if err != nil {
		return err
	}
	detail, err := loadDoctorChatRunDetail(root, runID, *includeTranscript)
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(detail)
	}
	printDoctorChatRunDetailWithHeading(os.Stdout, detail, *includeTranscript, display.RunHeading)
	return nil
}

func runDoctorChatCommand(args []string) error {
	return runDoctorChatCommandWithOptions(args, findProjectChatCheckScenarioDir, doctorChatDisplayLabels)
}

func runDoctorChatCommandWithOptions(args []string, resolver doctorChatProjectResolver, display doctorChatDisplay) error {
	display = normalizeDoctorChatDisplay(display)
	defaultModel := strings.TrimSpace(os.Getenv(envBuckleyChatCheckModel))
	if defaultModel == "" {
		defaultModel = chatcheck.DefaultModel
	}

	fs := flag.NewFlagSet(display.Command, flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage of %s [scenario-id ...]:\n", display.Command)
		fs.PrintDefaults()
	}
	modelID := fs.String("model", defaultModel, display.ModelHelp)
	timeout := fs.Duration("timeout", 45*time.Second, "per-turn timeout")
	scenarioPath := fs.String("scenario", "", display.ScenarioPathHelp)
	projectScenarios := fs.Bool("project", false, display.ProjectHelp)
	var tagFilters stringListFlag
	var nameFilters stringListFlag
	fs.Var(&tagFilters, "tag", "only run/list scenarios with this tag (repeatable, comma-separated)")
	fs.Var(&nameFilters, "name", "only run/list scenarios whose name or description contains this text (repeatable, comma-separated)")
	listScenarios := fs.Bool("list", false, display.ListHelp)
	jsonOutput := fs.Bool("json", false, display.JSONReportHelp)
	outPath := fs.String("out", "", display.OutReportHelp)
	junitPath := fs.String("junit", "", display.JUnitHelp)
	writeArtifacts := fs.Bool("artifacts", false, display.ArtifactsHelp)
	writeFailureArtifacts := fs.Bool("artifacts-on-failure", true, display.ArtifactsOnFailureHelp)
	artifactsDir := fs.String("artifacts-dir", display.ArtifactsDirDefault, display.ArtifactsDirHelp)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *listScenarios && strings.TrimSpace(*junitPath) != "" {
		return fmt.Errorf("doctor chat -junit cannot be used with -list")
	}
	if *listScenarios && *writeArtifacts {
		return fmt.Errorf("doctor chat -artifacts cannot be used with -list")
	}
	resolvedScenarioPath, err := resolveDoctorChatScenarioPathWithResolver(*scenarioPath, *projectScenarios, resolver)
	if err != nil {
		return err
	}

	scenarios, err := resolveDoctorChatScenarios(*modelID, *timeout, resolvedScenarioPath, flagWasSet(fs, "model"), flagWasSet(fs, "timeout"))
	if err != nil {
		return err
	}
	selector := chatcheck.ScenarioSelector{
		IDs:          fs.Args(),
		NameContains: nameFilters.Values(),
		Tags:         tagFilters.Values(),
	}
	scenarios = chatcheck.FilterScenarios(scenarios, selector)
	if len(scenarios) == 0 {
		return fmt.Errorf("no chat check scenarios matched filters: %s", formatScenarioSelector(selector))
	}
	if *listScenarios {
		inventory := buildDoctorChatScenarioInventory(scenarios)
		if *outPath != "" {
			if err := writeChatCheckReport(*outPath, inventory); err != nil {
				return err
			}
		}
		if *jsonOutput {
			return printChatCheckJSON(os.Stdout, inventory)
		}
		printDoctorChatScenarioInventoryWithHeading(os.Stdout, inventory, display.ScenarioHeading)
		return nil
	}

	_, mgr, store, err := initDependenciesFn()
	if err != nil {
		return err
	}
	defer store.Close()

	if *jsonOutput {
		printChatCheckStart(os.Stderr, scenarios, display)
	} else {
		printChatCheckStart(os.Stdout, scenarios, display)
	}
	report, runErr := runDoctorChatCheck(context.Background(), chatcheck.Runner{Client: mgr}, scenarios)
	if *outPath != "" {
		if err := writeChatCheckReport(*outPath, report); err != nil {
			return err
		}
	}
	if *junitPath != "" {
		if err := writeChatCheckJUnitReport(*junitPath, report); err != nil {
			return err
		}
	}
	artifactRunDir := ""
	if shouldWriteChatCheckArtifacts(report, *writeArtifacts, *writeFailureArtifacts) {
		var err error
		artifactRoot := resolveChatCheckArtifactRoot(*artifactsDir, *projectScenarios, resolvedScenarioPath, flagWasSet(fs, "artifacts-dir"))
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("get working directory: %w", err)
		}
		artifactContext := buildDoctorChatArtifactContext(cwd, resolvedScenarioPath, artifactRoot, *projectScenarios, selector, scenarios)
		artifactRunDir, err = writeChatCheckArtifacts(artifactRoot, report, time.Now(), artifactContext)
		if err != nil {
			return err
		}
	}
	if *jsonOutput {
		if artifactRunDir != "" {
			fmt.Fprintf(os.Stderr, "Artifacts: %s\n", artifactRunDir)
		}
		if err := printChatCheckJSON(os.Stdout, report); err != nil {
			return err
		}
	} else {
		printChatCheckReport(os.Stdout, report)
		if artifactRunDir != "" {
			fmt.Fprintf(os.Stdout, "Artifacts: %s\n", artifactRunDir)
		}
	}
	if runErr != nil {
		return withExitCode(runErr, 1)
	}
	if !*jsonOutput {
		if len(scenarios) == 1 {
			fmt.Println(display.PassedSingle)
		} else {
			fmt.Println(display.PassedSuite)
		}
	}
	return nil
}

func resolveDoctorChatScenarioPath(scenarioPath string, useProject bool) (string, error) {
	return resolveDoctorChatScenarioPathWithResolver(scenarioPath, useProject, findProjectChatCheckScenarioDir)
}

func resolveDoctorChatScenarioPathWithResolver(scenarioPath string, useProject bool, resolver doctorChatProjectResolver) (string, error) {
	scenarioPath = strings.TrimSpace(scenarioPath)
	if !useProject {
		return scenarioPath, nil
	}
	if scenarioPath != "" {
		return "", fmt.Errorf("doctor chat -project cannot be combined with -scenario")
	}
	if resolver == nil {
		resolver = findProjectChatCheckScenarioDir
	}
	return resolver(".")
}

func findProjectChatCheckScenarioDir(start string) (string, error) {
	return findProjectScenarioDir(start, []string{projectChatCheckScenarioDir, projectEvalScenarioDir})
}

func findProjectEvalScenarioDir(start string) (string, error) {
	return findProjectScenarioDir(start, []string{projectEvalScenarioDir, projectChatCheckScenarioDir})
}

func findProjectScenarioDir(start string, rels []string) (string, error) {
	start = strings.TrimSpace(start)
	if start == "" {
		start = "."
	}
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", fmt.Errorf("resolve project chat check start: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("stat project chat check start: %w", err)
	}
	if !info.IsDir() {
		dir = filepath.Dir(dir)
	}

	for {
		for _, rel := range rels {
			candidate := filepath.Join(dir, rel)
			info, err := os.Stat(candidate)
			if err == nil {
				if !info.IsDir() {
					return "", fmt.Errorf("project chat check scenario path is not a directory: %s", candidate)
				}
				return candidate, nil
			}
			if !os.IsNotExist(err) {
				return "", fmt.Errorf("stat project chat check scenarios: %w", err)
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", fmt.Errorf("project chat check scenarios not found: %s or %s", projectChatCheckScenarioDir, projectEvalScenarioDir)
}

func initProjectChatCheck(opts doctorChatInitOptions) (doctorChatInitResult, error) {
	name, err := cleanDoctorChatScenarioName(opts.Name)
	if err != nil {
		return doctorChatInitResult{}, err
	}
	root := strings.TrimSpace(opts.Root)
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return doctorChatInitResult{}, fmt.Errorf("resolve chat check init path: %w", err)
	}
	if info, err := os.Stat(absRoot); err == nil {
		if !info.IsDir() {
			return doctorChatInitResult{}, fmt.Errorf("chat check init path is not a directory: %s", absRoot)
		}
	} else if !os.IsNotExist(err) {
		return doctorChatInitResult{}, fmt.Errorf("stat chat check init path: %w", err)
	}

	scenarioRel, err := cleanProjectScenarioDir(opts.ScenarioDir)
	if err != nil {
		return doctorChatInitResult{}, err
	}
	scenarioDir := filepath.Join(absRoot, filepath.FromSlash(scenarioRel))
	scenarioFile := filepath.Join(scenarioDir, filepath.FromSlash(name)+".yaml")
	result := doctorChatInitResult{
		Name:   name,
		Root:   absRoot,
		Path:   scenarioFile,
		DryRun: opts.DryRun,
	}
	if _, _, _, err := ensureChatCheckInitPath(absRoot, "", true, false, opts.DryRun); err != nil {
		return doctorChatInitResult{}, err
	}
	for _, dir := range scenarioInitDirs(absRoot, scenarioRel, scenarioFile) {
		created, existing, _, err := ensureChatCheckInitPath(dir, "", true, false, opts.DryRun)
		if err != nil {
			return doctorChatInitResult{}, err
		}
		rel := agentInitRelativePath(absRoot, dir, true)
		if created {
			result.Created = append(result.Created, rel)
		} else if existing {
			result.Existing = append(result.Existing, rel)
		}
	}

	content := renderChatCheckScenarioYAML(opts, name)
	created, existing, overwritten, err := ensureChatCheckInitPath(scenarioFile, content, false, opts.Force, opts.DryRun)
	if err != nil {
		return doctorChatInitResult{}, err
	}
	rel := agentInitRelativePath(absRoot, scenarioFile, false)
	switch {
	case overwritten:
		result.Overwritten = append(result.Overwritten, rel)
	case created:
		result.Created = append(result.Created, rel)
	case existing:
		result.Existing = append(result.Existing, rel)
	}
	return result, nil
}

func cleanProjectScenarioDir(value string) (string, error) {
	value = filepath.ToSlash(strings.TrimSpace(value))
	if value == "" {
		value = projectChatCheckScenarioDir
	}
	value = strings.Trim(value, "/")
	value = filepath.ToSlash(filepath.Clean(value))
	if value == "." || value == "" || strings.HasPrefix(value, "../") || value == ".." || filepath.IsAbs(value) {
		return "", fmt.Errorf("invalid project scenario directory: %s", value)
	}
	return value, nil
}

func scenarioInitDirs(root, scenarioRel, scenarioFile string) []string {
	dirs := []string{}
	if strings.HasPrefix(filepath.ToSlash(scenarioRel), ".buckley/") {
		dirs = append(dirs, filepath.Join(root, ".buckley"))
	}
	dirs = append(dirs, filepath.Join(root, filepath.FromSlash(scenarioRel)), filepath.Dir(scenarioFile))
	seen := map[string]struct{}{}
	out := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		dir = filepath.Clean(dir)
		if _, ok := seen[dir]; ok {
			continue
		}
		seen[dir] = struct{}{}
		out = append(out, dir)
	}
	return out
}

func ensureChatCheckInitPath(path, content string, dir, force, dryRun bool) (created bool, existing bool, overwritten bool, err error) {
	info, statErr := os.Stat(path)
	if statErr == nil {
		if dir {
			if !info.IsDir() {
				return false, false, false, fmt.Errorf("chat check init path exists and is not a directory: %s", path)
			}
			return false, true, false, nil
		}
		if info.IsDir() {
			return false, false, false, fmt.Errorf("chat check init path exists and is a directory: %s", path)
		}
		if !force {
			return false, true, false, nil
		}
		if dryRun {
			return false, false, true, nil
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return false, false, false, fmt.Errorf("write chat check scenario: %w", err)
		}
		return false, false, true, nil
	}
	if !os.IsNotExist(statErr) {
		return false, false, false, fmt.Errorf("stat chat check init path: %w", statErr)
	}
	if dryRun {
		return true, false, false, nil
	}
	if dir {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return false, false, false, fmt.Errorf("create chat check directory: %w", err)
		}
		return true, false, false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, false, false, fmt.Errorf("create chat check parent directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return false, false, false, fmt.Errorf("write chat check scenario: %w", err)
	}
	return true, false, false, nil
}

func cleanDoctorChatScenarioName(value string) (string, error) {
	value = filepath.ToSlash(strings.TrimSpace(value))
	switch strings.ToLower(filepath.Ext(value)) {
	case ".yaml", ".yml", ".json":
		value = strings.TrimSuffix(value, filepath.Ext(value))
	}
	return cleanAgentSkillName(value)
}

func renderChatCheckScenarioYAML(opts doctorChatInitOptions, name string) string {
	modelID := strings.TrimSpace(opts.Model)
	if modelID == "" {
		modelID = chatcheck.DefaultModel
	}
	description := strings.TrimSpace(opts.Description)
	if description == "" {
		description = "Checks Buckley multi-turn chat continuity."
	}
	tags := normalizeChatCheckInitTags(opts.Tags)
	scenario := chatcheck.DefaultScenario(modelID)
	scenario.Name = name
	scenario.Description = description
	scenario.Tags = tags
	scenario.SessionID = "buckley-chat-check-" + strings.ReplaceAll(filepath.Base(filepath.ToSlash(name)), "_", "-")

	var b strings.Builder
	fmt.Fprintf(&b, "description: %s\n", quoteYAMLString(scenario.Description))
	fmt.Fprintf(&b, "name: %s\n", quoteYAMLString(scenario.Name))
	b.WriteString("tags:\n")
	for _, tag := range scenario.Tags {
		fmt.Fprintf(&b, "  - %s\n", quoteYAMLString(tag))
	}
	fmt.Fprintf(&b, "model: %s\n", quoteYAMLString(scenario.Model))
	b.WriteString("timeout: \"45s\"\n")
	fmt.Fprintf(&b, "max_tokens: %d\n", scenario.MaxTokens)
	fmt.Fprintf(&b, "session_id: %s\n", quoteYAMLString(scenario.SessionID))
	fmt.Fprintf(&b, "system_prompt: %s\n", quoteYAMLString(scenario.SystemPrompt))
	b.WriteString("turns:\n")
	for _, turn := range scenario.Turns {
		fmt.Fprintf(&b, "  - user: %s\n", quoteYAMLString(turn.User))
		if len(turn.WantContains) > 0 {
			b.WriteString("    want_contains:\n")
			for _, want := range turn.WantContains {
				fmt.Fprintf(&b, "      - %s\n", quoteYAMLString(want))
			}
		}
		if turn.MinChars > 0 {
			fmt.Fprintf(&b, "    min_chars: %d\n", turn.MinChars)
		}
	}
	return b.String()
}

func normalizeChatCheckInitTags(values []string) []string {
	if len(values) == 0 {
		return []string{"chat", "smoke"}
	}
	return normalizeChatCheckTags(values)
}

func normalizeChatCheckTags(values []string) []string {
	seen := map[string]struct{}{}
	out := []string{}
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			tag := strings.ToLower(strings.TrimSpace(part))
			if tag == "" {
				continue
			}
			if _, ok := seen[tag]; ok {
				continue
			}
			seen[tag] = struct{}{}
			out = append(out, tag)
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		return []string{"chat", "smoke"}
	}
	return out
}

func printDoctorChatInitResult(w io.Writer, result doctorChatInitResult) {
	action := "Created"
	if result.DryRun {
		action = "Would create"
	}
	fmt.Fprintf(w, "%s chat check scenario %s at %s\n", action, result.Name, result.Path)
	printPathList(w, "Created", "Would create", result.Created, result.DryRun)
	printPathList(w, "Overwritten", "Would overwrite", result.Overwritten, result.DryRun)
	printPathList(w, "Existing", "Existing", result.Existing, false)
	fmt.Fprintln(w, "Next: buckley doctor chat -project -list")
}

func printEvalInitResult(w io.Writer, result doctorChatInitResult) {
	action := "Created"
	if result.DryRun {
		action = "Would create"
	}
	fmt.Fprintf(w, "%s chat eval scenario %s at %s\n", action, result.Name, result.Path)
	printPathList(w, "Created", "Would create", result.Created, result.DryRun)
	printPathList(w, "Overwritten", "Would overwrite", result.Overwritten, result.DryRun)
	printPathList(w, "Existing", "Existing", result.Existing, false)
	fmt.Fprintln(w, "Next: buckley eval list")
}

func resolveChatCheckArtifactRoot(configured string, useProject bool, scenarioPath string, explicit bool) string {
	configured = strings.TrimSpace(configured)
	if explicit || !useProject {
		return configured
	}
	scenarioPath = strings.TrimSpace(scenarioPath)
	if scenarioPath == "" {
		return configured
	}
	return filepath.Join(scenarioPath, "runs")
}

func resolveDoctorChatRunsRootWithResolver(path string, project bool, resolver doctorChatProjectResolver) (string, error) {
	path = strings.TrimSpace(path)
	if project {
		if resolver == nil {
			resolver = findProjectChatCheckScenarioDir
		}
		scenarioRoot, err := resolver(".")
		if err != nil {
			return "", err
		}
		return filepath.Join(scenarioRoot, "runs"), nil
	}
	if path == "" {
		path = defaultChatCheckArtifactRoot
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve chat check runs path: %w", err)
	}
	return abs, nil
}

type junitTestSuite struct {
	XMLName   xml.Name        `xml:"testsuite"`
	Name      string          `xml:"name,attr"`
	Tests     int             `xml:"tests,attr"`
	Failures  int             `xml:"failures,attr"`
	Errors    int             `xml:"errors,attr"`
	Time      string          `xml:"time,attr"`
	TestCases []junitTestCase `xml:"testcase"`
}

type junitTestCase struct {
	ClassName string        `xml:"classname,attr"`
	Name      string        `xml:"name,attr"`
	Time      string        `xml:"time,attr"`
	Failure   *junitFailure `xml:"failure,omitempty"`
	SystemOut string        `xml:"system-out,omitempty"`
}

type junitFailure struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

type doctorChatArtifactsManifest struct {
	GeneratedAt time.Time                  `json:"generated_at"`
	Context     doctorChatArtifactContext  `json:"context"`
	Report      string                     `json:"report"`
	Results     []doctorChatArtifactEntry  `json:"results"`
	Artifacts   doctorChatArtifactLocation `json:"artifacts"`
}

type doctorChatArtifactContext struct {
	WorkDir       string                        `json:"workdir,omitempty"`
	ScenarioPath  string                        `json:"scenario_path,omitempty"`
	Project       bool                          `json:"project"`
	ArtifactRoot  string                        `json:"artifact_root,omitempty"`
	Selector      doctorChatArtifactSelector    `json:"selector"`
	ScenarioCount int                           `json:"scenario_count"`
	Scenarios     []doctorChatScenarioSummary   `json:"scenarios,omitempty"`
	Git           *doctorChatArtifactGitContext `json:"git,omitempty"`
}

type doctorChatArtifactSelector struct {
	IDs          []string `json:"ids,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	NameContains []string `json:"name_contains,omitempty"`
}

type doctorChatArtifactGitContext struct {
	Branch string `json:"branch,omitempty"`
	SHA    string `json:"sha,omitempty"`
}

type doctorChatArtifactLocation struct {
	Report         string `json:"report"`
	Summary        string `json:"summary"`
	ResultsDir     string `json:"results_dir"`
	TranscriptsDir string `json:"transcripts_dir,omitempty"`
}

type doctorChatArtifactEntry struct {
	Name           string `json:"name"`
	Path           string `json:"path"`
	Transcript     string `json:"transcript,omitempty"`
	Passed         bool   `json:"passed"`
	Error          string `json:"error,omitempty"`
	Turns          int    `json:"turns"`
	DurationMillis int64  `json:"duration_ms"`
}

func listDoctorChatRuns(root string, limit int) (doctorChatRunsInventory, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		root = defaultChatCheckArtifactRoot
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return doctorChatRunsInventory{}, fmt.Errorf("resolve chat check runs root: %w", err)
	}
	inventory := doctorChatRunsInventory{Root: absRoot}
	entries, err := os.ReadDir(absRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return inventory, nil
		}
		return doctorChatRunsInventory{}, fmt.Errorf("read chat check runs: %w", err)
	}
	runDirs := make([]os.DirEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			runDirs = append(runDirs, entry)
		}
	}
	sort.Slice(runDirs, func(i, j int) bool {
		return runDirs[i].Name() > runDirs[j].Name()
	})
	if limit > 0 && len(runDirs) > limit {
		runDirs = runDirs[:limit]
	}
	for _, entry := range runDirs {
		inventory.Runs = append(inventory.Runs, readDoctorChatRunSummary(absRoot, entry.Name()))
	}
	inventory.Count = len(inventory.Runs)
	return inventory, nil
}

func readDoctorChatRunSummary(root, id string) doctorChatRunSummary {
	runPath := filepath.Join(root, id)
	summary := doctorChatRunSummary{
		ID:      id,
		Path:    runPath,
		Summary: filepath.Join(runPath, "summary.json"),
	}
	manifest, err := readDoctorChatRunManifest(runPath)
	if err != nil {
		summary.Error = err.Error()
		return summary
	}
	summary.Project = manifest.Context.Project
	summary.ScenarioCount = manifest.Context.ScenarioCount
	if summary.ScenarioCount == 0 {
		summary.ScenarioCount = len(manifest.Results)
	}
	if !manifest.GeneratedAt.IsZero() {
		summary.GeneratedAt = manifest.GeneratedAt.Format(time.RFC3339Nano)
	}
	if strings.TrimSpace(manifest.Report) != "" {
		summary.Report = filepath.Join(runPath, filepath.FromSlash(manifest.Report))
	}
	for _, result := range manifest.Results {
		if result.Passed {
			summary.PassedScenarios++
		} else {
			summary.FailedScenarios++
		}
		if summary.FirstTranscript == "" && strings.TrimSpace(result.Transcript) != "" {
			summary.FirstTranscript = filepath.Join(runPath, filepath.FromSlash(result.Transcript))
		}
	}
	summary.Passed = summary.Error == "" && summary.FailedScenarios == 0 && len(manifest.Results) > 0
	return summary
}

func readDoctorChatRunManifest(runPath string) (doctorChatArtifactsManifest, error) {
	summaryPath := filepath.Join(runPath, "summary.json")
	data, err := os.ReadFile(summaryPath)
	if err != nil {
		return doctorChatArtifactsManifest{}, fmt.Errorf("read summary: %w", err)
	}
	var manifest doctorChatArtifactsManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return doctorChatArtifactsManifest{}, fmt.Errorf("parse summary: %w", err)
	}
	return manifest, nil
}

func loadDoctorChatRunDetail(root, id string, includeTranscript bool) (doctorChatRunDetail, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		root = defaultChatCheckArtifactRoot
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return doctorChatRunDetail{}, fmt.Errorf("resolve chat check runs root: %w", err)
	}
	runID, err := resolveDoctorChatRunID(absRoot, id)
	if err != nil {
		return doctorChatRunDetail{}, err
	}
	runPath := filepath.Join(absRoot, runID)
	summary := readDoctorChatRunSummary(absRoot, runID)
	if summary.Error != "" {
		return doctorChatRunDetail{}, fmt.Errorf("chat check run %s is invalid: %s", runID, summary.Error)
	}
	manifest, err := readDoctorChatRunManifest(runPath)
	if err != nil {
		return doctorChatRunDetail{}, err
	}
	detail := doctorChatRunDetail{
		Run:      summary,
		Manifest: manifest,
	}
	for _, result := range manifest.Results {
		if strings.TrimSpace(result.Transcript) == "" {
			continue
		}
		path, err := resolveDoctorChatTranscriptPath(runPath, result.Transcript)
		if err != nil {
			return doctorChatRunDetail{}, fmt.Errorf("invalid transcript path for %s: %w", result.Name, err)
		}
		view := doctorChatTranscriptView{
			Name: result.Name,
			Path: path,
		}
		if includeTranscript {
			data, err := os.ReadFile(path)
			if err != nil {
				return doctorChatRunDetail{}, fmt.Errorf("read transcript %s: %w", path, err)
			}
			view.Content = string(data)
		}
		detail.Transcripts = append(detail.Transcripts, view)
	}
	return detail, nil
}

func resolveDoctorChatTranscriptPath(runPath, transcript string) (string, error) {
	transcript = strings.TrimSpace(transcript)
	if transcript == "" {
		return "", fmt.Errorf("empty transcript path")
	}
	if filepath.IsAbs(transcript) || strings.HasPrefix(transcript, "/") || strings.HasPrefix(transcript, "\\") {
		return "", fmt.Errorf("transcript path must be relative: %s", transcript)
	}
	absRunPath, err := filepath.Abs(runPath)
	if err != nil {
		return "", err
	}
	candidate := filepath.Join(absRunPath, filepath.FromSlash(transcript))
	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absRunPath, absCandidate)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("transcript path escapes run directory: %s", transcript)
	}
	resolvedRun, err := filepath.EvalSymlinks(absRunPath)
	if err == nil {
		resolvedCandidate, cerr := filepath.EvalSymlinks(absCandidate)
		if cerr == nil {
			rrel, rerr := filepath.Rel(resolvedRun, resolvedCandidate)
			if rerr != nil || rrel == "." || rrel == ".." || strings.HasPrefix(rrel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("transcript path resolves outside run directory: %s", transcript)
			}
			return resolvedCandidate, nil
		}
		if !os.IsNotExist(cerr) {
			return "", cerr
		}
	}
	return absCandidate, nil
}

func resolveDoctorChatRunID(root, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == "latest" {
		inventory, err := listDoctorChatRuns(root, 1)
		if err != nil {
			return "", err
		}
		if len(inventory.Runs) == 0 {
			return "", fmt.Errorf("no chat check runs found: %s", inventory.Root)
		}
		return inventory.Runs[0].ID, nil
	}
	if id == "." || id == ".." || strings.Contains(filepath.ToSlash(id), "/") {
		return "", fmt.Errorf("invalid chat check run id: %s", id)
	}
	return id, nil
}

func printDoctorChatRunsInventoryWithHeading(w io.Writer, inventory doctorChatRunsInventory, heading string) {
	heading = strings.TrimSpace(heading)
	if heading == "" {
		heading = doctorChatDisplayLabels.RunsHeading
	}
	fmt.Fprintf(w, "%s: %d (%s)\n", heading, inventory.Count, inventory.Root)
	for _, run := range inventory.Runs {
		status := "pass"
		if strings.TrimSpace(run.Error) != "" {
			status = "invalid"
		} else if !run.Passed {
			status = "fail"
		}
		fmt.Fprintf(w, "  - %s: %s, scenarios=%d, passed=%d, failed=%d", run.ID, status, run.ScenarioCount, run.PassedScenarios, run.FailedScenarios)
		if run.GeneratedAt != "" {
			fmt.Fprintf(w, ", generated=%s", run.GeneratedAt)
		}
		if run.Project {
			fmt.Fprint(w, ", project=true")
		}
		if run.Report != "" {
			fmt.Fprintf(w, ", report=%s", run.Report)
		}
		if run.FirstTranscript != "" {
			fmt.Fprintf(w, ", transcript=%s", run.FirstTranscript)
		}
		if run.Error != "" {
			fmt.Fprintf(w, ", error=%s", run.Error)
		}
		fmt.Fprintln(w)
	}
}

func printDoctorChatRunDetailWithHeading(w io.Writer, detail doctorChatRunDetail, includeTranscript bool, heading string) {
	heading = strings.TrimSpace(heading)
	if heading == "" {
		heading = doctorChatDisplayLabels.RunHeading
	}
	run := detail.Run
	status := "pass"
	if strings.TrimSpace(run.Error) != "" {
		status = "invalid"
	} else if !run.Passed {
		status = "fail"
	}
	fmt.Fprintf(w, "%s: %s (%s)\n", heading, run.ID, status)
	fmt.Fprintf(w, "Path: %s\n", run.Path)
	if run.GeneratedAt != "" {
		fmt.Fprintf(w, "Generated: %s\n", run.GeneratedAt)
	}
	fmt.Fprintf(w, "Scenarios: %d (passed=%d failed=%d)\n", run.ScenarioCount, run.PassedScenarios, run.FailedScenarios)
	if run.Project {
		fmt.Fprintln(w, "Project: true")
	}
	if run.Report != "" {
		fmt.Fprintf(w, "Report: %s\n", run.Report)
	}
	if run.Summary != "" {
		fmt.Fprintf(w, "Summary: %s\n", run.Summary)
	}
	if len(detail.Manifest.Results) > 0 {
		fmt.Fprintln(w, "Results:")
		for _, result := range detail.Manifest.Results {
			status := "pass"
			if !result.Passed {
				status = "fail"
			}
			fmt.Fprintf(w, "  - %s: %s, turns=%d, duration=%dms", result.Name, status, result.Turns, result.DurationMillis)
			if result.Error != "" {
				fmt.Fprintf(w, ", error=%s", result.Error)
			}
			if result.Path != "" {
				fmt.Fprintf(w, ", result=%s", filepath.Join(run.Path, filepath.FromSlash(result.Path)))
			}
			if result.Transcript != "" {
				fmt.Fprintf(w, ", transcript=%s", filepath.Join(run.Path, filepath.FromSlash(result.Transcript)))
			}
			fmt.Fprintln(w)
		}
	}
	if includeTranscript && len(detail.Transcripts) > 0 {
		for _, transcript := range detail.Transcripts {
			fmt.Fprintf(w, "\n--- Transcript: %s (%s) ---\n", transcript.Name, transcript.Path)
			fmt.Fprint(w, transcript.Content)
			if !strings.HasSuffix(transcript.Content, "\n") {
				fmt.Fprintln(w)
			}
		}
	}
}

func resolveDoctorChatScenario(modelID string, timeout time.Duration, scenarioPath string, modelSet bool, timeoutSet bool) (chatcheck.Scenario, error) {
	scenarios, err := resolveDoctorChatScenarios(modelID, timeout, scenarioPath, modelSet, timeoutSet)
	if err != nil {
		return chatcheck.Scenario{}, err
	}
	if len(scenarios) != 1 {
		return chatcheck.Scenario{}, fmt.Errorf("expected one chat check scenario, got %d", len(scenarios))
	}
	return scenarios[0], nil
}

func resolveDoctorChatScenarios(modelID string, timeout time.Duration, scenarioPath string, modelSet bool, timeoutSet bool) ([]chatcheck.Scenario, error) {
	scenario := chatcheck.DefaultScenario(modelID)
	scenario.Timeout = timeout
	if strings.TrimSpace(scenarioPath) == "" {
		return []chatcheck.Scenario{chatcheck.NormalizeScenario(scenario)}, nil
	}

	loaded, err := chatcheck.LoadScenarios(scenarioPath)
	if err != nil {
		return nil, err
	}
	for i := range loaded {
		if modelSet || strings.TrimSpace(loaded[i].Model) == "" {
			loaded[i].Model = modelID
		}
		if timeoutSet || loaded[i].Timeout <= 0 {
			loaded[i].Timeout = timeout
		}
		loaded[i] = chatcheck.NormalizeScenario(loaded[i])
	}
	return loaded, nil
}

type doctorChatScenarioInventory struct {
	ScenarioCount int                         `json:"scenario_count"`
	Scenarios     []doctorChatScenarioSummary `json:"scenarios"`
}

type doctorChatScenarioSummary struct {
	Description     string   `json:"description,omitempty"`
	Name            string   `json:"name"`
	Tags            []string `json:"tags,omitempty"`
	Model           string   `json:"model"`
	SessionID       string   `json:"session_id"`
	Turns           int      `json:"turns"`
	TimeoutMillis   int64    `json:"timeout_ms"`
	MaxTokens       int      `json:"max_tokens"`
	SystemPrompt    bool     `json:"system_prompt"`
	ExpectedMatches int      `json:"expected_matches"`
	ForbiddenChecks int      `json:"forbidden_checks"`
	RegexChecks     int      `json:"regex_checks"`
	MinCharChecks   int      `json:"min_char_checks"`
	MaxCharChecks   int      `json:"max_char_checks"`
	MaxToolChecks   int      `json:"max_tool_call_checks"`
}

func buildDoctorChatScenarioInventory(scenarios []chatcheck.Scenario) doctorChatScenarioInventory {
	inventory := doctorChatScenarioInventory{
		ScenarioCount: len(scenarios),
		Scenarios:     make([]doctorChatScenarioSummary, 0, len(scenarios)),
	}
	for _, scenario := range scenarios {
		summary := doctorChatScenarioSummary{
			Description:   scenario.Description,
			Name:          scenario.Name,
			Tags:          append([]string(nil), scenario.Tags...),
			Model:         scenario.Model,
			SessionID:     scenario.SessionID,
			Turns:         len(scenario.Turns),
			TimeoutMillis: scenario.Timeout.Milliseconds(),
			MaxTokens:     scenario.MaxTokens,
			SystemPrompt:  strings.TrimSpace(scenario.SystemPrompt) != "",
		}
		for _, turn := range scenario.Turns {
			summary.ExpectedMatches += countNonEmptyStrings(turn.WantContains)
			summary.ForbiddenChecks += countNonEmptyStrings(turn.WantNotContains)
			summary.RegexChecks += countNonEmptyStrings(turn.WantRegex)
			if turn.MinChars > 0 {
				summary.MinCharChecks++
			}
			if turn.MaxChars > 0 {
				summary.MaxCharChecks++
			}
			if turn.MaxToolCalls != nil {
				summary.MaxToolChecks++
			}
		}
		inventory.Scenarios = append(inventory.Scenarios, summary)
	}
	return inventory
}

func buildDoctorChatArtifactContext(workDir, scenarioPath, artifactRoot string, project bool, selector chatcheck.ScenarioSelector, scenarios []chatcheck.Scenario) doctorChatArtifactContext {
	inventory := buildDoctorChatScenarioInventory(scenarios)
	return doctorChatArtifactContext{
		WorkDir:      strings.TrimSpace(workDir),
		ScenarioPath: strings.TrimSpace(scenarioPath),
		Project:      project,
		ArtifactRoot: strings.TrimSpace(artifactRoot),
		Selector: doctorChatArtifactSelector{
			IDs:          append([]string(nil), selector.IDs...),
			Tags:         append([]string(nil), selector.Tags...),
			NameContains: append([]string(nil), selector.NameContains...),
		},
		ScenarioCount: inventory.ScenarioCount,
		Scenarios:     inventory.Scenarios,
		Git:           resolveDoctorChatArtifactGitContext(),
	}
}

func resolveDoctorChatArtifactGitContext() *doctorChatArtifactGitContext {
	sha, _ := gitOutput("rev-parse", "HEAD")
	branch, _ := gitOutput("rev-parse", "--abbrev-ref", "HEAD")
	branch = strings.TrimSpace(branch)
	if branch == "HEAD" {
		branch = ""
	}
	sha = strings.TrimSpace(sha)
	if branch == "" && sha == "" {
		return nil
	}
	return &doctorChatArtifactGitContext{Branch: branch, SHA: sha}
}

type stringListFlag []string

func (f *stringListFlag) String() string {
	if f == nil {
		return ""
	}
	return strings.Join(*f, ",")
}

func (f *stringListFlag) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		*f = append(*f, part)
	}
	return nil
}

func (f *stringListFlag) Values() []string {
	if f == nil {
		return nil
	}
	return append([]string(nil), *f...)
}

func countNonEmptyStrings(values []string) int {
	count := 0
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			count++
		}
	}
	return count
}

func formatScenarioSelector(selector chatcheck.ScenarioSelector) string {
	parts := make([]string, 0, 3)
	if len(selector.IDs) > 0 {
		parts = append(parts, "id="+strings.Join(selector.IDs, ","))
	}
	if len(selector.Tags) > 0 {
		parts = append(parts, "tag="+strings.Join(selector.Tags, ","))
	}
	if len(selector.NameContains) > 0 {
		parts = append(parts, "name="+strings.Join(selector.NameContains, ","))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, " ")
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	if fs == nil {
		return false
	}
	wasSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			wasSet = true
		}
	})
	return wasSet
}

func runDoctorChatCheck(ctx context.Context, runner chatcheck.Runner, scenarios []chatcheck.Scenario) (any, error) {
	if len(scenarios) == 1 {
		return runner.Run(ctx, scenarios[0])
	}
	return runner.RunSuite(ctx, "chat-check-suite", scenarios)
}

func shouldWriteChatCheckArtifacts(report any, explicit bool, onFailure bool) bool {
	if report == nil {
		return false
	}
	if explicit {
		return true
	}
	return onFailure && chatCheckReportFailed(report)
}

func chatCheckReportFailed(report any) bool {
	switch result := report.(type) {
	case *chatcheck.Result:
		return result != nil && !result.Passed
	case *chatcheck.SuiteResult:
		return result != nil && !result.Passed
	default:
		return false
	}
}

func printChatCheckStart(w io.Writer, scenarios []chatcheck.Scenario, display doctorChatDisplay) {
	display = normalizeDoctorChatDisplay(display)
	if len(scenarios) == 1 {
		scenario := scenarios[0]
		fmt.Fprintf(w, display.StartSingle, scenario.Model, len(scenario.Turns))
		return
	}
	fmt.Fprintf(w, display.StartSuite, len(scenarios))
}

func printDoctorChatScenarioInventoryWithHeading(w io.Writer, inventory doctorChatScenarioInventory, heading string) {
	heading = strings.TrimSpace(heading)
	if heading == "" {
		heading = doctorChatDisplayLabels.ScenarioHeading
	}
	fmt.Fprintf(w, "%s: %d\n", heading, inventory.ScenarioCount)
	for _, scenario := range inventory.Scenarios {
		fmt.Fprintf(w, "  - %s: %d turns, model=%s, timeout=%dms, max_tokens=%d", scenario.Name, scenario.Turns, scenario.Model, scenario.TimeoutMillis, scenario.MaxTokens)
		if len(scenario.Tags) > 0 {
			fmt.Fprintf(w, ", tags=%s", strings.Join(scenario.Tags, ","))
		}
		if scenario.ExpectedMatches > 0 {
			fmt.Fprintf(w, ", contains=%d", scenario.ExpectedMatches)
		}
		if scenario.ForbiddenChecks > 0 {
			fmt.Fprintf(w, ", not_contains=%d", scenario.ForbiddenChecks)
		}
		if scenario.RegexChecks > 0 {
			fmt.Fprintf(w, ", regex=%d", scenario.RegexChecks)
		}
		if scenario.MinCharChecks > 0 {
			fmt.Fprintf(w, ", min_chars=%d", scenario.MinCharChecks)
		}
		if scenario.MaxCharChecks > 0 {
			fmt.Fprintf(w, ", max_chars=%d", scenario.MaxCharChecks)
		}
		if scenario.MaxToolChecks > 0 {
			fmt.Fprintf(w, ", max_tool_calls=%d", scenario.MaxToolChecks)
		}
		if scenario.SystemPrompt {
			fmt.Fprint(w, ", system_prompt=true")
		}
		if scenario.SessionID != "" {
			fmt.Fprintf(w, ", session_id=%s", scenario.SessionID)
		}
		if scenario.Description != "" {
			fmt.Fprintf(w, ", description=%q", scenario.Description)
		}
		fmt.Fprintln(w)
	}
}

func printChatCheckReport(w io.Writer, report any) {
	switch result := report.(type) {
	case *chatcheck.Result:
		printChatCheckResult(w, result)
	case *chatcheck.SuiteResult:
		printChatCheckSuiteResult(w, result)
	}
}

func printChatCheckResult(w io.Writer, result *chatcheck.Result) {
	if result == nil {
		return
	}
	for _, turn := range result.Turns {
		status := "ok"
		if strings.TrimSpace(turn.Err) != "" {
			status = "fail"
		}
		fmt.Fprintf(w, "  [%s] turn %d: %s, %d chars", status, turn.Index, turn.Latency.Round(time.Millisecond), turn.CharLength)
		if turn.Model != "" {
			fmt.Fprintf(w, ", model=%s", turn.Model)
		}
		if turn.Finish != "" {
			fmt.Fprintf(w, ", finish=%s", turn.Finish)
		}
		if turn.ToolCalls > 0 {
			fmt.Fprintf(w, ", tool_calls=%d", turn.ToolCalls)
		}
		if turn.Reasoning {
			fmt.Fprint(w, ", reasoning=true")
		}
		if turn.Err != "" {
			fmt.Fprintf(w, ", error=%s", turn.Err)
		}
		fmt.Fprintln(w)
	}
}

func printChatCheckSuiteResult(w io.Writer, result *chatcheck.SuiteResult) {
	if result == nil {
		return
	}
	for i := range result.Results {
		scenario := &result.Results[i]
		status := "ok"
		if !scenario.Passed {
			status = "fail"
		}
		fmt.Fprintf(w, "  [%s] scenario %q: %d turns, %d ms", status, scenario.Name, len(scenario.Turns), scenario.DurationMillis)
		if scenario.Model != "" {
			fmt.Fprintf(w, ", model=%s", scenario.Model)
		}
		if scenario.Error != "" {
			fmt.Fprintf(w, ", error=%s", scenario.Error)
		}
		fmt.Fprintln(w)
		printChatCheckResult(w, scenario)
	}
	fmt.Fprintf(w, "  suite: %d passed, %d failed\n", result.PassedScenarios, result.FailedScenarios)
}

func printChatCheckJSON(w io.Writer, report any) error {
	if report == nil {
		return nil
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

func writeChatCheckReport(path string, report any) error {
	path = strings.TrimSpace(path)
	if path == "" || report == nil {
		return nil
	}
	if err := ensureParentDir(path, "chat check report"); err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal chat check report: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write chat check report: %w", err)
	}
	return nil
}

func writeChatCheckJUnitReport(path string, report any) error {
	path = strings.TrimSpace(path)
	if path == "" || report == nil {
		return nil
	}
	if err := ensureParentDir(path, "chat check JUnit report"); err != nil {
		return err
	}
	suite, err := chatCheckJUnitSuite(report)
	if err != nil {
		return err
	}
	data, err := xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal chat check JUnit report: %w", err)
	}
	data = append([]byte(xml.Header), data...)
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write chat check JUnit report: %w", err)
	}
	return nil
}

func writeChatCheckArtifacts(root string, report any, now time.Time, artifactContext doctorChatArtifactContext) (string, error) {
	if report == nil {
		return "", nil
	}
	root = strings.TrimSpace(root)
	if root == "" {
		root = defaultChatCheckArtifactRoot
	}
	if now.IsZero() {
		now = time.Now()
	}
	runDir := filepath.Join(root, now.UTC().Format("20060102T150405.000000000Z"))
	if err := os.MkdirAll(filepath.Join(runDir, "results"), 0o755); err != nil {
		return "", fmt.Errorf("create chat check artifact directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(runDir, "transcripts"), 0o755); err != nil {
		return "", fmt.Errorf("create chat check transcript directory: %w", err)
	}
	if err := writeChatCheckReport(filepath.Join(runDir, "report.json"), report); err != nil {
		return "", err
	}

	results, err := chatCheckReportResults(report)
	if err != nil {
		return "", err
	}
	manifest := doctorChatArtifactsManifest{
		GeneratedAt: now.UTC(),
		Context:     artifactContext,
		Report:      "report.json",
		Results:     make([]doctorChatArtifactEntry, 0, len(results)),
		Artifacts: doctorChatArtifactLocation{
			Report:         "report.json",
			Summary:        "summary.json",
			ResultsDir:     "results",
			TranscriptsDir: "transcripts",
		},
	}
	if strings.TrimSpace(manifest.Context.ArtifactRoot) == "" {
		manifest.Context.ArtifactRoot = root
	}
	seenResultPaths := map[string]int{}
	seenTranscriptPaths := map[string]int{}
	for _, result := range results {
		relPath := filepath.Join("results", chatCheckResultArtifactPath(result.Name))
		relPath = uniqueChatCheckArtifactPath(relPath, seenResultPaths)
		if err := writeChatCheckReport(filepath.Join(runDir, relPath), result); err != nil {
			return "", err
		}
		transcriptPath := filepath.Join("transcripts", chatCheckTranscriptArtifactPath(result.Name))
		transcriptPath = uniqueChatCheckArtifactPath(transcriptPath, seenTranscriptPaths)
		if err := writeChatCheckTranscript(filepath.Join(runDir, transcriptPath), result); err != nil {
			return "", err
		}
		manifest.Results = append(manifest.Results, doctorChatArtifactEntry{
			Name:           result.Name,
			Path:           filepath.ToSlash(relPath),
			Transcript:     filepath.ToSlash(transcriptPath),
			Passed:         result.Passed,
			Error:          result.Error,
			Turns:          len(result.Turns),
			DurationMillis: result.DurationMillis,
		})
	}
	if err := writeChatCheckReport(filepath.Join(runDir, "summary.json"), manifest); err != nil {
		return "", err
	}
	return runDir, nil
}

func writeChatCheckTranscript(path string, result chatcheck.Result) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	if err := ensureParentDir(path, "chat check transcript"); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(chatCheckTranscriptMarkdown(result)), 0o644); err != nil {
		return fmt.Errorf("write chat check transcript: %w", err)
	}
	return nil
}

func chatCheckTranscriptMarkdown(result chatcheck.Result) string {
	var b strings.Builder
	name := strings.TrimSpace(result.Name)
	if name == "" {
		name = "chat-check"
	}
	fmt.Fprintf(&b, "# Chat Check Transcript: %s\n\n", name)
	fmt.Fprintf(&b, "- Passed: %t\n", result.Passed)
	if result.Model != "" {
		fmt.Fprintf(&b, "- Model: %s\n", result.Model)
	}
	if result.SessionID != "" {
		fmt.Fprintf(&b, "- Session: %s\n", result.SessionID)
	}
	if result.DurationMillis > 0 {
		fmt.Fprintf(&b, "- Duration: %d ms\n", result.DurationMillis)
	}
	if result.Usage.TotalTokens > 0 {
		fmt.Fprintf(&b, "- Tokens: prompt=%d completion=%d total=%d\n", result.Usage.PromptTokens, result.Usage.CompletionTokens, result.Usage.TotalTokens)
	}
	if strings.TrimSpace(result.Error) != "" {
		fmt.Fprintf(&b, "- Error: %s\n", strings.TrimSpace(result.Error))
	}
	b.WriteString("\n")
	for _, turn := range result.Turns {
		fmt.Fprintf(&b, "## Turn %d\n\n", turn.Index)
		if turn.Model != "" {
			fmt.Fprintf(&b, "- Model: %s\n", turn.Model)
		}
		if turn.LatencyMillis > 0 {
			fmt.Fprintf(&b, "- Latency: %d ms\n", turn.LatencyMillis)
		}
		if turn.Finish != "" {
			fmt.Fprintf(&b, "- Finish: %s\n", turn.Finish)
		}
		fmt.Fprintf(&b, "- Tool calls: %d\n", turn.ToolCalls)
		if turn.Reasoning {
			b.WriteString("- Reasoning: true\n")
		}
		if strings.TrimSpace(turn.Err) != "" {
			fmt.Fprintf(&b, "- Error: %s\n", strings.TrimSpace(turn.Err))
		}
		b.WriteString("\n### User\n\n")
		writeTranscriptBlock(&b, turn.User)
		b.WriteString("\n### Assistant\n\n")
		writeTranscriptBlock(&b, turn.Text)
		if len(turn.Checks) > 0 {
			b.WriteString("\n### Checks\n\n")
			for _, check := range turn.Checks {
				marker := " "
				if check.Passed {
					marker = "x"
				}
				fmt.Fprintf(&b, "- [%s] %s", marker, transcriptLabel(check.Name, "check"))
				if strings.TrimSpace(check.Message) != "" {
					fmt.Fprintf(&b, ": %s", strings.TrimSpace(check.Message))
				}
				b.WriteString("\n")
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

func writeTranscriptBlock(b *strings.Builder, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		text = "(empty)"
	}
	b.WriteString("```text\n")
	b.WriteString(text)
	if !strings.HasSuffix(text, "\n") {
		b.WriteString("\n")
	}
	b.WriteString("```\n")
}

func transcriptLabel(value string, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	return value
}

func chatCheckReportResults(report any) ([]chatcheck.Result, error) {
	switch result := report.(type) {
	case *chatcheck.Result:
		if result == nil {
			return nil, fmt.Errorf("chat check result is nil")
		}
		return []chatcheck.Result{*result}, nil
	case *chatcheck.SuiteResult:
		if result == nil {
			return nil, fmt.Errorf("chat check suite result is nil")
		}
		return append([]chatcheck.Result(nil), result.Results...), nil
	default:
		return nil, fmt.Errorf("unsupported chat check report type %T", report)
	}
}

func chatCheckResultArtifactPath(name string) string {
	return chatCheckNamedArtifactPath(name, ".json")
}

func chatCheckTranscriptArtifactPath(name string) string {
	return chatCheckNamedArtifactPath(name, ".md")
}

func chatCheckNamedArtifactPath(name string, ext string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "chat-check"
	}
	parts := strings.Split(filepath.ToSlash(name), "/")
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		if segment := safeArtifactPathSegment(part); segment != "" {
			clean = append(clean, segment)
		}
	}
	if len(clean) == 0 {
		clean = append(clean, "chat-check")
	}
	if strings.TrimSpace(ext) == "" {
		ext = ".json"
	}
	clean[len(clean)-1] += ext
	return filepath.Join(clean...)
}

func uniqueChatCheckArtifactPath(path string, seen map[string]int) string {
	if seen == nil {
		return path
	}
	count := seen[path]
	if count == 0 {
		seen[path] = 1
		return path
	}
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(path, ext)
	for {
		count++
		candidate := fmt.Sprintf("%s-%d%s", base, count, ext)
		if seen[candidate] == 0 {
			seen[path] = count
			seen[candidate] = 1
			return candidate
		}
	}
}

func safeArtifactPathSegment(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "." || value == ".." {
		return ""
	}
	var b strings.Builder
	lastDash := false
	for _, r := range value {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.'
		if ok {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	segment := strings.Trim(b.String(), ".-")
	if segment == "" || segment == "." || segment == ".." {
		return ""
	}
	return segment
}

func chatCheckJUnitSuite(report any) (junitTestSuite, error) {
	switch result := report.(type) {
	case *chatcheck.Result:
		if result == nil {
			return junitTestSuite{}, fmt.Errorf("chat check result is nil")
		}
		return junitSuiteFromResults("buckley.doctor.chat", []chatcheck.Result{*result}), nil
	case *chatcheck.SuiteResult:
		if result == nil {
			return junitTestSuite{}, fmt.Errorf("chat check suite result is nil")
		}
		return junitSuiteFromResults(result.Name, result.Results), nil
	default:
		return junitTestSuite{}, fmt.Errorf("unsupported chat check report type %T", report)
	}
}

func junitSuiteFromResults(name string, results []chatcheck.Result) junitTestSuite {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "buckley.doctor.chat"
	}
	suite := junitTestSuite{
		Name:      name,
		Tests:     len(results),
		TestCases: make([]junitTestCase, 0, len(results)),
	}
	var totalMillis int64
	for _, result := range results {
		totalMillis += result.DurationMillis
		testCase := junitTestCase{
			ClassName: "buckley.doctor.chat",
			Name:      result.Name,
			Time:      secondsString(result.DurationMillis),
			SystemOut: chatCheckJUnitSystemOut(result),
		}
		if !result.Passed {
			suite.Failures++
			message := strings.TrimSpace(result.Error)
			if message == "" {
				message = "chat check failed"
			}
			testCase.Failure = &junitFailure{
				Message: message,
				Text:    chatCheckJUnitFailureText(result),
			}
		}
		suite.TestCases = append(suite.TestCases, testCase)
	}
	suite.Time = secondsString(totalMillis)
	return suite
}

func chatCheckJUnitSystemOut(result chatcheck.Result) string {
	lines := make([]string, 0, len(result.Turns)+1)
	lines = append(lines, fmt.Sprintf("model=%s session_id=%s passed=%v", result.Model, result.SessionID, result.Passed))
	for _, turn := range result.Turns {
		status := "passed"
		if !turn.Passed || strings.TrimSpace(turn.Err) != "" {
			status = "failed"
		}
		lines = append(lines, fmt.Sprintf("turn=%d status=%s chars=%d latency_ms=%d finish=%s tool_calls=%d reasoning=%v", turn.Index, status, turn.CharLength, turn.LatencyMillis, turn.Finish, turn.ToolCalls, turn.Reasoning))
	}
	return strings.Join(lines, "\n")
}

func chatCheckJUnitFailureText(result chatcheck.Result) string {
	lines := make([]string, 0, len(result.Turns)+1)
	if strings.TrimSpace(result.Error) != "" {
		lines = append(lines, result.Error)
	}
	for _, turn := range result.Turns {
		if strings.TrimSpace(turn.Err) != "" {
			lines = append(lines, fmt.Sprintf("turn %d: %s", turn.Index, turn.Err))
		}
		for _, check := range turn.Checks {
			if !check.Passed {
				lines = append(lines, fmt.Sprintf("turn %d %s: %s", turn.Index, check.Name, check.Message))
			}
		}
	}
	return strings.Join(lines, "\n")
}

func secondsString(millis int64) string {
	if millis < 0 {
		millis = 0
	}
	return fmt.Sprintf("%.3f", float64(millis)/1000)
}

func ensureParentDir(path string, label string) error {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create %s directory: %w", label, err)
		}
	}
	return nil
}
