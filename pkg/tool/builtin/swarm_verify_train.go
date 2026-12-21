package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"m31labs.dev/buckley/internal/commandoutput"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/toolargs"
)

const defaultVerifyTrainWindow = 250 * time.Millisecond

type goTestTrainCmd struct {
	kind       string
	runner     string
	flags      []string
	runPattern string
	packages   []string
	targets    []string
	flagSig    string
}

type swarmVerifyTrainResult struct {
	outcome agentloop.ToolOutcome
	rode    bool
}

type swarmVerifyTrainTicket struct {
	ctx     context.Context
	cmd     goTestTrainCmd
	changes []overlay.FileChange
	paths   map[string]bool
	done    chan swarmVerifyTrainResult
}

type swarmVerifyTrain struct {
	workDir               string
	verificationWrapper   string
	verifySem             chan struct{}
	verifyChildGOMAXPROCS int
	useCells              bool
	cellOpts              overlay.CellSessionOptions
	window                time.Duration
	execCombined          func(ctx context.Context, cmdStr string, changes []overlay.FileChange) (string, int, error)

	mu               sync.Mutex
	pending          []*swarmVerifyTrainTicket
	timer            *time.Timer
	coalescedRuns    atomic.Int64
	coalescedWorkers atomic.Int64
	fallbackRuns     atomic.Int64
	moduleOnce       sync.Once
	modulePath       string
}

// Stats returns non-zero coalesced/fallback counters observed by this train.
func (t *swarmVerifyTrain) Stats() map[string]int64 {
	if t == nil {
		return nil
	}
	cr := t.coalescedRuns.Load()
	cw := t.coalescedWorkers.Load()
	fr := t.fallbackRuns.Load()
	if cr == 0 && cw == 0 && fr == 0 {
		return nil
	}
	return map[string]int64{
		"coalesced_runs":    cr,
		"coalesced_workers": cw,
		"fallback_runs":     fr,
	}
}

func newSwarmVerifyTrain(workDir, verificationWrapper string, verifySem chan struct{}, verifyChildGOMAXPROCS int) *swarmVerifyTrain {
	return &swarmVerifyTrain{
		workDir:               workDir,
		verificationWrapper:   strings.TrimSpace(verificationWrapper),
		verifySem:             verifySem,
		verifyChildGOMAXPROCS: verifyChildGOMAXPROCS,
		window:                defaultVerifyTrainWindow,
	}
}

func (t *swarmVerifyTrain) SetCellIsolation(enabled bool, opts overlay.CellSessionOptions) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.useCells = enabled
	opts.Allowlist = slices.Clone(opts.Allowlist)
	t.cellOpts = opts
	t.mu.Unlock()
}

// Submit enqueues an eligible `go test` verification call from a worker overlay
// session so concurrent disjoint workers can coalesce into a single combined run.
// When rode is false, the caller should fall back to running solo in its own overlay.
func (t *swarmVerifyTrain) Submit(ctx context.Context, cmdStr string, changes []overlay.FileChange) (agentloop.ToolOutcome, bool) {
	if t == nil || len(changes) == 0 {
		return agentloop.ToolOutcome{}, false
	}
	parsed, ok := parseVerificationTrainCmd(cmdStr)
	if !ok {
		return agentloop.ToolOutcome{}, false
	}
	paths := make(map[string]bool, len(changes))
	for _, ch := range changes {
		rel := strings.TrimSpace(ch.RelPath)
		if rel != "" {
			paths[rel] = true
		}
	}
	if len(paths) == 0 {
		return agentloop.ToolOutcome{}, false
	}

	tk := &swarmVerifyTrainTicket{
		ctx:     ctx,
		cmd:     parsed,
		changes: slices.Clone(changes),
		paths:   paths,
		done:    make(chan swarmVerifyTrainResult, 1),
	}

	window := t.window
	if window <= 0 {
		window = defaultVerifyTrainWindow
	}

	t.mu.Lock()
	t.pending = append(t.pending, tk)
	if t.timer == nil {
		t.timer = time.AfterFunc(window, t.flush)
	}
	t.mu.Unlock()

	select {
	case res := <-tk.done:
		return res.outcome, res.rode
	case <-ctx.Done():
		return agentloop.ToolOutcome{}, false
	}
}

