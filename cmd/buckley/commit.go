package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"m31labs.dev/buckley/internal/commandoutput"
	"m31labs.dev/buckley/pkg/commitmsg"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/oneshot"
	"m31labs.dev/buckley/pkg/oneshot/commands"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/terminal"
	"m31labs.dev/buckley/pkg/transparency"
)

// scopedCommitDefinition wraps CommitDefinition and restricts diff/file
// context sources to the provided pathspecs.
type scopedCommitDefinition struct {
	commands.CommitDefinition
	paths []string
}

func (s scopedCommitDefinition) ContextSources() []oneshot.ContextSource {
	// NUL-separated pathspec list, understood by gatherGitDiff / gatherGitFiles.
	pathsParam := strings.Join(s.paths, "\x00")
	return []oneshot.ContextSource{
		{Type: "git_diff", Params: map[string]string{"staged": "true", "paths": pathsParam, "literal_paths": "true"}},
		{Type: "git_files", Params: map[string]string{"staged": "true", "paths": pathsParam, "literal_paths": "true"}},
		{Type: "agents_md"},
	}
}

// termOut is the terminal writer for styled output.
var termOut = terminal.New()

// commitRunResult adapts the new framework's RunResult for use by the CLI.
type commitRunResult struct {
	Commit       *commands.CommitResult
	Trace        *transparency.Trace
	ContextAudit *transparency.ContextAudit
	Error        error
	// Repairs says what code changed in the message after the model wrote it.
	Repairs []string
}

type commitRunner interface {
	Run(ctx context.Context) (*commitRunResult, error)
}

type commitCommandOptions struct {
	split          bool
	splitPlan      string
	splitApply     bool
	approvedDigest string
	dryRun         bool
	yes            bool
	push           bool
	verbose        bool
	trace          bool
	showCost       bool
	compactOutput  bool
	contextTrailer bool
	useGraft       bool
	model          string
	effort         string
	backend        string
	timeout        time.Duration
	paths          []string
	exclusive      bool
	filesToStage   []string
	squashBase     string
	force          bool
	forceWithLease bool
	dir            string
	// breaking is the BREAKING CHANGE trailer policy: breakingAuto, breakingKeep
	// or breakingNever.
	breaking string
	// allowMixed says that generated and source files are staged together on
	// purpose, so the warning about that is not printed.
	allowMixed bool
}

// Values of --breaking.
const (
	// breakingAuto keeps the trailer the model asks for, unless no changed
	// file can be part of what outside users depend on.
	breakingAuto = "auto"
	// breakingKeep keeps the trailer whenever the model asks for it.
	breakingKeep = "keep"
	// breakingNever leaves the trailer out.
	breakingNever = "never"
)

type commitCommandRuntime struct {
	backend   string
	modelID   string
	ledger    *transparency.CostLedger
	runner    commitRunner
	framework *oneshot.Framework
}

// frameworkCommitRunner adapts oneshot.Framework to the commitRunner interface.
type frameworkCommitRunner struct {
	framework *oneshot.Framework
	def       oneshot.Definition
}

func (r *frameworkCommitRunner) Run(ctx context.Context) (*commitRunResult, error) {
	def := r.def
	if def == nil {
		def = commands.CommitDefinition{}
	}
	fwResult, err := r.framework.Run(ctx, def, oneshot.RunOpts{})
	if err != nil {
		return &commitRunResult{Error: err}, nil
	}
	result := &commitRunResult{
		Trace:        fwResult.Trace,
		ContextAudit: fwResult.ContextAudit,
		Repairs:      fwResult.Repairs,
	}
	if fwResult.Value != nil {
		if cr, ok := fwResult.Value.(*commands.CommitResult); ok {
			result.Commit = cr
		} else {
			result.Error = fmt.Errorf("unexpected result type: %T", fwResult.Value)
		}
	}
	return result, nil
}

