package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/target/local"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
)

func runEusociaCommand(args []string) error {
	return runEusociaCLI(args, os.Stdout, os.Stderr)
}

func runEusociaCLI(args []string, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printEusociaUsage(stdout)
		return nil
	}
	switch args[0] {
	case "check":
		return runEusociaCheck(args[1:], stdout, stderr)
	case "fmt":
		return runEusociaFmt(args[1:], stdout)
	case "migrate":
		return runEusociaMigrate(args[1:], stdout)
	case "emit":
		return runEusociaEmit(args[1:], stdout, stderr)
	case "explain":
		return runEusociaExplain(args[1:], stdout, stderr)
	case "history":
		return runEusociaHistory(args[1:], stdout)
	case "sunset":
		return runEusociaSunset(args[1:], stdout)
	case "run":
		return runEusociaExec(args[1:], stdout, stderr)
	default:
		printEusociaUsage(stderr)
		return fmt.Errorf("unknown eusocia subcommand %q", args[0])
	}
}

func printEusociaUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: buckley eusocia <subcommand> [options]

Subcommands:
  check [--allow-sunset] [--format text|json] <file.eus>
  fmt [--check|-w] <file.eus>
  migrate [-o|--output FILE] <file.json>
  emit [--target buckley-swarm-json|eusocia-ir-json|github-actions] [--allow-sunset] [-o FILE] <file.eus>
  explain [--allow-sunset] [--format text|json] <file.eus>
  history [--dir DIR] [--pipeline NAME] [--env HASH] [--format text|json]
  history compact [--dir DIR] --pipeline NAME [--keep-runs N] [--keep-for DUR]
  sunset [--dir DIR] [--pipeline NAME] --reason TEXT [--replaced-by PATH] [--archive-source hash|compressed|full] [--prune-source] <file.eus>
  run [--dir DIR] [--history-dir DIR] [--lockfile FILE] [--pipeline NAME] [--allow-sunset] [--format text|json] <file.eus>