func (t *swarmVerifyTrain) flush() {
	t.mu.Lock()
	tickets := t.pending
	t.pending = nil
	t.timer = nil
	t.mu.Unlock()
	if len(tickets) == 0 {
		return
	}
	go t.dispatchBatch(tickets)
}

func (t *swarmVerifyTrain) dispatchBatch(tickets []*swarmVerifyTrainTicket) {
	sendSolo := func(tk *swarmVerifyTrainTicket) {
		tk.done <- swarmVerifyTrainResult{rode: false}
	}

	active := make([]*swarmVerifyTrainTicket, 0, len(tickets))
	for _, tk := range tickets {
		if tk == nil {
			continue
		}
		if tk.ctx != nil && tk.ctx.Err() != nil {
			sendSolo(tk)
			continue
		}
		active = append(active, tk)
	}
	if len(active) < 2 {
		for _, tk := range active {
			sendSolo(tk)
		}
		return
	}

	buckets := make(map[string][]*swarmVerifyTrainTicket)
	var bucketOrder []string
	for _, tk := range active {
		runMode := "all"
		if tk.cmd.runPattern != "" {
			runMode = "run"
		}
		sig := tk.cmd.kind + "\x01" + tk.cmd.runner + "\x01" + tk.cmd.flagSig + "\x01" + runMode
		if _, exists := buckets[sig]; !exists {
			bucketOrder = append(bucketOrder, sig)
		}
		buckets[sig] = append(buckets[sig], tk)
	}

	var running sync.WaitGroup
	occupied := make(map[string]bool)
	for _, sig := range bucketOrder {
		bucket := buckets[sig]
		if len(bucket) < 2 {
			sendSolo(bucket[0])
			continue
		}
		var group []*swarmVerifyTrainTicket
		claimedPaths := make(map[string]bool)
		for _, tk := range bucket {
			overlaps := false
			for p := range tk.paths {
				if claimedPaths[p] {
					overlaps = true
					break
				}
			}
			if overlaps {
				sendSolo(tk)
				continue
			}
			for p := range tk.paths {
				claimedPaths[p] = true
			}
			group = append(group, tk)
		}
		if len(group) < 2 {
			for _, tk := range group {
				sendSolo(tk)
			}
			continue
		}
		if cap(t.verifySem) < 2 {
			t.executeGroup(group)
			continue
		}
		// Distinct command flags prevent merging, but disjoint overlays may
		// run concurrently. Only executeGroup acquires a verification slot.
		for path := range claimedPaths {
			if occupied[path] {
				running.Wait()
				clear(occupied)
				break
			}
		}
		maps.Copy(occupied, claimedPaths)
		running.Go(func() { t.executeGroup(group) })
	}
	running.Wait()
}