func parseCommitCommandOptions(args []string) (commitCommandOptions, error) {
	fs := flag.NewFlagSet("commit", flag.ContinueOnError)
	split := fs.Bool("split", false, "preview ordered groups of staged paths as JSON")
	splitPlan := fs.String("split-plan", "", "read an edited split JSON plan for the current index")
	splitApply := fs.Bool("split-apply", false, "commit a reviewed --split-plan with --yes, pushing only after every group succeeds")
	dryRun := fs.Bool("dry-run", false, "print the generated commit message without committing")
	yes := fs.Bool("yes", false, "skip confirmation prompts and run git commit")
	pushFlag := fs.Bool("push", true, "push current branch after committing")
	verbose := fs.Bool("verbose", false, "stream model reasoning as it happens")
	minimalOutput := fs.Bool("minimal-output", false, "minimize output (prints commit message and critical errors only)")
	minAlias := fs.Bool("min", false, "alias for --minimal-output")
	graftMode := fs.Bool("graft", false, "use graft commit/push instead of git")
	trace := fs.Bool("trace", false, "show context audit and reasoning trace after completion")
	showCost := fs.Bool("cost", true, "show token/cost breakdown")
	contextTrailer := fs.Bool("context-trailer", true, "append an opaque change digest and aggregate stats trailer")
	modelFlag := fs.String("model", "", "model to use (default: BUCKLEY_MODEL_COMMIT or models.utility.commit for API backend)")
	effortFlag := fs.String("effort", "", "reasoning effort: low, medium, high, xhigh, or max (default: BUCKLEY_EFFORT_COMMIT, BUCKLEY_ONESHOT_EFFORT, or config)")
	backendFlag := fs.String("backend", "", "backend to use: api, codex, claude, or antigravity (agy) (default: BUCKLEY_COMMIT_BACKEND, BUCKLEY_ONESHOT_BACKEND, or api)")
	timeout := fs.Duration("timeout", 0, "time limit for generating the text, retries included (default: BUCKLEY_TIMEOUT_COMMIT, BUCKLEY_ONESHOT_TIMEOUT, or 5m)")
	var pathsFlag []string
	fs.Func("paths", "scope commit to these literal file or directory paths (repeatable); preserves filename whitespace and leaves other staged files staged", func(value string) error {
		if value == "" {
			return fmt.Errorf("commit path cannot be empty")
		}
		pathsFlag = append(pathsFlag, value)
		return nil
	})
	exclusive := fs.Bool("exclusive", false, "with --paths: error if any staged file falls outside the given paths")
	squashFlag := fs.String("squash", "", "squash all commits since the merge-base with this ref into one commit")
	force := fs.Bool("force", false, "with --squash: allow squashing a protected branch (main/master)")
	forceWithLease := fs.Bool("force-with-lease", false, "with --squash: push the rewritten branch (git push --force-with-lease)")
	allowMixed := fs.Bool("allow-mixed", false, "do not warn when the commit holds generated files next to source files: they belong together")
	breaking := fs.String("breaking", breakingAuto, "BREAKING CHANGE trailer: auto drops it only when every changed file is a test, a fixture or documentation; keep trusts the model; never leaves it out")
	var dir string
	const dirUsage = "run as if started in this directory, like git -C (uppercase; lowercase -c selects the config file). " +
		"The commit takes everything staged in that repository, so a repository another process is staging into gets that work committed: " +
		"pair -C with --paths (and --exclusive) there. Positional files and --paths resolve inside that directory; " +
		"relative --config and --agent paths resolve against the directory you launched in"
	fs.StringVar(&dir, "C", "", dirUsage)
	fs.StringVar(&dir, "dir", "", "same as -C")

	if err := fs.Parse(args); err != nil {
		return commitCommandOptions{}, err
	}
	if dropped, before, found := unreadFlag(fs, args); found {
		return commitCommandOptions{}, fmt.Errorf("flag %q comes after the file %q, so it was not read as a flag: put every flag before the files, or put \"--\" before a file name that starts with \"-\"", dropped, before)
	}
	effort, err := resolveOneshotEffort("commit", *effortFlag)
	if err != nil {
		return commitCommandOptions{}, err
	}
	generationTimeout, err := resolveOneshotTimeout("commit", *timeout)
	if err != nil {
		return commitCommandOptions{}, err
	}
	switch *breaking {
	case breakingAuto, breakingKeep, breakingNever:
	default:
		return commitCommandOptions{}, fmt.Errorf("unsupported --breaking %q (use auto, keep, or never)", *breaking)
	}
	backend, err := resolveOneshotBackend("commit", *backendFlag)
	if err != nil {
		return commitCommandOptions{}, err
	}

	opts := commitCommandOptions{
		split: *split, splitPlan: *splitPlan, splitApply: *splitApply,
		dryRun:         *dryRun,
		yes:            *yes,
		push:           *pushFlag,
		verbose:        *verbose,
		trace:          *trace,
		showCost:       *showCost,
		compactOutput:  *minimalOutput || *minAlias || oneshotMinimalOutputEnabled(),
		contextTrailer: *contextTrailer,
		useGraft:       *graftMode || os.Getenv("BUCKLEY_USE_GRAFT") == "1",
		model:          *modelFlag,
		effort:         effort,
		backend:        backend,
		timeout:        generationTimeout,
		paths:          append([]string(nil), pathsFlag...),
		exclusive:      *exclusive,
		filesToStage:   fs.Args(),
		squashBase:     strings.TrimSpace(*squashFlag),
		force:          *force,
		forceWithLease: *forceWithLease,
		dir:            dir,
		breaking:       *breaking,
		allowMixed:     *allowMixed,
	}
	return opts, nil
}

// runCommitCommand generates a structured commit via tool-use.
func runCommitCommand(args []string) error {
	opts, err := parseCommitCommandOptions(args)
	if err != nil {
		return err
	}
	defer muteProjectTrustNotice()()
	if opts.dir != "" {
		if _, err := enterWorkDir(opts.dir, nil); err != nil {
			return err
		}
	}

	if opts.split || opts.splitPlan != "" || opts.splitApply {
		return runSplitCommit(opts)
	}
	if opts.squashBase != "" {
		return runSquashCommand(opts)
	}

	state, err := detectRepoOpState()
	if err != nil {
		return err
	}
	switch state.Kind {
	case opMerge:
		return runCompleteMerge(opts, state)
	case opCherryPick:
		return runCompleteCherryPick(opts, state)
	case opRevert:
		return runCompleteRevert(opts, state)
	case opRebase:
		return errRebaseInProgress
	}

	return commitStagedGroup(opts, state)
}

func commitStagedGroup(opts commitCommandOptions, state repoOpState) error {
	if err := prepareCommitIndex(opts); err != nil {
		return err
	}

	metadata, err := collectStagedChangeMetadata(opts.paths)
	if err != nil {
		printStagedIndexOnError()
		return fmt.Errorf("capture staged change identity: %w", err)
	}

	if opts.approvedDigest != "" && opts.approvedDigest != metadata.Digest {
		return fmt.Errorf("staged group changed since approval")
	}
	def := commitDefinition(opts.paths)
	if state.Kind == opMergeSquash {
		def = squashMsgCommitDefinition{CommitDefinition: commands.CommitDefinition{}, squashMsg: readGitDirFile(state.GitDir, "SQUASH_MSG")}
	}

	fixed := generatedCommitRuntime(opts, state)
	var runtime *commitCommandRuntime
	if fixed != nil {
		runtime = fixed
	} else {
		var cleanup func()
		runtime, cleanup, err = newCommitCommandRuntime(opts, def)
		defer cleanup()
		if err != nil {
			return err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), opts.timeout)
	defer cancel()

	if !quietMode && fixed == nil {
		termOut.Dim("Using %s", describeOneshotBackend(runtime.backend, runtime.modelID))
	}

	result, err := runCommitGeneration(ctx, runtime.runner, opts)
	if err != nil {
		printStagedIndexOnError()
		var leak *commitmsg.LeakError
		if errors.As(err, &leak) {
			return fmt.Errorf("commit blocked: no message passed the safety check, so nothing was committed or pushed: %w", err)
		}
		return err
	}

	message, err := renderCommitGenerationResult(opts, result, runtime.ledger, metadataForOutput(metadata, opts.contextTrailer))
	if err != nil {
		printStagedIndexOnError()
		return err
	}

	if opts.dryRun {
		return nil
	}

	message, err = confirmCommitMessage(opts, message, runtime.runner, ctx, runtime.ledger, metadataForOutput(metadata, opts.contextTrailer))
	if err != nil {
		return err
	}

	if err := createCommitWithMetadata(message, opts.compactOutput, opts.useGraft, opts.paths, metadata, opts.contextTrailer); err != nil {
		printStagedIndexOnError()
		return err
	}

	if opts.push {
		if err := pushChanges(opts.compactOutput, opts.useGraft); err != nil {
			return err
		}
	}

	return nil
}