`)
}

type eusFlagSpec struct {
	name     string
	aliases  []string
	hasValue bool
}

type eusParsedFlags struct {
	vals        map[string][]string
	bools       map[string]bool
	positionals []string
	help        bool
}

func (p eusParsedFlags) get(name string) string {
	vs := p.vals[name]
	if len(vs) == 0 {
		return ""
	}
	return vs[len(vs)-1]
}

func parseEusFlags(args []string, specs []eusFlagSpec) (eusParsedFlags, error) {
	out := eusParsedFlags{
		vals:  make(map[string][]string),
		bools: make(map[string]bool),
	}
	byName := make(map[string]eusFlagSpec, len(specs)*2)
	for _, s := range specs {
		byName[s.name] = s
		for _, a := range s.aliases {
			byName[a] = s
		}
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-h" || arg == "--help" {
			out.help = true
			return out, nil
		}
		if arg == "--" {
			out.positionals = append(out.positionals, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			out.positionals = append(out.positionals, arg)
			continue
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(arg, "--"), "-")
		name, inlineVal, hasInline := strings.Cut(trimmed, "=")
		spec, ok := byName[name]
		if !ok {
			return out, fmt.Errorf("unknown flag %q", arg)
		}
		if spec.hasValue {
			if hasInline {
				out.vals[spec.name] = append(out.vals[spec.name], inlineVal)
				continue
			}
			if i+1 >= len(args) {
				return out, fmt.Errorf("flag --%s requires a value", spec.name)
			}
			i++
			out.vals[spec.name] = append(out.vals[spec.name], args[i])
		} else {
			out.bools[spec.name] = true
		}
	}
	return out, nil
}

func writeEusDiags(w io.Writer, diags []eusocia.Diagnostic) {
	for _, d := range diags {
		if d.Code != "" {
			fmt.Fprintf(w, "%s[%s]: %s\n", d.Severity, d.Code, d.Message)
		} else {
			fmt.Fprintf(w, "%s: %s\n", d.Severity, d.Message)
		}
	}
}

func runEusociaCheck(args []string, stdout, stderr io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "allow-sunset", aliases: []string{"allow_sunset"}},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	if len(pf.positionals) != 1 {
		return fmt.Errorf("usage: buckley eusocia check [--allow-sunset] [--format text|json] <file.eus>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}

	file := pf.positionals[0]
	src, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	res, lowerErr := pkgeusocia.LowerEUSToJSON(file, src, pkgeusocia.LowerOptions{
		AllowSunset: pf.bools["allow-sunset"],
		CheckClaims: true,
	})
	diags := res.Diagnostics
	if diags == nil {
		diags = []eusocia.Diagnostic{}
	}

	if format == "json" {
		payload := struct {
			File        string               `json:"file"`
			Valid       bool                 `json:"valid"`
			Diagnostics []eusocia.Diagnostic `json:"diagnostics"`
		}{
			File:        file,
			Valid:       lowerErr == nil && !eusocia.HasErrors(diags),
			Diagnostics: diags,
		}
		enc, merr := json.MarshalIndent(payload, "", "  ")
		if merr != nil {
			return merr
		}
		fmt.Fprintln(stdout, string(enc))
		if lowerErr != nil || eusocia.HasErrors(diags) {
			return fmt.Errorf("check failed")
		}
		return nil
	}

	writeEusDiags(stderr, diags)
	if lowerErr != nil && !eusocia.HasErrors(diags) {
		return lowerErr
	}
	if eusocia.HasErrors(diags) {
		return fmt.Errorf("check failed")
	}
	fmt.Fprintf(stdout, "%s: ok (%d diagnostics)\n", file, len(diags))
	return nil
}

func runEusociaFmt(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "check"},
		{name: "write", aliases: []string{"w"}},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	if len(pf.positionals) != 1 {
		return fmt.Errorf("usage: buckley eusocia fmt [--check|-w] <file.eus>")
	}
	file := pf.positionals[0]
	src, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	if pf.bools["check"] {
		alreadyFormatted, err := compile.CheckFormat(src)
		if err != nil {
			return err
		}
		if !alreadyFormatted {
			return fmt.Errorf("%s: needs formatting", file)
		}
		return nil
	}
	formatted, err := compile.Format(src)
	if err != nil {
		return err
	}
	if pf.bools["write"] {
		return os.WriteFile(file, formatted, 0o644)
	}
	_, err = stdout.Write(formatted)
	return err
}

func runEusociaMigrate(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "output", aliases: []string{"o"}, hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	if len(pf.positionals) != 1 {
		return fmt.Errorf("usage: buckley eusocia migrate [-o FILE] <file.json>")
	}
	src, err := os.ReadFile(pf.positionals[0])
	if err != nil {
		return fmt.Errorf("read %s: %w", pf.positionals[0], err)
	}
	eusBytes, err := pkgeusocia.MigrateJSONToEUS(src)
	if err != nil {
		return err
	}
	if outPath := pf.get("output"); outPath != "" {
		return os.WriteFile(outPath, eusBytes, 0o644)
	}
	_, err = stdout.Write(eusBytes)
	return err
}

func runEusociaEmit(args []string, stdout, stderr io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "target", hasValue: true},
		{name: "allow-sunset", aliases: []string{"allow_sunset"}},
		{name: "output", aliases: []string{"o"}, hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	if len(pf.positionals) != 1 {
		return fmt.Errorf("usage: buckley eusocia emit [--target NAME] [--allow-sunset] [-o FILE] <file.eus>")
	}
	file := pf.positionals[0]
	target := pf.get("target")
	if target == "" {
		target = "buckley-swarm-json"
	}

	var outData []byte
	switch target {
	case "buckley-swarm-json":
		src, rerr := os.ReadFile(file)
		if rerr != nil {
			return fmt.Errorf("read %s: %w", file, rerr)
		}
		res, lerr := pkgeusocia.LowerEUSToJSON(file, src, pkgeusocia.LowerOptions{
			AllowSunset: pf.bools["allow-sunset"],
			CheckClaims: true,
		})
		writeEusDiags(stderr, res.Diagnostics)
		if lerr != nil {
			return lerr
		}
		outData = append(res.JSON, '\n')
	case "eusocia-ir-json", "github-actions":
		ir, diags, cerr := compile.File(file, compile.Options{
			Dialects:    []eusocia.Dialect{pkgeusocia.BuckleyDialect()},
			AllowSunset: pf.bools["allow-sunset"],
			TargetName:  target,
		})
		if cerr != nil {
			return cerr
		}
		writeEusDiags(stderr, diags)
		if eusocia.HasErrors(diags) {
			return fmt.Errorf("emit %s failed", target)
		}
		var buf bytes.Buffer
		ediags, eerr := compile.EmitTarget(ir, target, &buf)
		writeEusDiags(stderr, ediags)
		if eerr != nil {
			return eerr
		}
		if eusocia.HasErrors(ediags) {
			return fmt.Errorf("emit %s failed", target)
		}
		outData = buf.Bytes()
	default:
		return fmt.Errorf("unknown emit target %q: expected buckley-swarm-json, eusocia-ir-json, or github-actions", target)
	}

	if outPath := pf.get("output"); outPath != "" {
		return os.WriteFile(outPath, outData, 0o644)
	}
	_, err = stdout.Write(outData)
	return err
}

func runEusociaExplain(args []string, stdout, stderr io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "allow-sunset", aliases: []string{"allow_sunset"}},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	if len(pf.positionals) != 1 {
		return fmt.Errorf("usage: buckley eusocia explain [--allow-sunset] [--format text|json] <file.eus>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	ir, diags, err := compile.File(pf.positionals[0], compile.Options{
		Dialects:    []eusocia.Dialect{pkgeusocia.BuckleyDialect()},
		AllowSunset: pf.bools["allow-sunset"],
	})
	if err != nil {
		return err
	}
	writeEusDiags(stderr, diags)
	if eusocia.HasErrors(diags) {
		return fmt.Errorf("explain failed")
	}
	if format == "json" {
		data, err := compile.ExplainJSON(ir)
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	txt, err := compile.ExplainText(ir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, strings.TrimRight(txt, "\n"))
	return err
}

func runEusociaHistory(args []string, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "compact" {
		return runEusociaHistoryCompact(args[1:], stdout)
	}
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "env", aliases: []string{"env-fingerprint"}, hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	if len(pf.positionals) != 0 {
		return fmt.Errorf("unexpected argument %q", pf.positionals[0])
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	dir := pf.get("dir")
	if dir == "" {
		dir = filepath.Join(".", ".eusocia", "history")
	}
	store, err := history.NewStore(dir)
	if err != nil {
		return err
	}
	res, err := store.Query(history.QueryFilter{
		PipelineID:     pf.get("pipeline"),
		EnvFingerprint: pf.get("env"),
	})
	if err != nil {
		return err
	}
	if format == "json" {
		data, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	if p := pf.get("pipeline"); p != "" {
		fmt.Fprintf(stdout, "Pipeline: %s\n", p)
	}
	fmt.Fprintf(stdout, "Runs: %d\n", res.TotalRuns)
	fmt.Fprintf(stdout, "Passed: %d\n", res.SuccessCount)
	fmt.Fprintf(stdout, "Failed: %d\n", res.DomainFailCount+res.InfraFailCount)
	fmt.Fprintf(stdout, "Total duration: p50=%dms p95=%dms p99=%dms min=%dms max=%dms mean=%.1fms\n",
		res.TotalDuration.P50MS, res.TotalDuration.P95MS, res.TotalDuration.P99MS,
		res.TotalDuration.MinMS, res.TotalDuration.MaxMS, res.TotalDuration.MeanMS)
	fmt.Fprintln(stdout, "Environments:")
	for _, env := range res.Environments {
		fmt.Fprintf(stdout, "  - fingerprint=%s target=%s os=%s arch=%s\n",
			env.Fingerprint, env.Target, env.OS, env.Arch)
	}
	fmt.Fprintln(stdout, "Step rollups:")
	kinds := make([]string, 0, len(res.StepRollups))
	for k := range res.StepRollups {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		sr := res.StepRollups[k]
		fmt.Fprintf(stdout, "  %s: count=%d pass=%d fail=%d p50=%dms\n",
			k, sr.Count, sr.PassCount, sr.FailCount, sr.Duration.P50MS)
	}
	fmt.Fprintf(stdout, "Sunsets: %d\n", len(res.Sunsets))
	for _, s := range res.Sunsets {
		fmt.Fprintf(stdout, "  - pipeline=%s digest=%s reason=%q replaced_by=%s runs=%d\n",
			s.PipelineID, s.SourceDigest, s.Reason, s.ReplacedBy, s.TotalRuns)
	}
	return nil
}

func runEusociaHistoryCompact(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "keep-runs", hasValue: true},
		{name: "keep-for", hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	pipeline := strings.TrimSpace(pf.get("pipeline"))
	if pipeline == "" {
		return fmt.Errorf("usage: buckley eusocia history compact [--dir DIR] --pipeline NAME [--keep-runs N] [--keep-for DUR]")
	}
	var pol eusocia.RetentionPolicy
	if kr := pf.get("keep-runs"); kr != "" {
		n, perr := strconv.Atoi(kr)
		if perr != nil || n < 0 {
			return fmt.Errorf("invalid --keep-runs %q", kr)
		}
		pol.KeepDetailedRuns = n
	}
	if kf := pf.get("keep-for"); kf != "" {
		dur, derr := parseEusDuration(kf)
		if derr != nil || dur < 0 {
			return fmt.Errorf("invalid --keep-for %q", kf)
		}
		pol.KeepDetailedFor = dur
	}
	dir := pf.get("dir")
	if dir == "" {
		dir = filepath.Join(".", ".eusocia", "history")
	}
	store, err := history.NewStore(dir)
	if err != nil {
		return err
	}
	rep, err := store.Compact(pipeline, pol, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Pipeline: %s\n", rep.PipelineID)
	fmt.Fprintf(stdout, "RunsCompacted: %d\n", rep.RunsCompacted)
	fmt.Fprintf(stdout, "RollupsUpdated: %d\n", rep.RollupsUpdated)
	fmt.Fprintf(stdout, "BytesReclaimed: %d\n", rep.BytesReclaimed)
	return nil
}

func parseEusDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if strings.HasSuffix(s, "d") && len(s) > 1 {
		days, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err != nil {
			return 0, err
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	return time.ParseDuration(s)
}

func runEusociaSunset(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "reason", hasValue: true},
		{name: "replaced-by", aliases: []string{"replaced_by"}, hasValue: true},
		{name: "archive-source", aliases: []string{"archive_source"}, hasValue: true},
		{name: "prune-source", aliases: []string{"prune_source"}},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	if len(pf.positionals) != 1 {
		return fmt.Errorf("usage: buckley eusocia sunset [--dir DIR] [--pipeline NAME] --reason TEXT <file.eus>")
	}
	reason := strings.TrimSpace(pf.get("reason"))
	if reason == "" {
		return fmt.Errorf("--reason is required")
	}
	mode := eusocia.ArchiveHash
	if am := strings.TrimSpace(pf.get("archive-source")); am != "" {
		switch eusocia.ArchiveSourceMode(am) {
		case eusocia.ArchiveHash, eusocia.ArchiveCompressed, eusocia.ArchiveFull:
			mode = eusocia.ArchiveSourceMode(am)
		default:
			return fmt.Errorf("invalid --archive-source %q: want hash, compressed, or full", am)
		}
	}
	file := pf.positionals[0]
	pipeline := strings.TrimSpace(pf.get("pipeline"))
	if pipeline == "" {
		ir, _, _ := compile.File(file, compile.Options{Dialects: []eusocia.Dialect{pkgeusocia.BuckleyDialect()}, AllowSunset: true})
		pipeline = pkgeusocia.PipelineName(ir, file)
	}
	dir := pf.get("dir")
	if dir == "" {
		dir = filepath.Join(".", ".eusocia", "history")
	}
	store, err := history.NewStore(dir)
	if err != nil {
		return err
	}
	rep, err := store.Sunset(history.SunsetOptions{
		PipelineID:  pipeline,
		SourcePath:  file,
		Reason:      reason,
		ReplacedBy:  pf.get("replaced-by"),
		ArchiveMode: mode,
		PruneSource: pf.bools["prune-source"],
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Pipeline: %s\n", rep.Record.PipelineID)
	fmt.Fprintf(stdout, "SourceDigest: %s\n", rep.Record.SourceDigest)
	fmt.Fprintf(stdout, "RunsFolded: %d\n", rep.RunsFolded)
	fmt.Fprintf(stdout, "BytesReclaimed: %d\n", rep.BytesReclaimed)
	fmt.Fprintf(stdout, "SourcePruned: %t\n", rep.SourcePruned)
	return nil
}

func runEusociaExec(args []string, stdout, stderr io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "lockfile", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "allow-sunset", aliases: []string{"allow_sunset"}},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	if len(pf.positionals) != 1 {
		return fmt.Errorf("usage: buckley eusocia run [--dir DIR] [--history-dir DIR] [--lockfile FILE] [--pipeline NAME] [--allow-sunset] [--format text|json] <file.eus>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	file := pf.positionals[0]
	ir, diags, err := compile.File(file, compile.Options{
		Dialects:    []eusocia.Dialect{pkgeusocia.BuckleyDialect()},
		AllowSunset: pf.bools["allow-sunset"],
		TargetName:  local.TargetID,
	})
	if err != nil {
		return err
	}
	writeEusDiags(stderr, diags)
	if eusocia.HasErrors(diags) {
		return fmt.Errorf("compile failed")
	}
	plan, ldiags := local.NewTarget().Lower(ir, eusocia.LowerOptions{})
	writeEusDiags(stderr, ldiags)
	if eusocia.HasErrors(ldiags) {
		return fmt.Errorf("lower failed")
	}
	workDir := pf.get("dir")
	if workDir == "" {
		workDir = "."
	}
	pipelineID := strings.TrimSpace(pf.get("pipeline"))
	if pipelineID == "" {
		pipelineID = pkgeusocia.PipelineName(ir, file)
	}
	exec := local.NewExecutor(local.LocalOptions{
		PipelineID:   pipelineID,
		SourcePath:   file,
		LockfilePath: pf.get("lockfile"),
		AllowSunset:  pf.bools["allow-sunset"],
	})
	receipt, execErr := exec.Execute(context.Background(), plan, eusocia.Runtime{
		WorkDir:    workDir,
		HistoryDir: pf.get("history-dir"),
		Env:        os.Getenv,
	})
	if format == "json" && receipt.RunID != "" {
		data, merr := json.MarshalIndent(receipt, "", "  ")
		if merr == nil {
			_, _ = stdout.Write(append(data, '\n'))
		}
		if execErr != nil {
			return execErr
		}
		if !receipt.Succeeded {
			return fmt.Errorf("run %s failed", receipt.RunID)
		}
		return nil
	}
	if execErr != nil {
		return execErr
	}
	if format == "json" {
		data, err := json.MarshalIndent(receipt, "", "  ")
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	fmt.Fprintf(stdout, "RunID: %s\nTarget: %s\nSucceeded: %t\n", receipt.RunID, receipt.TargetID, receipt.Succeeded)
	if receipt.Diagnostic != nil {
		fmt.Fprintf(stdout, "Pipeline: %s\nStatus: %s\nDuration: %dms\n",
			receipt.Diagnostic.PipelineID, receipt.Diagnostic.Status, receipt.Diagnostic.TotalDurationMS)
	}
	if !receipt.Succeeded {
		return fmt.Errorf("run %s failed", receipt.RunID)
	}
	return nil
}