func (t *swarmVerifyTrain) executeGroup(group []*swarmVerifyTrainTicket) {
	sendAllSolo := func() {
		for _, tk := range group {
			tk.done <- swarmVerifyTrainResult{rode: false}
		}
	}

	cmds := make([]goTestTrainCmd, len(group))
	var combinedChanges []overlay.FileChange
	for i, tk := range group {
		cmds[i] = tk.cmd
		combinedChanges = append(combinedChanges, tk.changes...)
	}
	var mergedCmd string
	var ok bool
	if len(cmds) > 0 && cmds[0].kind == "polyglot" {
		mergedCmd, ok = mergePolyglotTrainCmds(cmds)
	} else {
		mergedCmd, ok = mergeGoTestTrainCmds(cmds)
	}
	if !ok || strings.TrimSpace(mergedCmd) == "" {
		sendAllSolo()
		return
	}

	groupCtx, cancelGroup := context.WithCancel(context.Background())
	defer cancelGroup()
	stopWatchers := make([]func() bool, 0, len(group))
	for _, tk := range group {
		if tk.ctx != nil {
			stopWatchers = append(stopWatchers, context.AfterFunc(tk.ctx, cancelGroup))
		}
	}
	defer func() {
		for _, stop := range stopWatchers {
			stop()
		}
	}()

	if t.verifySem != nil {
		select {
		case t.verifySem <- struct{}{}:
			defer func() { <-t.verifySem }()
		case <-groupCtx.Done():
			sendAllSolo()
			return
		}
	}

	out, exitCode, err := t.runCombined(groupCtx, mergedCmd, combinedChanges)
	if err != nil || exitCode != 0 {
		if group[0].cmd.kind != "polyglot" && groupCtx.Err() == nil && exitCode != 0 && strings.TrimSpace(out) != "" {
			credited, retry := creditPartialTrainPasses(group, t.goModulePath(), out)
			if len(credited) > 0 {
				t.coalescedRuns.Add(1)
				t.coalescedWorkers.Add(int64(len(credited)))
				payload := map[string]any{
					"success": true,
					"data": map[string]any{
						"command":           mergedCmd,
						"exit_code":         0,
						"coalesced_workers": len(credited),
						"partial_credit":    true,
						"output":            strings.TrimSpace(out),
					},
				}
				encoded, mErr := json.Marshal(payload)
				content := string(encoded)
				if mErr != nil {
					content = fmt.Sprintf(`{"success":true,"data":{"command":%q,"exit_code":0,"coalesced_workers":%d,"partial_credit":true}}`, mergedCmd, len(credited))
				}
				outcome := agentloop.ToolOutcome{
					Content:              content,
					Success:              true,
					EffectClass:          "modifying",
					VerificationObserved: true,
					VerificationPassed:   true,
				}
				for _, tk := range credited {
					tk.done <- swarmVerifyTrainResult{outcome: outcome, rode: true}
				}
				if len(retry) > 0 {
					t.fallbackRuns.Add(1)
					for _, tk := range retry {
						tk.done <- swarmVerifyTrainResult{rode: false}
					}
				}
				return
			}
		}
		t.fallbackRuns.Add(1)
		sendAllSolo()
		return
	}
	t.coalescedRuns.Add(1)
	t.coalescedWorkers.Add(int64(len(group)))

	payload := map[string]any{
		"success": true,
		"data": map[string]any{
			"command":           mergedCmd,
			"exit_code":         0,
			"coalesced_workers": len(group),
			"output":            strings.TrimSpace(out),
		},
	}
	encoded, mErr := json.Marshal(payload)
	content := string(encoded)
	if mErr != nil {
		content = fmt.Sprintf(`{"success":true,"data":{"command":%q,"exit_code":0,"coalesced_workers":%d}}`, mergedCmd, len(group))
	}
	outcome := agentloop.ToolOutcome{
		Content:              content,
		Success:              true,
		EffectClass:          "modifying",
		VerificationObserved: true,
		VerificationPassed:   true,
	}
	for _, tk := range group {
		tk.done <- swarmVerifyTrainResult{outcome: outcome, rode: true}
	}
}