// fixedCommitRunner returns a message built without a model.
type fixedCommitRunner struct{ commit *commands.CommitResult }

func (r fixedCommitRunner) Run(context.Context) (*commitRunResult, error) {
	return &commitRunResult{Commit: r.commit}, nil
}

// loadCommitGeneratedConfig loads the configuration that supplies
// buckbot.generated_globs. Tests replace it.
var loadCommitGeneratedConfig = loadConfiguredConfig

// generatedCommitRuntime inspects the staged diff. When it holds generated files
// only, it returns a runtime that writes the fixed regenerate message without
// calling a model. When it mixes generated and source files, it warns. It
// returns nil in every other case, including when the diff cannot be read.
func generatedCommitRuntime(opts commitCommandOptions, state repoOpState) *commitCommandRuntime {
	if state.Kind != opNone {
		return nil
	}
	// Staged attributes are read per diff; the configured globs apply here
	// exactly as they do in reviews.
	if cfg, err := loadCommitGeneratedConfig(); err == nil {
		installReviewGeneratedResolver(cfg, false)
	}
	stats, err := oneshot.StagedDiffStats(opts.paths)
	if err != nil {
		return nil
	}
	sourceCount := len(stats.SourcePaths)
	stats = withoutTestDataGenerated(stats)
	if build := stats.GeneratedPaths; len(build) > 0 && sourceCount > 0 && !quietMode && !opts.allowMixed {
		termOut.Warn("commit mixes %d generated file(s) (%s) with %d source file(s); commit them separately so the message can describe the source change, or pass --allow-mixed when they belong together",
			len(build), previewPaths(build, 3), sourceCount)
	}
	cr := commands.GeneratedCommit(stats)
	if cr == nil {
		return nil
	}
	return &commitCommandRuntime{
		ledger: transparency.NewCostLedger(),
		runner: fixedCommitRunner{commit: cr},
	}
}

// withoutTestDataGenerated moves test data (golden files, snapshots) from the
// generated paths to the source paths. They change with the code they test, so
// a commit of golden files alone needs a model-written message, and the fixed
// "regenerate ... no hand-written changes" message must not be chosen for it.
func withoutTestDataGenerated(stats oneshot.DiffStats) oneshot.DiffStats {
	build := buildOutput(stats.GeneratedPaths)
	if len(build) == len(stats.GeneratedPaths) {
		return stats
	}
	kept := map[string]bool{}
	for _, path := range build {
		kept[path] = true
	}
	moved := append([]string(nil), stats.SourcePaths...)
	for _, path := range stats.GeneratedPaths {
		if !kept[path] {
			moved = append(moved, path)
		}
	}
	stats.GeneratedPaths, stats.SourcePaths = build, moved
	return stats
}

// buildOutput returns the generated paths that are build output. It leaves out
// test data: golden files and snapshots change with the code they test, and a
// commit without them fails its own tests. The diff reader classes a golden
// file with one long line as minified, which is how three golden JSON files
// beside 19 source files drew the "commit them separately" warning.
func buildOutput(generated []string) []string {
	var out []string
	for _, path := range generated {
		if !isTestData(path) {
			out = append(out, path)
		}
	}
	return out
}

// isTestData reports a path that holds expected test output: under testdata/
// or __snapshots__/, or named *.golden or *.snap.
func isTestData(path string) bool {
	path = filepath.ToSlash(path)
	if strings.HasSuffix(path, ".golden") || strings.HasSuffix(path, ".snap") {
		return true
	}
	elements := strings.Split(path, "/")
	dirs := elements[:len(elements)-1]
	return hasElement(dirs, "testdata") || hasElement(dirs, "__snapshots__")
}

// previewPaths joins up to limit paths and counts the rest.
func previewPaths(paths []string, limit int) string {
	if len(paths) <= limit {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(paths[:limit], ", "), len(paths)-limit)
}

func prepareCommitIndex(opts commitCommandOptions) error {
	if len(opts.paths) > 0 && opts.useGraft {
		return fmt.Errorf("--paths is not supported with --graft (graft commit cannot scope by pathspec)")
	}

	filesToStage := opts.filesToStage
	if len(filesToStage) == 0 && len(opts.paths) > 0 && opts.approvedDigest == "" {
		// --paths names the files to scope the commit to; stage them too
		// (H9), matching the positional `-- <files>` behavior instead of
		// requiring a separate `git add` first. Positional args, when
		// given, still win: --paths then only scopes/validates.
		filesToStage = opts.paths
	}

	if len(filesToStage) > 0 {
		if err := stageFiles(filesToStage, opts.useGraft, opts.compactOutput); err != nil {
			return fmt.Errorf("staging failed: %w", err)
		}
	}

	if hasStaged, checkErr := hasStagedChanges(); checkErr != nil {
		return fmt.Errorf("check staged changes: %w", checkErr)
	} else if !hasStaged {
		return fmt.Errorf("no staged changes — stage files with `git add <files>` first, or pass them as positional arguments (e.g. `buckley commit --yes -- file.go`)")
	}

	if len(opts.paths) == 0 {
		return nil
	}

	matched, err := stagedFilesMatchingPaths(opts.paths)
	if err != nil {
		return fmt.Errorf("check staged paths: %w", err)
	}
	if len(matched) == 0 {
		return fmt.Errorf("--paths matched no staged files (paths: %s)", strings.Join(opts.paths, ", "))
	}

	if !opts.exclusive {
		return nil
	}
	outsiders, err := stagedFilesOutsidePaths(opts.paths)
	if err != nil {
		return fmt.Errorf("check exclusive paths: %w", err)
	}
	if len(outsiders) > 0 {
		return fmt.Errorf("--exclusive: staged file(s) outside given paths (commit nothing):\n  %s",
			strings.Join(outsiders, "\n  "))
	}
	return nil
}

func newCommitCommandRuntime(opts commitCommandOptions, def oneshot.Definition) (*commitCommandRuntime, func(), error) {
	preflightFallbackModel, preflightFallback := selectAvailableDefaultCommitModelBeforeInit(opts)
	restoreProviderLock := func() {}
	if preflightFallback {
		restoreProviderLock = beginAgentProviderLock("openrouter/" + preflightFallbackModel)
	}
	cfg, mgr, store, err := initOneshotDependencies(opts.backend)
	restoreProviderLock()
	cleanup := func() {
		if store != nil {
			store.Close()
		}
	}
	if err != nil {
		cleanup()
		return nil, func() {}, fmt.Errorf("init dependencies: %w", err)
	}

	modelID, cfg := resolveOneshotModelWithEffort(cfg, opts.effort, func(cfg *config.Config) string {
		return resolveCommitModelID(opts.model, cfg, opts.backend)
	})
	if opts.backend == oneshotBackendAPI && modelID == "" {
		cleanup()
		return nil, func() {}, fmt.Errorf("no model configured (set BUCKLEY_MODEL_COMMIT or configure models.utility.commit)")
	}
	fellBack := preflightFallback
	if fellBack {
		modelID = preflightFallbackModel
	} else if selected, unavailable := selectAvailableDefaultCommitModel(opts, cfg, mgr, modelID); unavailable {
		modelID = selected
		fellBack = true
	}
	if fellBack && !quietMode {
		termOut.Warn("Local commit model unavailable; using %s", modelID)
	}

	ledger := transparency.NewCostLedger()
	invoker, err := newOneshotToolInvoker(opts.backend, "commit", modelID, cfg, mgr, ledger)
	if err != nil {
		cleanup()
		return nil, func() {}, err
	}

	// A rules engine that fails to load must not disable the commit checks:
	// the framework falls back to the built-in Go policy when the engine is nil.
	policyEngine, engineErr := rules.NewDefaultEngine()
	if engineErr != nil {
		policyEngine = nil
		if !quietMode {
			termOut.Warn("commit policy rules unavailable (%v); using built-in defaults", engineErr)
		}
	}
	framework := withUtilityValidationFallbacks(oneshot.NewFramework(invoker, policyEngine), opts.backend, "commit", modelID, cfg, mgr, ledger)
	runtime := &commitCommandRuntime{
		backend:   opts.backend,
		modelID:   modelID,
		ledger:    ledger,
		framework: framework,
		runner:    &frameworkCommitRunner{framework: framework, def: def},
	}
	return runtime, cleanup, nil
}

func commitDefinition(paths []string) oneshot.Definition {
	if len(paths) > 0 {
		return scopedCommitDefinition{paths: paths}
	}
	return commands.CommitDefinition{}
}

func runCommitGeneration(ctx context.Context, runner commitRunner, opts commitCommandOptions) (*commitRunResult, error) {
	var spinner *terminal.Spinner
	if !opts.compactOutput && !quietMode && term.IsTerminal(int(os.Stdout.Fd())) {
		spinner = terminal.NewSpinner("Generating commit message...")
		spinner.Start()
	}

	result, err := runner.Run(ctx)
	if spinner != nil {
		switch {
		case err != nil:
			spinner.StopWithError(err.Error())
		case result.Error != nil:
			spinner.StopWithError(result.Error.Error())
		default:
			spinner.StopWithSuccess("Generated commit message")
		}
	}
	if err != nil {
		return nil, fmt.Errorf("commit generation failed: %w", err)
	}
	for _, repair := range result.Repairs {
		fmt.Fprintf(os.Stderr, "buckley: changed the generated message: %s\n", repair)
	}
	applyBreakingPolicy(result.Commit, opts)
	return result, nil
}

// applyBreakingPolicy decides whether the commit keeps the BREAKING CHANGE
// trailer the model asked for. A model sets the flag for any change that
// callers inside the repository must follow: a commit that touched only an
// internal Go package got "BREAKING CHANGE: ... callers must supply lex tables
// instead" (2026-11-09). Whether outside users can be affected at all is a
// fact that git supplies, so code checks it (ADR 0015, decision 5).
func applyBreakingPolicy(cr *commands.CommitResult, opts commitCommandOptions) {
	// Options that were not parsed from flags carry no policy: `buckley pr
	// merge` builds its own, and its message is not about the staged files.
	if cr == nil || !cr.Breaking || opts.breaking == breakingKeep || opts.breaking == "" {
		return
	}
	if opts.breaking == breakingNever {
		cr.Breaking = false
		return
	}
	files, err := stagedFilesMatchingPaths(opts.paths)
	if len(opts.paths) == 0 {
		files, err = listStagedFiles()
	}
	if err != nil || len(files) == 0 || !onlyTestsFixturesOrDocs(files) {
		return
	}
	cr.Breaking = false
	fmt.Fprintln(os.Stderr, "buckley: left out the BREAKING CHANGE trailer: every changed file is a test, a fixture or documentation. "+
		"To drop it for other files too, commit with --breaking=never")
}

// onlyTestsFixturesOrDocs reports whether every changed file is a test, a
// fixture or documentation. Only then can a breaking claim be dropped without
// asking: no production code changed. Production code can break a user even
// when other modules cannot import it (removing a flag from internal/cli, or an
// internal change that alters what a command does), so it keeps the claim.
// documentationFileNames are file names (without or with an extension such as
// .txt) that hold documentation wherever they sit.
var documentationFileNames = map[string]bool{
	"license": true, "licence": true, "copying": true, "notice": true, "authors": true,
	"contributors": true, "changelog": true, "changes": true, "readme": true,
	"contributing": true, "code_of_conduct": true, "security": true,
}