func (t *swarmVerifyTrain) runCombined(ctx context.Context, cmdStr string, changes []overlay.FileChange) (string, int, error) {
	if t.execCombined != nil {
		return t.execCombined(ctx, cmdStr, changes)
	}
	tokens, ok := tokenizeTrainCommand(cmdStr)
	if !ok || len(tokens) == 0 {
		return "", -1, fmt.Errorf("verify train: invalid command %q", cmdStr)
	}
	t.mu.Lock()
	useCells := t.useCells
	cellOpts := t.cellOpts
	cellOpts.Allowlist = slices.Clone(cellOpts.Allowlist)
	t.mu.Unlock()
	if useCells {
		claimSet := make(map[string]struct{}, len(changes))
		for _, change := range changes {
			claimSet[change.RelPath] = struct{}{}
		}
		claimPaths := make([]string, 0, len(claimSet))
		for path := range claimSet {
			claimPaths = append(claimPaths, path)
		}
		sort.Strings(claimPaths)

		combined, cellErr := overlay.PrepareCellSessionWithOptions(t.workDir, claimPaths, changes, cellOpts)
		if cellErr == nil {
			defer func() { _ = combined.Close() }()
			if t.verificationWrapper != "" && !wrapperTokensAlreadyApplied(t.verificationWrapper, cmdStr) {
				tokens = append(strings.Fields(t.verificationWrapper), tokens...)
			}
			env := os.Environ()
			if t.verifyChildGOMAXPROCS > 0 {
				env = replaceEnvironmentValue(env, "GOMAXPROCS", strconv.Itoa(t.verifyChildGOMAXPROCS))
			}
			capture := commandoutput.NewCapture(combinedVerificationOutputLimit)
			cellCommand := quoteCellTrainCommand(tokens)
			exitCode, runErr := combined.ExecCommand(ctx, cellCommand, t.workDir, env, capture, capture)
			output, _ := capture.Finish()
			if runErr != nil && ctx.Err() != nil {
				runErr = errors.Join(ctx.Err(), runErr)
			}
			return output, exitCode, runErr
		}
	}
	combined, err := overlay.PrepareCombinedSession(t.workDir, changes)
	if err != nil {
		return "", -1, fmt.Errorf("verify train: prepare combined overlay: %w", err)
	}
	defer func() { _ = combined.Close() }()

	if t.verificationWrapper != "" && !wrapperTokensAlreadyApplied(t.verificationWrapper, cmdStr) {
		tokens = append(strings.Fields(t.verificationWrapper), tokens...)
	}
	bin, args, dir := combined.WrapCommand(tokens[0], tokens[1:])

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	env := os.Environ()
	if goTmpDir, tmpErr := os.MkdirTemp("", "buckley-train-gotmp-"); tmpErr == nil {
		defer os.RemoveAll(goTmpDir)
		env = replaceEnvironmentValue(env, "GOTMPDIR", goTmpDir)
	}
	if t.verifyChildGOMAXPROCS > 0 {
		env = replaceEnvironmentValue(env, "GOMAXPROCS", strconv.Itoa(t.verifyChildGOMAXPROCS))
	}
	cmd.Env = env

	return runCombinedVerification(ctx, cmd)
}

func quoteCellTrainCommand(tokens []string) string {
	quoted := make([]string, len(tokens))
	for i, token := range tokens {
		quoted[i] = "'" + strings.ReplaceAll(token, "'", "'\\''") + "'"
	}
	return strings.Join(quoted, " ")
}

const combinedVerificationOutputLimit = 64 << 10

// Both verification paths previously merged stdout and stderr. Giving os/exec
// the same writer preserves that ordering and drains both pipes past the cap.
func runCombinedVerification(ctx context.Context, cmd *exec.Cmd) (string, int, error) {
	configureCommandCancellation(cmd)
	capture := commandoutput.NewCapture(combinedVerificationOutputLimit)
	cmd.Stdout, cmd.Stderr = capture, capture
	runErr := cmd.Run()
	output, _ := capture.Finish()
	if runErr != nil {
		// An unsuccessful root can mask ErrWaitDelay from inherited pipes.
		_ = cmd.Cancel()
		if ctx.Err() != nil {
			runErr = errors.Join(ctx.Err(), runErr)
		}
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			return output, exitErr.ExitCode(), runErr
		}
		return output, -1, runErr
	}
	return output, 0, nil
}

var goTestBoolFlags = map[string]bool{
	"-v":        true,
	"-race":     true,
	"-short":    true,
	"-failfast": true,
	"-json":     true,
	"-cover":    true,
	"-benchmem": true,
	"-fullpath": true,
}