// documentationExtensions are the only extensions that, with a name from
// documentationFileNames, make a file documentation (README.txt). Any other
// extension (security.go, license.go, changes.py) is code.
var documentationExtensions = map[string]bool{".md": true, ".mdx": true, ".txt": true, ".rst": true, ".adoc": true}

func onlyTestsFixturesOrDocs(files []string) bool {
	for _, file := range files {
		slash := filepath.ToSlash(file)
		elements := strings.Split(slash, "/")
		dirs := elements[:len(elements)-1]
		base := strings.ToLower(elements[len(elements)-1])
		ext := strings.ToLower(filepath.Ext(base))
		switch {
		case isTestData(slash):
		case hasElement(dirs, "testdata"), hasElement(dirs, "fixtures"), hasElement(dirs, "fixture"):
		case strings.HasSuffix(slash, "_test.go"):
		// Documentation by its path or its name. A bare ".txt" is not enough:
		// CMakeLists.txt and requirements.txt are build inputs.
		case ext == ".md" || ext == ".mdx" || ext == ".rst" || ext == ".adoc":
		case hasElement(dirs, "docs") || hasElement(dirs, "doc"):
		case documentationFileNames[base] || (documentationExtensions[ext] && documentationFileNames[strings.TrimSuffix(base, ext)]):
		default:
			return false
		}
	}
	return len(files) > 0
}

func hasElement(elements []string, name string) bool {
	for _, element := range elements {
		if element == name {
			return true
		}
	}
	return false
}

func renderCommitGenerationResult(opts commitCommandOptions, result *commitRunResult, ledger *transparency.CostLedger, metadata commitmsg.ChangeMetadata) (string, error) {
	if (opts.verbose || opts.trace) && result.ContextAudit != nil {
		printContextAudit(result.ContextAudit)
	}
	if (opts.verbose || opts.trace) && result.Trace != nil && result.Trace.Reasoning != "" {
		printReasoning(result.Trace.Reasoning)
	}
	if result.Error != nil {
		printError(result.Error, result.Trace)
		return "", result.Error
	}
	if result.Commit == nil {
		return "", fmt.Errorf("no commit generated")
	}

	message := commitmsg.AppendChangeMetadata(result.Commit.Format(), metadata)
	printCommitMessage(message)
	if opts.showCost && result.Trace != nil {
		printCost(result.Trace, ledger)
	}
	return message, nil
}

func confirmCommitMessage(opts commitCommandOptions, message string, runner commitRunner, ctx context.Context, ledger *transparency.CostLedger, metadata commitmsg.ChangeMetadata) (string, error) {
	if opts.yes {
		return message, nil
	}
	if !stdinIsTerminalFn() {
		return "", fmt.Errorf("refusing to commit without confirmation in non-interactive mode (use --dry-run or --yes)")
	}

	for {
		action, newMessage := handleCommitPrompt(message, runner, ctx, opts, ledger, metadata)
		switch action {
		case "commit":
			return newMessage, nil
		case "abort":
			return "", fmt.Errorf("aborted")
		case "regenerate":
			message = newMessage
			printCommitMessage(message)
		}
	}
}

// handleCommitPrompt shows an interactive prompt with options to commit, regenerate, edit, or abort.
// Returns the action taken and the (possibly modified) message.
func handleCommitPrompt(message string, runner commitRunner, ctx context.Context, opts commitCommandOptions, ledger *transparency.CostLedger, metadata commitmsg.ChangeMetadata) (string, string) {
	fmt.Print("\n[y] Commit  [r] Regenerate  [e] Edit  [n] Abort: ")
	var response string
	fmt.Scanln(&response)
	response = strings.ToLower(strings.TrimSpace(response))

	switch response {
	case "y", "yes":
		return "commit", message

	case "r", "regenerate":
		// ctx carries the deadline of the first generation, which started
		// before the message was shown. A person can read for longer than
		// that, and the regeneration then failed at once with "context
		// deadline exceeded". Each regeneration gets its own time limit.
		timeout := opts.timeout
		if timeout <= 0 {
			timeout = defaultOneshotTimeout
		}
		regenCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		result, err := runCommitGeneration(regenCtx, runner, opts)
		cancel()
		if err != nil {
			termOut.Error("Regeneration failed: %v", err)
			return "regenerate", message // Keep old message
		}
		if result.Error != nil {
			termOut.Error("Regeneration failed: %v", result.Error)
			return "regenerate", message
		}

		if result.Commit == nil {
			termOut.Error("No commit generated")
			return "regenerate", message
		}

		// Show cost if enabled
		if opts.showCost && result.Trace != nil {
			printCost(result.Trace, ledger)
		}

		return "regenerate", commitmsg.AppendChangeMetadata(result.Commit.Format(), metadata)

	case "e", "edit":
		// Open message in editor
		edited, err := editInEditor(message)
		if err != nil {
			termOut.Error("Edit failed: %v", err)
			return "regenerate", message // Stay in loop
		}
		if strings.TrimSpace(edited) == "" {
			termOut.Error("Empty message, keeping original")
			return "regenerate", message
		}
		return "commit", edited

	case "n", "no", "q", "quit":
		return "abort", message

	default:
		termOut.Dim("Unknown option '%s'", response)
		return "regenerate", message // Stay in loop
	}
}

// editInEditor opens the message in $EDITOR for editing
func editInEditor(message string) (string, error) {
	editor := os.Getenv("EDITOR")
	if editor == "" {
		editor = os.Getenv("VISUAL")
	}
	if editor == "" {
		editor = "vi" // fallback
	}

	// Write message to temp file
	tmp, err := os.CreateTemp("", "buckley-edit-*.txt")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.WriteString(message); err != nil {
		tmp.Close()
		return "", fmt.Errorf("write temp file: %w", err)
	}
	tmp.Close()

	// Open editor
	cmd := exec.Command(editor, tmpPath)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("editor failed: %w", err)
	}

	// Read back
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return "", fmt.Errorf("read edited file: %w", err)
	}

	return string(data), nil
}

func printContextAudit(audit *transparency.ContextAudit) {
	termOut.Newline()
	termOut.Header(fmt.Sprintf("CONTEXT (%d tokens)", audit.TotalTokens()))

	var items []string
	for _, source := range audit.Sources() {
		pct := source.Percentage(audit.TotalTokens())
		truncated := ""
		if source.Truncated {
			truncated = " (truncated)"
		}
		items = append(items, fmt.Sprintf("%-40s %4d tok (%2.0f%%)%s", source.Name, source.Tokens, pct, truncated))
	}
	termOut.List(items)
}

func printReasoning(reasoning string) {
	termOut.Newline()
	termOut.Header("MODEL REASONING")

	// Truncate for display
	lines := strings.Split(reasoning, "\n")
	maxLines := 10
	var displayLines []string
	for i, line := range lines {
		if i >= maxLines {
			displayLines = append(displayLines, fmt.Sprintf("... (%d more lines)", len(lines)-maxLines))
			break
		}
		if len(line) > 80 {
			line = line[:77] + "..."
		}
		displayLines = append(displayLines, line)
	}
	termOut.Dim("%s", strings.Join(displayLines, "\n"))
}

// printCommitMessage shows the message styled on a terminal and raw
// otherwise. The choice follows standard output, where the message goes. It
// followed standard input, so `buckley commit --dry-run > msg.txt` typed at a
// terminal wrote the styled block (label, border, wrapped lines) into the file.
func printCommitMessage(message string) {
	if stdoutIsTerminalFn() {
		// In a TTY, show styled commit message
		termOut.Newline()
		termOut.CommitMessage(message)
	} else {
		// For piping, print raw message only
		fmt.Println(message)
	}
}

func printCost(trace *transparency.Trace, ledger *transparency.CostLedger) {
	termOut.Newline()

	tokens := trace.Tokens
	tokensLine := formatTokenUsageLine(tokens)

	summary := ledger.Summary()
	costLine := formatTraceCostLine(trace, summary)

	termOut.Dim("%s", tokensLine)
	termOut.Dim("%s", costLine)
}

func printError(err error, trace *transparency.Trace) {
	termOut.Newline()
	termOut.Error("%s", err.Error())

	if trace != nil {
		termOut.Dim("%s", formatTraceErrorUsageLine(trace))
	}
}

// oneshotMinimalOutputEnabled checks if minimal output is enabled via environment.
func oneshotMinimalOutputEnabled() bool {
	v := os.Getenv("BUCKLEY_MINIMAL_OUTPUT")
	return v == "1" || v == "true"
}

// listStagedFiles returns all staged names relative to the working directory,
// including ../ paths outside it so exclusive scopes cannot hide them.
func listStagedFiles() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prefixOutput, err := exec.CommandContext(ctx, "git", "rev-parse", "--show-prefix").Output()
	if err != nil {
		return nil, err
	}
	prefix := strings.TrimSuffix(string(prefixOutput), "\n")
	out, err := exec.CommandContext(ctx, "git", "diff", "--cached", "--name-only", "--no-renames", "--no-relative", "-z").Output()
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			if prefix != "" {
				relative, err := filepath.Rel(filepath.FromSlash(prefix), filepath.FromSlash(f))
				if err != nil {
					return nil, fmt.Errorf("resolve staged filename: %w", err)
				}
				f = filepath.ToSlash(relative)
			}
			files = append(files, f)
		}
	}
	return files, nil
}

// stagedFilesMatchingPaths returns staged files that are under any of the given paths.
// A file matches if it equals a path, starts with "<path>/", or the path is a prefix
// of the file (allowing both "dir/" and "dir" spellings).
func stagedFilesMatchingPaths(paths []string) ([]string, error) {
	all, err := listStagedFiles()
	if err != nil {
		return nil, err
	}
	var matched []string
	for _, f := range all {
		if fileMatchesPaths(f, paths) {
			matched = append(matched, f)
		}
	}
	return matched, nil
}

// stagedFilesOutsidePaths returns staged files that do NOT match any of the given paths.
func stagedFilesOutsidePaths(paths []string) ([]string, error) {
	all, err := listStagedFiles()
	if err != nil {
		return nil, err
	}
	var outside []string
	for _, f := range all {
		if !fileMatchesPaths(f, paths) {
			outside = append(outside, f)
		}
	}
	return outside, nil
}

// fileMatchesPaths reports whether the file matches at least one of the given
// pathspecs. Matching is prefix-based: "a" matches "a/foo.go" and "a" itself.
func fileMatchesPaths(file string, paths []string) bool {
	for _, p := range paths {
		p = filepath.ToSlash(filepath.Clean(p))
		if (p == "." && file != ".." && !strings.HasPrefix(file, "../")) || file == p || strings.HasPrefix(file, p+"/") {
			return true
		}
	}
	return false
}

// printStagedIndexOnError prints the current staged index to stderr.
// Called before returning errors that occur after staging has already happened,
// so the operator can see what state the index is in.
func printStagedIndexOnError() {
	files, err := listStagedFiles()
	if err != nil || len(files) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "buckley: aborted; staged index contains: %s\n",
		strings.Join(files, ", "))
}

// stageFiles stages the given files with the appropriate VCS.
// In graft mode: graft add (with entity extraction) first, then git add as mirror.
// In git mode: git add only.
// hasStagedChanges reports whether the git index has any staged content.
// Uses `git diff --cached --quiet`, which exits 0 when no diff is present
// and 1 when staged changes exist. Any other error (e.g. not in a git
// repository) is propagated so the caller can decide how to surface it.
func hasStagedChanges() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "diff", "--cached", "--quiet")
	err := cmd.Run()
	if err == nil {
		return false, nil
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		// Exit 1 from `git diff --quiet` means "differences detected" —
		// i.e. there ARE staged changes. Anything else is a real error.
		if exitErr.ExitCode() == 1 {
			return true, nil
		}
		return false, fmt.Errorf("git diff --cached: exit %d", exitErr.ExitCode())
	}
	return false, fmt.Errorf("git diff --cached: %w", err)
}