var goTestValueFlags = map[string]bool{
	"-count":        true,
	"-timeout":      true,
	"-p":            true,
	"-parallel":     true,
	"-cpu":          true,
	"-tags":         true,
	"-bench":        true,
	"-benchtime":    true,
	"-fuzz":         true,
	"-fuzztime":     true,
	"-covermode":    true,
	"-coverprofile": true,
	"-shuffle":      true,
	"-vet":          true,
	"-skip":         true,
	"-list":         true,
}

func tokenizeTrainCommand(raw string) ([]string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, ";&><`\\\n\r") {
		return nil, false
	}
	var tokens []string
	var cur strings.Builder
	inToken := false
	inSingle := false
	inDouble := false

	flush := func() {
		if inToken {
			tokens = append(tokens, cur.String())
			cur.Reset()
			inToken = false
		}
	}
	isRunRegexValue := func() bool {
		if len(tokens) > 0 && tokens[len(tokens)-1] == "-run" {
			return true
		}
		return strings.HasPrefix(cur.String(), "-run=")
	}

	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			} else {
				if strings.ContainsRune("|()$", rune(c)) && !isRunRegexValue() {
					return nil, false
				}
				cur.WriteByte(c)
			}
			continue
		}
		if inDouble {
			if c == '"' {
				inDouble = false
			} else {
				if strings.ContainsRune("|()$", rune(c)) {
					return nil, false
				}
				cur.WriteByte(c)
			}
			continue
		}
		switch c {
		case ' ', '\t':
			flush()
		case '\'':
			inSingle = true
			inToken = true
		case '"':
			inDouble = true
			inToken = true
		case '|', '(', ')', '$':
			return nil, false
		default:
			inToken = true
			cur.WriteByte(c)
		}
	}
	if inSingle || inDouble {
		return nil, false
	}
	flush()
	return tokens, len(tokens) > 0
}

func parseGoTestTrainCmd(cmdStr string) (goTestTrainCmd, bool) {
	tokens, ok := tokenizeTrainCommand(cmdStr)
	if !ok || len(tokens) < 2 || tokens[0] != "go" || tokens[1] != "test" {
		return goTestTrainCmd{}, false
	}

	var out goTestTrainCmd
	seenRun := false
	pkgSet := make(map[string]bool)

	for i := 2; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			return goTestTrainCmd{}, false
		}
		if tok == "-run" {
			if seenRun || i+1 >= len(tokens) {
				return goTestTrainCmd{}, false
			}
			i++
			pat := tokens[i]
			if pat == "" || strings.ContainsRune(pat, '\'') {
				return goTestTrainCmd{}, false
			}
			out.runPattern = pat
			seenRun = true
			continue
		}
		if strings.HasPrefix(tok, "-run=") {
			if seenRun {
				return goTestTrainCmd{}, false
			}
			pat := strings.TrimPrefix(tok, "-run=")
			if pat == "" || strings.ContainsRune(pat, '\'') {
				return goTestTrainCmd{}, false
			}
			out.runPattern = pat
			seenRun = true
			continue
		}
		if strings.HasPrefix(tok, "-") {
			if strings.HasPrefix(tok, "-exec") || strings.ContainsRune(tok, '\'') {
				return goTestTrainCmd{}, false
			}
			if eq := strings.IndexByte(tok, '='); eq > 0 {
				flagName := tok[:eq]
				if !goTestValueFlags[flagName] && !goTestBoolFlags[flagName] {
					return goTestTrainCmd{}, false
				}
				out.flags = append(out.flags, tok)
				continue
			}
			if goTestValueFlags[tok] {
				if i+1 >= len(tokens) || strings.ContainsRune(tokens[i+1], '\'') {
					return goTestTrainCmd{}, false
				}
				out.flags = append(out.flags, tok+"="+tokens[i+1])
				i++
				continue
			}
			if !goTestBoolFlags[tok] {
				return goTestTrainCmd{}, false
			}
			out.flags = append(out.flags, tok)
			continue
		}
		if strings.ContainsRune(tok, '\'') {
			return goTestTrainCmd{}, false
		}
		pkgSet[tok] = true
	}

	if len(pkgSet) == 0 {
		pkgSet["."] = true
	}
	out.packages = make([]string, 0, len(pkgSet))
	for pkg := range pkgSet {
		out.packages = append(out.packages, pkg)
	}
	sort.Strings(out.packages)
	sort.Strings(out.flags)
	out.flagSig = strings.Join(out.flags, "\x00")
	return goTestTrainCmd{kind: "go", runner: "go test", flags: out.flags, runPattern: out.runPattern, packages: out.packages, flagSig: out.flagSig}, true
}

func parseVerificationTrainCmd(cmdStr string) (goTestTrainCmd, bool) {
	if cmd, ok := parseGoTestTrainCmd(cmdStr); ok {
		return cmd, true
	}
	return parsePolyglotTrainCmd(cmdStr)
}

func parsePolyglotTrainCmd(cmdStr string) (goTestTrainCmd, bool) {
	tokens, ok := tokenizeTrainCommand(cmdStr)
	if !ok || len(tokens) == 0 {
		return goTestTrainCmd{}, false
	}
	out := goTestTrainCmd{kind: "polyglot"}
	i := 0
	switch {
	case tokens[0] == "pytest":
		out.runner = "pytest"
		i = 1
	case len(tokens) >= 3 && tokens[0] == "uv" && tokens[1] == "run" && tokens[2] == "pytest":
		out.runner = "uv run pytest"
		i = 3
	case len(tokens) >= 2 && tokens[0] == "vitest" && tokens[1] == "run":
		out.runner = "vitest run"
		i = 2
	case len(tokens) >= 3 && tokens[0] == "npx" && tokens[1] == "vitest" && tokens[2] == "run":
		out.runner = "npx vitest run"
		i = 3
	case len(tokens) >= 4 && tokens[0] == "pnpm" && tokens[1] == "exec" && tokens[2] == "vitest" && tokens[3] == "run":
		out.runner = "pnpm exec vitest run"
		i = 4
	case len(tokens) >= 3 && tokens[0] == "bunx" && tokens[1] == "vitest" && tokens[2] == "run":
		out.runner = "bunx vitest run"
		i = 3
	case len(tokens) >= 2 && tokens[0] == "bun" && tokens[1] == "test":
		out.runner = "bun test"
		i = 2
	default:
		return goTestTrainCmd{}, false
	}
	python := out.runner == "pytest" || out.runner == "uv run pytest"
	for i < len(tokens) {
		tok := tokens[i]
		if tok == "--" || strings.ContainsAny(tok, "\t\n\r") {
			return goTestTrainCmd{}, false
		}
		if strings.HasPrefix(tok, "-") {
			flag := tok
			if eq := strings.IndexByte(tok, '='); eq >= 0 {
				name, value := tok[:eq], tok[eq+1:]
				if python {
					if name != "--maxfail" && name != "--tb" || value == "" || name == "--tb" && value != "short" && value != "line" && value != "no" {
						return goTestTrainCmd{}, false
					}
					if name == "--maxfail" {
						n, err := strconv.Atoi(value)
						if err != nil || n < 1 {
							return goTestTrainCmd{}, false
						}
					}
				} else if name != "--reporter" || value == "" {
					return goTestTrainCmd{}, false
				}
			} else if tok == "--maxfail" || tok == "--tb" || tok == "--reporter" {
				if i+1 >= len(tokens) || strings.HasPrefix(tokens[i+1], "-") {
					return goTestTrainCmd{}, false
				}
				i++
				value := tokens[i]
				if tok == "--maxfail" {
					n, err := strconv.Atoi(value)
					if err != nil || n < 1 {
						return goTestTrainCmd{}, false
					}
				}
				if tok == "--tb" && value != "short" && value != "line" && value != "no" {
					return goTestTrainCmd{}, false
				}
				flag += "=" + value
			} else if python && (tok == "-q" || tok == "-v" || tok == "-vv" || tok == "-x" || tok == "--no-header") {
			} else if !python && (tok == "--bail" || tok == "--silent") {
			} else {
				return goTestTrainCmd{}, false
			}
			out.flags = append(out.flags, flag)
			i++
			continue
		}
		if strings.ContainsAny(tok, " \t\n\r") || strings.HasPrefix(tok, "-") {
			return goTestTrainCmd{}, false
		}
		ext := strings.ToLower(filepath.Ext(tok))
		if python {
			if ext != ".py" {
				return goTestTrainCmd{}, false
			}
		} else if !slices.Contains([]string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts"}, ext) {
			return goTestTrainCmd{}, false
		}
		out.targets = append(out.targets, tok)
		i++
	}
	if len(out.targets) == 0 {
		return goTestTrainCmd{}, false
	}
	sort.Strings(out.flags)
	sort.Strings(out.targets)
	out.targets = slices.Compact(out.targets)
	out.flagSig = strings.Join(out.flags, "\x00")
	return out, true
}