func stageFiles(files []string, useGraft bool, compactOutput bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if useGraft {
		// Graft is primary — stage with full entity extraction
		args := append([]string{"add"}, files...)
		cmd := exec.CommandContext(ctx, "graft", args...)
		if compactOutput {
			cmd.Stdout = io.Discard
			cmd.Stderr = io.Discard
		} else {
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
		}
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("graft add: %w", err)
		}
	}
	// Always mirror to git (buckley needs git diff for context). The "--"
	// makes git read every entry as a path, so a stray argument after
	// buckley's own "--" (for example "-m") cannot reach git add as an option.
	gitArgs := append([]string{"--literal-pathspecs", "add", "--"}, files...)
	gitCmd := exec.CommandContext(ctx, "git", gitArgs...)
	gitCmd.Stdout = io.Discard
	gitStderr := commandoutput.NewCapture(commandoutput.DefaultCaptureBytes)
	gitCmd.Stderr = gitStderr
	if err := gitCmd.Run(); err != nil {
		if msg := strings.TrimSpace(gitStderr.String()); msg != "" {
			return fmt.Errorf("git add: %w: %s", err, msg)
		}
		return fmt.Errorf("git add: %w", err)
	}
	return nil
}

// stageForGraft mirrors the git staging index into graft by running graft add
// on all files that git reports as staged.
func stageForGraft(compactOutput bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	toAdd, err := listStagedFiles()
	if err != nil {
		return fmt.Errorf("list staged files: %w", err)
	}
	if len(toAdd) == 0 {
		return nil
	}
	args := append([]string{"add"}, toAdd...)
	cmd := exec.CommandContext(ctx, "graft", args...)
	if compactOutput {
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
	} else {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	return cmd.Run()
}

// createCommit preserves the legacy test/helper surface. The command path
// uses createCommitWithMetadata so the index cannot change between generation
// and the actual commit.
func createCommit(message string, compactOutput bool, useGraft bool, paths []string) error {
	return createCommitWithMetadata(message, compactOutput, useGraft, paths, commitmsg.ChangeMetadata{}, false)
}

// commitStepTimeout bounds git commit (and its hooks) plus the follow-up
// HEAD lookup. Commits that touch thousands of files need more than the old
// 30 seconds on a busy machine.
const commitStepTimeout = 2 * time.Minute

func createCommitWithMetadata(message string, compactOutput bool, useGraft bool, paths []string, expected commitmsg.ChangeMetadata, addTrailer bool) error {
	var commitEnv []string
	if !useGraft && len(paths) > 0 {
		prepCtx, prepCancel := context.WithTimeout(context.Background(), 30*time.Second)
		env, cleanup, err := prepareScopedCommitIndex(prepCtx, paths)
		prepCancel()
		if err != nil {
			return err
		}
		defer cleanup()
		commitEnv = env
	}

	if expected.Valid() {
		actual, err := collectStagedChangeMetadataWithEnv(paths, commitEnv)
		if err != nil {
			return fmt.Errorf("recheck staged change identity: %w", err)
		}
		if actual != expected {
			return fmt.Errorf("staged changes changed after message generation; regenerate the commit message")
		}
	} else if addTrailer {
		return fmt.Errorf("cannot append context trailer without valid staged metadata")
	}
	if addTrailer {
		message = commitmsg.AppendChangeMetadata(message, expected)
	}

	// Start the commit's own deadline only after the identity recheck above.
	// The recheck hashes the full staged binary diff, which takes over a
	// minute when a commit deletes gigabytes of tracked binaries; it must not
	// use up the time git commit itself needs.
	ctx, cancel := context.WithTimeout(context.Background(), commitStepTimeout)
	defer cancel()

	// Write message to temp file
	tmp, err := os.CreateTemp("", "buckley-commit-*.txt")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)

	if err := os.WriteFile(tmpPath, []byte(message), 0o600); err != nil {
		return fmt.Errorf("write commit message: %w", err)
	}

	vcs := "git"
	if useGraft {
		vcs = "graft"
	}

	// Stage files in graft if graft mode is enabled
	if useGraft {
		if err := stageForGraft(compactOutput); err != nil {
			return fmt.Errorf("graft staging failed: %w", err)
		}
	}

	// Run commit — graft uses -m, git uses -F for file-based messages.
	// When paths are given (non-graft only), commit only those paths; other
	// staged files remain staged and untouched.
	var cmd *exec.Cmd
	if useGraft {
		cmd = exec.CommandContext(ctx, "graft", "commit", "-m", message)
	} else {
		args := []string{"commit", "-F", tmpPath}
		if len(commitEnv) > 0 {
			// Private snapshots must not leave new shared-index files in the repository.
			args = append([]string{"-c", "core.splitIndex=false"}, args...)
		}
		cmd = exec.CommandContext(ctx, "git", args...)
		cmd.Env = commitEnv
	}
	if compactOutput {
		stderr := commandoutput.NewCapture(commandoutput.DefaultCaptureBytes)
		cmd.Stdout = io.Discard
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			detail := strings.TrimSpace(stderr.String())
			if detail != "" {
				return fmt.Errorf("%s commit failed: %w: %s", vcs, err, detail)
			}
			return fmt.Errorf("%s commit failed: %w", vcs, err)
		}
	} else {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s commit failed: %w", vcs, err)
		}
	}

	// Print notice about remaining staged files when scoped commit was used.
	if len(paths) > 0 && !useGraft {
		if remaining, rErr := listStagedFiles(); rErr == nil && len(remaining) > 0 {
			preview := remaining
			const maxPreview = 3
			suffix := ""
			if len(preview) > maxPreview {
				suffix = fmt.Sprintf(" (and %d more)", len(preview)-maxPreview)
				preview = preview[:maxPreview]
			}
			fmt.Fprintf(os.Stderr, "buckley: leaving %d other staged file(s) untouched: %s%s\n",
				len(remaining), strings.Join(preview, ", "), suffix)
		}
	}

	// Mirror to git when in graft mode (git is the compatibility layer)
	if useGraft {
		gitCmd := exec.CommandContext(ctx, "git", "commit", "-F", tmpPath)
		if compactOutput {
			gitCmd.Stdout = io.Discard
			gitCmd.Stderr = io.Discard
		} else {
			gitCmd.Stdout = io.Discard
			gitCmd.Stderr = io.Discard
		}
		_ = gitCmd.Run() // best-effort mirror, don't fail if git commit fails
	}

	// Show commit hash
	if !compactOutput {
		if hash := currentHeadHash(ctx, useGraft); hash != "" {
			termOut.Success("Committed: %s", hash)
		}
	}

	return nil
}

func metadataForOutput(metadata commitmsg.ChangeMetadata, enabled bool) commitmsg.ChangeMetadata {
	if !enabled {
		return commitmsg.ChangeMetadata{}
	}
	return metadata
}

// collectStagedChangeMetadata hashes the exact staged diff and records only
// aggregate counts. It never returns paths or source content to the caller.
func collectStagedChangeMetadata(paths []string) (commitmsg.ChangeMetadata, error) {
	return collectStagedChangeMetadataWithEnv(paths, nil)
}

func collectStagedChangeMetadataWithEnv(paths []string, env []string) (commitmsg.ChangeMetadata, error) {
	args := []string{"--literal-pathspecs", "diff", "--cached", "--binary", "--no-ext-diff", "--no-color"}
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}

	cmd := exec.Command("git", args...)
	cmd.Env = env
	hash := sha256.New()
	cmd.Stdout = hash
	stderr := commandoutput.NewCapture(commandoutput.DefaultCaptureBytes)
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return commitmsg.ChangeMetadata{}, fmt.Errorf("git diff: %w: %s", err, detail)
		}
		return commitmsg.ChangeMetadata{}, fmt.Errorf("git diff: %w", err)
	}

	numstatArgs := []string{"--literal-pathspecs", "diff", "--cached", "--numstat"}
	if len(paths) > 0 {
		numstatArgs = append(numstatArgs, "--")
		numstatArgs = append(numstatArgs, paths...)
	}
	numstat := exec.Command("git", numstatArgs...)
	numstat.Env = env
	output, err := numstat.Output()
	if err != nil {
		return commitmsg.ChangeMetadata{}, fmt.Errorf("git numstat: %w", err)
	}

	metadata := commitmsg.ChangeMetadata{Digest: fmt.Sprintf("sha256:%x", hash.Sum(nil))}
	for _, line := range strings.Split(string(output), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) < 3 {
			continue
		}
		metadata.Files++
		insertions, okInsertions := parseCommitNumstat(parts[0])
		deletions, okDeletions := parseCommitNumstat(parts[1])
		if !okInsertions || !okDeletions {
			metadata.BinaryFiles++
			continue
		}
		metadata.Insertions += insertions
		metadata.Deletions += deletions
	}
	if metadata.Files == 0 {
		return commitmsg.ChangeMetadata{}, fmt.Errorf("staged diff is empty")
	}
	return metadata, nil
}

func parseCommitNumstat(value string) (int, bool) {
	value = strings.TrimSpace(value)
	if value == "-" || value == "" {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func currentHeadHash(ctx context.Context, useGraft bool) string {
	if useGraft {
		if hash, err := exec.CommandContext(ctx, "graft", "log", "--format=%H", "-1").Output(); err == nil {
			if trimmed := strings.TrimSpace(string(hash)); trimmed != "" {
				return trimmed
			}
		}
	}
	hash, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(hash))
}

func pushChanges(compactOutput bool, useGraft bool) error {
	vcs := "git"
	if useGraft {
		vcs = "graft"
	}

	// Get current branch (local git op: 30s)
	branchCtx, branchCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer branchCancel()

	var branch []byte
	var err error
	if useGraft {
		branch, err = exec.CommandContext(branchCtx, "graft", "branch", "--show-current").Output()
	} else {
		branch, err = exec.CommandContext(branchCtx, "git", "rev-parse", "--abbrev-ref", "HEAD").Output()
	}
	if err != nil {
		return fmt.Errorf("%s push failed: resolve current branch: %w", vcs, err)
	}
	branchName := strings.TrimSpace(string(branch))
	if branchName == "" || branchName == "HEAD" {
		return fmt.Errorf("%s push failed: current checkout is detached", vcs)
	}

	// Check if remote exists
	remote := os.Getenv("BUCKLEY_REMOTE_NAME")
	if remote == "" {
		remote = "origin"
	}

	// Push (network op: 60s)
	pushCtx, pushCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer pushCancel()

	var cmd *exec.Cmd
	if useGraft {
		cmd = exec.CommandContext(pushCtx, "graft", "push", remote, branchName)
	} else if compactOutput {
		cmd = exec.CommandContext(pushCtx, "git", "push", "--quiet", "-u", remote, branchName)
	} else {
		cmd = exec.CommandContext(pushCtx, "git", "push", "-u", remote, branchName)
	}
	if compactOutput {
		stderr := commandoutput.NewCapture(commandoutput.DefaultCaptureBytes)
		cmd.Stdout = io.Discard
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			detail := strings.TrimSpace(stderr.String())
			if detail != "" {
				return fmt.Errorf("%s push failed: %w: %s", vcs, err, detail)
			}
			return fmt.Errorf("%s push failed: %w", vcs, err)
		}
	} else {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s push failed: %w", vcs, err)
		}
	}

	// Mirror push to git when in graft mode
	if useGraft {
		gitPush := exec.CommandContext(pushCtx, "git", "push", "--quiet", "-u", remote, branchName)
		gitPush.Stdout = io.Discard
		gitPush.Stderr = io.Discard
		_ = gitPush.Run() // best-effort mirror
	}

	hashCtx, hashCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer hashCancel()
	hash := currentHeadHash(hashCtx, useGraft)
	if compactOutput {
		if hash != "" {
			fmt.Printf("Pushed: %s\n", hash)
		}
	} else if hash != "" {
		termOut.Success("Pushed: %s to %s/%s", hash, remote, branchName)
	} else {
		termOut.Success("Pushed to %s/%s", remote, branchName)
	}
	return nil
}