func mergePolyglotTrainCmds(cmds []goTestTrainCmd) (string, bool) {
	if len(cmds) == 0 || cmds[0].kind != "polyglot" {
		return "", false
	}
	flagSig := cmds[0].flagSig
	targetSet := make(map[string]bool)
	for _, cmd := range cmds {
		if cmd.kind != "polyglot" || cmd.runner != cmds[0].runner || cmd.flagSig != flagSig {
			return "", false
		}
		for _, target := range cmd.targets {
			targetSet[target] = true
		}
	}
	targets := make([]string, 0, len(targetSet))
	for target := range targetSet {
		targets = append(targets, target)
	}
	sort.Strings(targets)
	parts := strings.Fields(cmds[0].runner)
	parts = append(parts, cmds[0].flags...)
	parts = append(parts, targets...)
	return strings.Join(parts, " "), true
}
func mergeGoTestTrainCmds(cmds []goTestTrainCmd) (string, bool) {
	if len(cmds) == 0 {
		return "", false
	}
	baseSig := cmds[0].flagSig
	pkgSet := make(map[string]bool)
	runSet := make(map[string]bool)
	allHaveRun := true

	for _, c := range cmds {
		if c.flagSig != baseSig {
			return "", false
		}
		for _, pkg := range c.packages {
			pkgSet[pkg] = true
		}
		if c.runPattern == "" {
			allHaveRun = false
		} else {
			runSet[c.runPattern] = true
		}
	}

	pkgs := make([]string, 0, len(pkgSet))
	for pkg := range pkgSet {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	// Strip subsumed packages if ./... is present.
	if slices.Contains(pkgs, "./...") {
		pkgs = []string{"./..."}
	}

	var parts []string
	parts = append(parts, "go", "test")
	parts = append(parts, pkgs...)
	parts = append(parts, cmds[0].flags...)

	if allHaveRun && len(runSet) > 0 {
		runs := make([]string, 0, len(runSet))
		for r := range runSet {
			runs = append(runs, r)
		}
		sort.Strings(runs)
		if len(runs) == 1 {
			parts = append(parts, "-run", "'"+runs[0]+"'")
		} else {
			wrapped := make([]string, len(runs))
			allAnchored := true
			for i, r := range runs {
				wrapped[i] = "(" + r + ")"
				if !strings.HasPrefix(r, "^") || !strings.HasSuffix(r, "$") {
					allAnchored = false
				}
			}
			combined := "(?:" + strings.Join(wrapped, "|") + ")"
			if allAnchored {
				combined = "^(?:" + strings.Join(wrapped, "|") + ")$"
			}
			parts = append(parts, "-run", "'"+combined+"'")
		}
	}
	return strings.Join(parts, " "), true
}

func (t *swarmVerifyTrain) goModulePath() string {
	t.moduleOnce.Do(func() {
		if strings.TrimSpace(t.workDir) == "" {
			return
		}
		data, err := os.ReadFile(filepath.Join(t.workDir, "go.mod"))
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "module ") {
				fields := strings.Fields(trimmed)
				if len(fields) >= 2 {
					t.modulePath = strings.Trim(fields[1], `"`)
				}
				return
			}
		}
	})
	return t.modulePath
}

func parseGoTestPackageResults(output string) (okPkgs, failPkgs map[string]bool) {
	okPkgs = make(map[string]bool)
	failPkgs = make(map[string]bool)
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "ok\t") || strings.HasPrefix(trimmed, "ok "):
			fields := strings.Fields(trimmed)
			if len(fields) >= 2 {
				okPkgs[fields[1]] = true
			}
		case strings.HasPrefix(trimmed, "FAIL\t") || strings.HasPrefix(trimmed, "FAIL "):
			fields := strings.Fields(trimmed)
			if len(fields) >= 2 {
				failPkgs[fields[1]] = true
			}
		case strings.HasPrefix(trimmed, "# "):
			fields := strings.Fields(trimmed)
			if len(fields) >= 2 {
				failPkgs[fields[1]] = true
			}
		}
	}
	return okPkgs, failPkgs
}

func resolveTicketImportPaths(tk *swarmVerifyTrainTicket, modulePath string) ([]string, bool) {
	if tk == nil || len(tk.cmd.packages) == 0 || modulePath == "" {
		return nil, false
	}
	imports := make([]string, 0, len(tk.cmd.packages))
	for _, pkg := range tk.cmd.packages {
		clean := strings.TrimSpace(pkg)
		if clean == "" || strings.Contains(clean, "...") {
			return nil, false
		}
		if clean == "." {
			imports = append(imports, modulePath)
			continue
		}
		rel := strings.TrimPrefix(clean, "./")
		rel = strings.TrimSuffix(rel, "/")
		if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
			return nil, false
		}
		imports = append(imports, modulePath+"/"+rel)
	}
	return imports, true
}

func ticketModifiedProdGoFile(tk *swarmVerifyTrainTicket) bool {
	for _, ch := range tk.changes {
		rel := strings.TrimSpace(ch.RelPath)
		if strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go") {
			return true
		}
	}
	return false
}

// creditPartialTrainPasses returns disjoint tickets whose packages all passed
// in a failed combined `go test` output, provided no failing/uncredited ticket
// modified a non-test `.go` file. Otherwise it falls back conservatively so
// every worker retries in isolation.
func creditPartialTrainPasses(group []*swarmVerifyTrainTicket, modulePath, out string) (credited, retry []*swarmVerifyTrainTicket) {
	if modulePath == "" || len(group) < 2 {
		return nil, group
	}
	seenPkgs := make(map[string]bool)
	ticketImports := make([][]string, len(group))
	for i, tk := range group {
		imps, ok := resolveTicketImportPaths(tk, modulePath)
		if !ok {
			return nil, group
		}
		for _, imp := range imps {
			if seenPkgs[imp] {
				return nil, group
			}
			seenPkgs[imp] = true
		}
		ticketImports[i] = imps
	}

	okPkgs, failPkgs := parseGoTestPackageResults(out)
	for i, tk := range group {
		passed := true
		for _, imp := range ticketImports[i] {
			if !okPkgs[imp] || failPkgs[imp] {
				passed = false
				break
			}
		}
		if passed {
			credited = append(credited, tk)
			continue
		}
		if ticketModifiedProdGoFile(tk) {
			return nil, group
		}
		retry = append(retry, tk)
	}
	if len(credited) == 0 {
		return nil, group
	}
	return credited, retry
}

func extractVerificationCommandArg(rawArgs string, fallback string) string {
	normalized, err := toolargs.NormalizeObject(rawArgs)
	if err == nil {
		var parsed map[string]any
		if uerr := json.Unmarshal([]byte(normalized), &parsed); uerr == nil {
			if cmd, ok := parsed["command"].(string); ok && strings.TrimSpace(cmd) != "" {
				return strings.TrimSpace(cmd)
			}
		}
	}
	return strings.TrimSpace(fallback)
}
