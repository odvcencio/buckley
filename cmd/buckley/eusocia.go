package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/odvcencio/cells"
	"github.com/odvcencio/cells/eusociacell"
	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/cache"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/tool/builtin"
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
	case "emit":
		return runEusociaEmit(args[1:], stdout, stderr)
	case "explain":
		return runEusociaExplain(args[1:], stdout, stderr)
	case "history":
		return runEusociaHistory(args[1:], stdout)
	case "cache":
		return runEusociaCache(args[1:], stdout)
	case "sunset":
		return runEusociaSunset(args[1:], stdout)
	case "run":
		return runEusociaExec(args[1:], stdout, stderr)
	case "conduct":
		return runEusociaConduct(args[1:], stdout, stderr)
	case "runs":
		return runEusociaRuns(args[1:], stdout)
	case "status":
		return runEusociaStatus(args[1:], stdout)
	case "pause":
		return runEusociaPause(args[1:], stdout)
	case "stop", "cancel":
		return runEusociaStop(args[1:], stdout)
	case "resume":
		return runEusociaResume(args[1:], stdout, stderr)
	case "approve":
		return runEusociaApprove(args[1:], stdout)
	case "signal":
		return runEusociaSignal(args[1:], stdout)
	case "templates":
		return runEusociaTemplates(args[1:], stdout)
	default:
		printEusociaUsage(stderr)
		return fmt.Errorf("unknown eusocia subcommand %q", args[0])
	}
}

func printEusociaUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: buckley eusocia <subcommand> [options]

Subcommands:
  check [--dir DIR] [--allow-sunset] [--param K=V]... [--format text|json] <file.eus|@template>
  fmt [--check|-w] <file.eus|@template>
  emit [--target eusocia-ir-json|github-actions|slurm|ax] [--allow-sunset] [--param K=V]... [-o FILE] <file.eus|@template>
  explain [--dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--allow-sunset] [--param K=V]... [--format text|json] <file.eus|@template>
  templates [--format text|json]
  history [--dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--env HASH] [--format text|json]
  history compact [--dir DIR] [--history-dir DIR] [--backend corkscrew|json] --pipeline NAME [--keep-runs N] [--keep-for DUR]
  history search [--dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--env HASH] [--kind run|sunset|resolution] [--limit N] [--format text|json] <query>
  history compare [--dir DIR] [--history-dir DIR] [--backend corkscrew|json] --pipeline NAME (--from-plan A --to-plan B | --from-env A --to-env B) [--format text|json]
  history at [--dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--env HASH] --at RFC3339 [--format text|json]
  history flush [--dir DIR] [--history-dir DIR] [--backend corkscrew|json]
  history recall [--dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--limit N] [--format text|json] <query>
  cache gc [--dir DIR] [--max-age DUR]
  sunset [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] --reason TEXT [--replaced-by PATH] [--archive-source hash|compressed|full] [--prune-source] <file.eus>
  run [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--cache-dir DIR] [--cache-digest sha256|stat|merkle] [--workspace-digest auto|git|stat|full|none] [--zero-copy-artifacts] [--no-cache] [--refresh-cache] [--lockfile FILE] [--pipeline NAME] [--param K=V]... [--allow-sunset] [--format text|json] <file.eus|@template>
  conduct [--dir DIR] [--max-waves N] [--escalation-model MODEL] [--tournament-on-retry] [--verify-timeout-seconds N] [--dry-run] [--format text|json] <file.eus|@template>
  runs [--dir DIR] [--runs-dir DIR] [--status waiting|running|ok|failed] [--pipeline NAME] [--format text|json]
  status [--dir DIR] [--runs-dir DIR] [--events] [--format text|json] <run-or-swarm-id>
  pause [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-or-swarm-id>
  stop [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-or-swarm-id>
  cancel [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-or-swarm-id>
  resume [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--cache-dir DIR] [--cache-digest sha256|stat|merkle] [--workspace-digest auto|git|stat|full|none] [--zero-copy-artifacts] [--allow-patch] [--no-cache] [--refresh-cache] [--lockfile FILE] [--pipeline NAME] [--param K=V]... [--allow-sunset] [--format text|json] <run-or-swarm-id> [file.eus|@template]
  approve [--dir DIR] [--runs-dir DIR] [--node ID] [--decision approve|reject] [--reason TEXT] [--by NAME] [--format text|json] <run-id>
  signal [--dir DIR] [--runs-dir DIR] [--payload TEXT] [--format text|json] <run-id> <signal-name>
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
	if w == nil || len(diags) == 0 {
		return
	}
	const maxDiagLines = 8
	printed := 0
	omitted := 0
	prevCode := ""
	for _, d := range diags {
		if prevCode == "EUS1001" && d.Code == "EUS1001" {
			omitted++
			continue
		}
		prevCode = d.Code
		if printed >= maxDiagLines {
			omitted++
			continue
		}
		fmt.Fprintln(w, d.Format())
		printed++
	}
	if omitted > 0 {
		fmt.Fprintf(w, "... (%d additional or duplicate diagnostics omitted)\n", omitted)
	}
}

func readEusSource(ref string) (name string, src []byte, isTemplate bool, err error) {
	if tplName, tplSrc, ok, rerr := pkgeusocia.ResolveTemplate(ref); ok {
		return tplName, tplSrc, true, rerr
	}
	data, rerr := os.ReadFile(ref)
	if rerr != nil {
		return ref, nil, false, fmt.Errorf("read %s: %w", ref, rerr)
	}
	return ref, data, false, nil
}

func runEusociaTemplates(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "format", hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	templates := pkgeusocia.ListTemplates()
	if format == "json" {
		type jsonTemplate struct {
			Name        string `json:"name"`
			Ref         string `json:"ref"`
			Description string `json:"description"`
		}
		items := make([]jsonTemplate, 0, len(templates))
		for _, t := range templates {
			items = append(items, jsonTemplate{
				Name:        t.Name,
				Ref:         "@" + t.Name,
				Description: t.Description,
			})
		}
		enc, merr := json.MarshalIndent(items, "", "  ")
		if merr != nil {
			return merr
		}
		_, err = stdout.Write(append(enc, '\n'))
		return err
	}
	for _, t := range templates {
		fmt.Fprintf(stdout, "@%s\t%s\n", t.Name, t.Description)
	}
	return nil
}

func parseEusParams(raws []string) (map[string]eusocia.Value, error) {
	if len(raws) == 0 {
		return nil, nil
	}
	out := make(map[string]eusocia.Value, len(raws))
	for _, raw := range raws {
		idx := strings.IndexByte(raw, '=')
		if idx <= 0 {
			return nil, fmt.Errorf("invalid --param %q: expected KEY=VALUE", raw)
		}
		key := strings.TrimSpace(raw[:idx])
		if key == "" {
			return nil, fmt.Errorf("invalid --param %q: empty key", raw)
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("duplicate --param %q", key)
		}
		val, err := parseEusParamValue(raw[idx+1:])
		if err != nil {
			return nil, fmt.Errorf("invalid --param %q: %w", raw, err)
		}
		out[key] = val
	}
	return out, nil
}

func parseEusParamValue(raw string) (eusocia.Value, error) {
	trimmed := strings.TrimSpace(raw)
	switch trimmed {
	case "true":
		return eusocia.Value{Kind: eusocia.ValueBool, Bool: true}, nil
	case "false":
		return eusocia.Value{Kind: eusocia.ValueBool, Bool: false}, nil
	}
	if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil && trimmed != "" && trimmed[0] != '+' {
		return eusocia.Value{Kind: eusocia.ValueInt, Int: n}, nil
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		dec := json.NewDecoder(strings.NewReader(trimmed))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return eusocia.Value{}, fmt.Errorf("parse JSON value: %w", err)
		}
		return jsonAnyToEusVal(v)
	}
	return eusocia.Value{Kind: eusocia.ValueString, String: raw}, nil
}

func jsonAnyToEusVal(v any) (eusocia.Value, error) {
	switch tv := v.(type) {
	case bool:
		return eusocia.Value{Kind: eusocia.ValueBool, Bool: tv}, nil
	case json.Number:
		s := tv.String()
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return eusocia.Value{Kind: eusocia.ValueInt, Int: n}, nil
		}
		return eusocia.Value{Kind: eusocia.ValueDecimal, Decimal: s}, nil
	case string:
		return eusocia.Value{Kind: eusocia.ValueString, String: tv}, nil
	case []any:
		list := make([]eusocia.Value, 0, len(tv))
		for _, elem := range tv {
			ev, err := jsonAnyToEusVal(elem)
			if err != nil {
				return eusocia.Value{}, err
			}
			list = append(list, ev)
		}
		return eusocia.Value{Kind: eusocia.ValueList, List: list}, nil
	case map[string]any:
		m := make(map[string]eusocia.Value, len(tv))
		for k, elem := range tv {
			ev, err := jsonAnyToEusVal(elem)
			if err != nil {
				return eusocia.Value{}, err
			}
			m[k] = ev
		}
		return eusocia.Value{Kind: eusocia.ValueMap, Map: m}, nil
	case nil:
		return eusocia.Value{Kind: eusocia.ValueString, String: ""}, nil
	default:
		return eusocia.Value{}, fmt.Errorf("unsupported JSON parameter type %T", v)
	}
}

func openEusHistoryStore(dir, backend string) (*history.Store, error) {
	if strings.TrimSpace(dir) == "" {
		dir = filepath.Join(".", ".eusocia", "history")
	}
	return history.NewStoreWithBackend(dir, history.BackendKind(strings.TrimSpace(backend)))
}

func openEusHistoryStoreForFlags(pf eusParsedFlags) (*history.Store, error) {
	if hd := strings.TrimSpace(pf.get("history-dir")); hd != "" {
		return openEusHistoryStore(hd, pf.get("backend"))
	}
	return openEusHistoryStore(pf.get("dir"), pf.get("backend"))
}

func runEusociaCheck(args []string, stdout, stderr io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "allow-sunset", aliases: []string{"allow_sunset"}},
		{name: "param", hasValue: true},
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
		return fmt.Errorf("usage: buckley eusocia check [--dir DIR] [--allow-sunset] [--param K=V]... [--format text|json] <file.eus|@template>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	params, err := parseEusParams(pf.vals["param"])
	if err != nil {
		return err
	}

	file := pf.positionals[0]
	srcName, src, _, rerr := readEusSource(file)
	if rerr != nil {
		return rerr
	}
	res, compileErr := pkgeusocia.CompileEUS(srcName, src, pkgeusocia.CompileOptions{
		AllowSunset: pf.bools["allow-sunset"],
		CheckClaims: true,
		WorkDir:     pf.get("dir"),
		Params:      params,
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
			Valid:       compileErr == nil && !eusocia.HasErrors(diags),
			Diagnostics: diags,
		}
		enc, merr := json.MarshalIndent(payload, "", "  ")
		if merr != nil {
			return merr
		}
		fmt.Fprintln(stdout, string(enc))
		if compileErr != nil || eusocia.HasErrors(diags) {
			return fmt.Errorf("check failed")
		}
		return nil
	}

	writeEusDiags(stderr, diags)
	if compileErr != nil && !eusocia.HasErrors(diags) {
		return compileErr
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
	_, src, isTemplate, err := readEusSource(file)
	if err != nil {
		return err
	}
	if pf.bools["write"] && isTemplate {
		return fmt.Errorf("cannot use --write with built-in template %s", file)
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

func runEusociaEmit(args []string, stdout, stderr io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "target", hasValue: true},
		{name: "allow-sunset", aliases: []string{"allow_sunset"}},
		{name: "param", hasValue: true},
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
		return fmt.Errorf("usage: buckley eusocia emit [--target NAME] [--allow-sunset] [--param K=V]... [-o FILE] <file.eus>")
	}
	params, err := parseEusParams(pf.vals["param"])
	if err != nil {
		return err
	}
	file := pf.positionals[0]
	srcName, src, _, rerr := readEusSource(file)
	if rerr != nil {
		return rerr
	}
	target := pf.get("target")
	if target == "" {
		target = "eusocia-ir-json"
	}

	var outData []byte
	switch target {
	case "eusocia-ir-json", "github-actions", "slurm", "ax":
		ir, diags, cerr := compile.Source(srcName, src, compile.Options{
			Dialects:    []eusocia.Dialect{pkgeusocia.BuckleyDialect()},
			AllowSunset: pf.bools["allow-sunset"],
			TargetName:  target,
			Params:      params,
		})
		writeEusDiags(stderr, diags)
		if cerr != nil {
			return cerr
		}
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
		return fmt.Errorf("unknown emit target %q: expected eusocia-ir-json, github-actions, slurm, or ax", target)
	}

	if outPath := pf.get("output"); outPath != "" {
		return os.WriteFile(outPath, outData, 0o644)
	}
	_, err = stdout.Write(outData)
	return err
}

func runEusociaExplain(args []string, stdout, stderr io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
		{name: "allow-sunset", aliases: []string{"allow_sunset"}},
		{name: "param", hasValue: true},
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
		return fmt.Errorf("usage: buckley eusocia explain [--dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--allow-sunset] [--param K=V]... [--format text|json] <file.eus|@template>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	params, err := parseEusParams(pf.vals["param"])
	if err != nil {
		return err
	}
	srcName, src, _, rerr := readEusSource(pf.positionals[0])
	if rerr != nil {
		return rerr
	}
	ir, diags, err := compile.Source(srcName, src, compile.Options{
		Dialects:    []eusocia.Dialect{pkgeusocia.BuckleyDialect()},
		AllowSunset: pf.bools["allow-sunset"],
		Params:      params,
	})
	writeEusDiags(stderr, diags)
	if err != nil {
		return err
	}
	if eusocia.HasErrors(diags) {
		return fmt.Errorf("explain failed")
	}
	workDir := strings.TrimSpace(pf.get("dir"))
	if workDir == "" {
		workDir = "."
	}
	advisories := explainSizingAdvisories(ir, params, workDir, pf.get("history-dir"), pf.get("backend"))
	if format == "json" {
		data, err := compile.ExplainJSON(ir)
		if err != nil {
			return err
		}
		if len(advisories) > 0 || len(diags) > 0 {
			var doc map[string]any
			if uerr := json.Unmarshal(data, &doc); uerr == nil && doc != nil {
				if len(advisories) > 0 {
					doc["sizing_advisories"] = advisories
				}
				if len(diags) > 0 {
					doc["diagnostics"] = diags
				}
				if patched, merr := json.MarshalIndent(doc, "", "  "); merr == nil {
					data = patched
				}
			}
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	txt, err := compile.ExplainText(ir)
	if err != nil {
		return err
	}
	if len(advisories) > 0 {
		var b strings.Builder
		b.WriteString(strings.TrimRight(txt, "\n"))
		b.WriteString("\n\nSizing Advisories:\n")
		for _, adv := range advisories {
			b.WriteString("  - ")
			b.WriteString(adv)
			b.WriteByte('\n')
		}
		_, err = fmt.Fprint(stdout, b.String())
		return err
	}
	_, err = fmt.Fprintln(stdout, strings.TrimRight(txt, "\n"))
	return err
}

func explainSizingAdvisories(ir *eusocia.IR, params map[string]eusocia.Value, workDir, histDir, backend string) []string {
	specs := pkgeusocia.CollectSwarmWorkerSpecs(ir, params, workDir)
	if len(specs) == 0 {
		return nil
	}
	hDir := strings.TrimSpace(histDir)
	if hDir == "" {
		hDir = filepath.Join(workDir, ".eusocia", "history")
	}
	var runs []eusocia.RunDiagnostic
	if info, err := os.Stat(hDir); err == nil && info.IsDir() {
		if store, serr := history.NewStoreWithBackend(hDir, history.BackendKind(strings.TrimSpace(backend))); serr == nil {
			filter := history.QueryFilter{}
			if ir != nil && strings.TrimSpace(ir.Metadata.Name) != "" {
				filter.PipelineID = strings.TrimSpace(ir.Metadata.Name)
			}
			if q, lerr := store.Query(filter); lerr == nil {
				runs = q.DetailedRuns
			}
		}
	}
	byModel := make(map[string]history.SizingSummary)
	var fallbackAll *history.SizingSummary
	var out []string
	seen := make(map[string]struct{})
	for _, spec := range specs {
		if len(spec.Resources) == 0 {
			continue
		}
		claimedLOC, claimedFiles := measureClaimedScope(workDir, spec.Resources)
		if claimedLOC <= 0 {
			continue
		}
		summary, ok := byModel[spec.Model]
		if !ok {
			summary = history.SummarizeSizing(runs, spec.Model)
			if summary.TotalSamples == 0 && spec.Model != "" {
				if fallbackAll == nil {
					all := history.SummarizeSizing(runs, "")
					fallbackAll = &all
				}
				summary = *fallbackAll
			}
			byModel[spec.Model] = summary
		}
		adv := summary.FormatAdvisory(spec.ID, spec.Model, claimedLOC, claimedFiles)
		if adv == "" {
			continue
		}
		if _, dup := seen[adv]; dup {
			continue
		}
		seen[adv] = struct{}{}
		out = append(out, adv)
	}
	for _, adv := range pkgeusocia.ExplainSweetSpotAdvisories(ir, params, workDir) {
		if _, dup := seen[adv]; dup {
			continue
		}
		seen[adv] = struct{}{}
		out = append(out, adv)
	}
	return out
}

func runEusociaHistory(args []string, stdout io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "compact":
			return runEusociaHistoryCompact(args[1:], stdout)
		case "search":
			return runEusociaHistorySearch(args[1:], stdout)
		case "compare":
			return runEusociaHistoryCompare(args[1:], stdout)
		case "at":
			return runEusociaHistoryAt(args[1:], stdout)
		case "flush":
			return runEusociaHistoryFlush(args[1:], stdout)
		case "recall":
			return runEusociaHistoryRecall(args[1:], stdout)
		}
	}
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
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
	store, err := openEusHistoryStoreForFlags(pf)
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
	return writeEusHistoryQuery(stdout, format, pf.get("pipeline"), res)
}

func writeEusHistoryQuery(stdout io.Writer, format, pipeline string, res history.QueryResult) error {
	if format == "json" {
		data, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	if pipeline != "" {
		fmt.Fprintf(stdout, "Pipeline: %s\n", pipeline)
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
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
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
		return fmt.Errorf("usage: buckley eusocia history compact [--dir DIR] [--history-dir DIR] --pipeline NAME [--keep-runs N] [--keep-for DUR]")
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
	store, err := openEusHistoryStoreForFlags(pf)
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

func runEusociaHistorySearch(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "env", aliases: []string{"env-fingerprint"}, hasValue: true},
		{name: "kind", hasValue: true},
		{name: "limit", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	limit := 10
	if raw := strings.TrimSpace(pf.get("limit")); raw != "" {
		n, perr := strconv.Atoi(raw)
		if perr != nil || n <= 0 {
			return fmt.Errorf("invalid --limit %q", raw)
		}
		limit = n
	}
	store, err := openEusHistoryStoreForFlags(pf)
	if err != nil {
		return err
	}
	hits, err := store.Search(history.SearchQuery{
		Query:          strings.Join(pf.positionals, " "),
		PipelineID:     pf.get("pipeline"),
		EnvFingerprint: pf.get("env"),
		Kind:           pf.get("kind"),
		Limit:          limit,
	})
	if err != nil {
		return err
	}
	if format == "json" {
		if hits == nil {
			hits = []history.SearchHit{}
		}
		data, merr := json.MarshalIndent(hits, "", "  ")
		if merr != nil {
			return merr
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	if len(hits) == 0 {
		fmt.Fprintln(stdout, "(no hits)")
		return nil
	}
	for _, h := range hits {
		fmt.Fprintf(stdout, "%s\tkind=%s\tpipeline=%s\tstatus=%s\tscore=%.3f\t%s\n",
			h.ID, h.Kind, h.PipelineID, h.Status, h.Score, h.Summary)
	}
	return nil
}

func runEusociaHistoryCompare(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "from-plan", aliases: []string{"from_plan"}, hasValue: true},
		{name: "to-plan", aliases: []string{"to_plan"}, hasValue: true},
		{name: "from-env", aliases: []string{"from_env"}, hasValue: true},
		{name: "to-env", aliases: []string{"to_env"}, hasValue: true},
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
	store, err := openEusHistoryStoreForFlags(pf)
	if err != nil {
		return err
	}
	rep, err := store.Compare(history.CompareOptions{
		PipelineID: pf.get("pipeline"),
		FromPlan:   pf.get("from-plan"),
		ToPlan:     pf.get("to-plan"),
		FromEnv:    pf.get("from-env"),
		ToEnv:      pf.get("to-env"),
	})
	if err != nil {
		return err
	}
	if format == "json" {
		data, merr := json.MarshalIndent(rep, "", "  ")
		if merr != nil {
			return merr
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	fmt.Fprintf(stdout, "Pipeline: %s (%s)\n", rep.PipelineID, rep.Dimension)
	fmt.Fprintf(stdout, "From (%s): runs=%d success=%d (%.1f%%) p50=%dms p95=%dms\n",
		rep.From.Label, rep.From.Runs, rep.From.Success, rep.From.SuccessRate*100, rep.From.P50MS, rep.From.P95MS)
	fmt.Fprintf(stdout, "To (%s): runs=%d success=%d (%.1f%%) p50=%dms p95=%dms\n",
		rep.To.Label, rep.To.Runs, rep.To.Success, rep.To.SuccessRate*100, rep.To.P50MS, rep.To.P95MS)
	fmt.Fprintf(stdout, "Delta: success=%+.1fpp p50=%+.1f%% p95=%+.1f%%\n",
		rep.SuccessDeltaPP, rep.P50DeltaPct, rep.P95DeltaPct)
	for _, sd := range rep.StepDeltas {
		fmt.Fprintf(stdout, "  step %s: from=%dms to=%dms (%.1f%%) pass=%.1f%%->%.1f%%\n",
			sd.StepKey, sd.FromP50MS, sd.ToP50MS, sd.LatencyDeltaPct, sd.FromPassRate*100, sd.ToPassRate*100)
	}
	return nil
}

func runEusociaHistoryAt(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "env", aliases: []string{"env-fingerprint"}, hasValue: true},
		{name: "at", hasValue: true},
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
	atRaw := strings.TrimSpace(pf.get("at"))
	if atRaw == "" {
		return fmt.Errorf("--at RFC3339 timestamp is required")
	}
	ts, err := time.Parse(time.RFC3339Nano, atRaw)
	if err != nil {
		ts, err = time.Parse(time.RFC3339, atRaw)
		if err != nil {
			return fmt.Errorf("invalid --at %q: want RFC3339", atRaw)
		}
	}
	store, err := openEusHistoryStoreForFlags(pf)
	if err != nil {
		return err
	}
	pipeline := pf.get("pipeline")
	res, err := store.QueryAt(history.QueryFilter{
		PipelineID:     pipeline,
		EnvFingerprint: pf.get("env"),
	}, ts)
	if err != nil {
		return err
	}
	return writeEusHistoryQuery(stdout, format, pipeline, res)
}

func runEusociaHistoryFlush(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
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
	store, err := openEusHistoryStoreForFlags(pf)
	if err != nil {
		return err
	}
	n, err := store.Flush()
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Flushed: %d\n", n)
	return nil
}

func runEusociaHistoryRecall(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "limit", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	limit := 5
	if raw := strings.TrimSpace(pf.get("limit")); raw != "" {
		n, perr := strconv.Atoi(raw)
		if perr != nil || n <= 0 {
			return fmt.Errorf("invalid --limit %q", raw)
		}
		limit = n
	}
	store, err := openEusHistoryStoreForFlags(pf)
	if err != nil {
		return err
	}
	recs, err := store.RecallResolutions(pf.get("pipeline"), strings.Join(pf.positionals, " "), limit)
	if err != nil {
		return err
	}
	if format == "json" {
		if recs == nil {
			recs = []history.ResolutionRecord{}
		}
		data, merr := json.MarshalIndent(recs, "", "  ")
		if merr != nil {
			return merr
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	if len(recs) == 0 {
		fmt.Fprintln(stdout, "(no matching resolutions)")
		return nil
	}
	for _, r := range recs {
		fmt.Fprintf(stdout, "%s\tpipeline=%s\tfix=%s\t%s\n", r.ID, r.PipelineID, r.FixCommit, r.Explanation)
	}
	return nil
}

func runEusociaCache(args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printEusociaUsage(stdout)
		return nil
	}
	if args[0] != "gc" {
		return fmt.Errorf("unknown eusocia cache subcommand %q", args[0])
	}
	pf, err := parseEusFlags(args[1:], []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "max-age", aliases: []string{"max_age"}, hasValue: true},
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
	maxAge := 7 * 24 * time.Hour
	if raw := strings.TrimSpace(pf.get("max-age")); raw != "" {
		d, perr := parseEusDuration(raw)
		if perr != nil || d < 0 {
			return fmt.Errorf("invalid --max-age %q", raw)
		}
		maxAge = d
	}
	c, err := cache.NewActionCache(pf.get("dir"))
	if err != nil {
		return err
	}
	rep, err := c.GC(maxAge)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "ActionsRemoved: %d\nBlobsRemoved: %d\nBytesReclaimed: %d\n",
		rep.ActionsRemoved, rep.BlobsRemoved, rep.BytesReclaimed)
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
		{name: "backend", hasValue: true},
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
	store, err := openEusHistoryStore(pf.get("dir"), pf.get("backend"))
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

func resolveBuckleyRunsDir(pf eusParsedFlags) string {
	if r := strings.TrimSpace(pf.get("runs-dir")); r != "" {
		return r
	}
	dir := strings.TrimSpace(pf.get("dir"))
	if dir == "" {
		dir = "."
	}
	return filepath.Join(dir, ".eusocia", "runs")
}

func runEusociaRuns(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "status", hasValue: true},
		{name: "pipeline", hasValue: true},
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
		return fmt.Errorf("usage: buckley eusocia runs [--dir DIR] [--runs-dir DIR] [--status waiting|running|ok|failed] [--pipeline NAME] [--format text|json]")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	store, err := journal.NewStore(resolveBuckleyRunsDir(pf))
	if err != nil {
		return err
	}
	runs, err := store.ListRuns(journal.ListFilter{
		Status:     pf.get("status"),
		PipelineID: pf.get("pipeline"),
	})
	if err != nil {
		return err
	}
	if format == "json" {
		if runs == nil {
			runs = []journal.RunState{}
		}
		data, err := json.MarshalIndent(runs, "", "  ")
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	if len(runs) == 0 {
		fmt.Fprintln(stdout, "(no runs)")
		return nil
	}
	for _, r := range runs {
		extra := ""
		if r.Status == journal.StatusWaiting {
			extra = fmt.Sprintf("\twaiting=%s(%s)", r.WaitingNodeID, r.WaitKind)
			if r.WaitSignal != "" {
				extra += "\tsignal=" + r.WaitSignal
			}
			if r.WaitUntil != "" {
				extra += "\tuntil=" + r.WaitUntil
			}
		}
		fmt.Fprintf(stdout, "%s\tpipeline=%s\tstatus=%s\tresumes=%d%s\n",
			r.RunID, r.PipelineID, r.Status, r.ResumeCount, extra)
	}
	return nil
}

func runEusociaApprove(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "node", hasValue: true},
		{name: "decision", hasValue: true},
		{name: "reason", hasValue: true},
		{name: "by", hasValue: true},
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
		return fmt.Errorf("usage: buckley eusocia approve [--dir DIR] [--runs-dir DIR] [--node ID] [--decision approve|reject] [--reason TEXT] [--by NAME] [--format text|json] <run-id>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	decision := strings.ToLower(strings.TrimSpace(pf.get("decision")))
	approved := true
	switch decision {
	case "", "approve", "yes", "true":
		approved = true
	case "reject", "deny", "no", "false":
		approved = false
	default:
		return fmt.Errorf("invalid --decision %q: want approve or reject", decision)
	}
	store, err := journal.NewStore(resolveBuckleyRunsDir(pf))
	if err != nil {
		return err
	}
	state, err := store.RecordApproval(pf.positionals[0], pf.get("node"), approved, pf.get("reason"), pf.get("by"))
	if err != nil {
		return err
	}
	if format == "json" {
		data, err := json.MarshalIndent(state, "", "  ")
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	fmt.Fprintf(stdout, "RunID: %s\nApproved: %t\nNode: %s\n", state.RunID, approved, state.WaitingNodeID)
	return nil
}

func runEusociaSignal(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "payload", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return err
	}
	if pf.help {
		printEusociaUsage(stdout)
		return nil
	}
	if len(pf.positionals) != 2 {
		return fmt.Errorf("usage: buckley eusocia signal [--dir DIR] [--runs-dir DIR] [--payload TEXT] [--format text|json] <run-id> <signal-name>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	store, err := journal.NewStore(resolveBuckleyRunsDir(pf))
	if err != nil {
		return err
	}
	state, err := store.RecordSignal(pf.positionals[0], pf.positionals[1], pf.get("payload"))
	if err != nil {
		return err
	}
	if format == "json" {
		data, err := json.MarshalIndent(state, "", "  ")
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	fmt.Fprintf(stdout, "RunID: %s\nSignal: %s\n", state.RunID, pf.positionals[1])
	return nil
}

func runEusociaStatus(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "events"},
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
		return fmt.Errorf("usage: buckley eusocia status [--dir DIR] [--runs-dir DIR] [--events] [--format text|json] <run-or-swarm-id>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	id := strings.TrimSpace(pf.positionals[0])
	workDir := strings.TrimSpace(pf.get("dir"))
	if workDir == "" {
		workDir = "."
	}
	store, err := journal.NewStore(resolveBuckleyRunsDir(pf))
	if err == nil {
		if state, serr := store.LoadState(id); serr == nil {
			var events []journal.Event
			if pf.bools["events"] {
				events, err = store.ReadEvents(id)
				if err != nil {
					return err
				}
			}
			if format == "json" {
				var payload any = state
				if pf.bools["events"] {
					payload = struct {
						journal.RunState
						Events []journal.Event `json:"events,omitempty"`
					}{RunState: state, Events: events}
				}
				data, merr := json.MarshalIndent(payload, "", "  ")
				if merr != nil {
					return merr
				}
				_, werr := stdout.Write(append(data, '\n'))
				return werr
			}
			fmt.Fprintf(stdout, "RunID: %s\nPipeline: %s\nStatus: %s\nResumes: %d\n", state.RunID, state.PipelineID, state.Status, state.ResumeCount)
			if state.SourcePath != "" {
				fmt.Fprintf(stdout, "Source: %s\n", state.SourcePath)
			}
			if state.ActivePID > 0 {
				fmt.Fprintf(stdout, "ActivePID: %d\n", state.ActivePID)
			}
			if state.PauseRequested {
				fmt.Fprintf(stdout, "PauseRequested: true (%s)\n", state.PauseReason)
			}
			if state.CancelRequested {
				fmt.Fprintf(stdout, "CancelRequested: true (%s)\n", state.CancelReason)
			}
			if state.WaitingNodeID != "" {
				fmt.Fprintf(stdout, "WaitingNode: %s (%s)\n", state.WaitingNodeID, state.WaitKind)
			}
			if len(state.Completed) > 0 {
				fmt.Fprintf(stdout, "CompletedNodes: %d\n", len(state.Completed))
			}
			for _, ev := range events {
				fmt.Fprintf(stdout, "  #%d\t%s\t%s\n", ev.Seq, ev.Kind, ev.At)
			}
			return nil
		}
	}

	dir, dErr := builtin.ResolveSwarmDir(workDir, id)
	if dErr != nil {
		if err != nil {
			return err
		}
		return fmt.Errorf("run or swarm %q not found: %w", id, dErr)
	}
	var snap builtin.SwarmStateSnapshot
	if cli, cerr := builtin.NewSwarmControlClient(dir); cerr == nil {
		if live, lerr := cli.Status(context.Background()); lerr == nil {
			snap = live
		} else {
			snap, err = builtin.ReadSwarmStateFile(filepath.Join(dir, "state.json"))
			if err != nil {
				return err
			}
		}
	} else {
		snap, err = builtin.ReadSwarmStateFile(filepath.Join(dir, "state.json"))
		if err != nil {
			return err
		}
	}
	if format == "json" {
		data, merr := json.MarshalIndent(snap, "", "  ")
		if merr != nil {
			return merr
		}
		_, werr := stdout.Write(append(data, '\n'))
		return werr
	}
	fmt.Fprintf(stdout, "SwarmID: %s\nStatus: %s\nPaused: %t\nWorkers: %d\nPID: %d\n", snap.SwarmID, snap.State, snap.Paused, len(snap.Workers), snap.PID)
	if usd, known := swarmSnapshotCostUSD(snap); known || usd > 0 {
		fmt.Fprintf(stdout, "Cost: $%.6f\n", usd)
	}
	for _, w := range snap.Workers {
		label := w.ID
		if label == "" {
			label = fmt.Sprintf("#%d", w.Index)
		}
		costSuffix := ""
		if w.Usage != nil {
			costSuffix = swarmWorkerCostSuffix(w.Usage)
		}
		fmt.Fprintf(stdout, "  worker %s\tstate=%s\tmodel=%s%s\n", label, w.State, w.Model, costSuffix)
	}
	return nil
}

func runEusociaPause(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "reason", hasValue: true},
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
		return fmt.Errorf("usage: buckley eusocia pause [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-or-swarm-id>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	id := strings.TrimSpace(pf.positionals[0])
	reason := pf.get("reason")
	workDir := strings.TrimSpace(pf.get("dir"))
	if workDir == "" {
		workDir = "."
	}
	store, err := journal.NewStore(resolveBuckleyRunsDir(pf))
	if err == nil {
		if _, lerr := store.LoadState(id); lerr == nil {
			state, perr := store.RecordPause(id, reason)
			if perr != nil {
				return perr
			}
			if format == "json" {
				data, merr := json.MarshalIndent(state, "", "  ")
				if merr != nil {
					return merr
				}
				_, werr := stdout.Write(append(data, '\n'))
				return werr
			}
			fmt.Fprintf(stdout, "RunID: %s\nStatus: %s\nPauseRequested: %t\n", state.RunID, state.Status, state.PauseRequested)
			if state.PauseReason != "" {
				fmt.Fprintf(stdout, "Reason: %s\n", state.PauseReason)
			}
			return nil
		}
	}

	dir, dErr := builtin.ResolveSwarmDir(workDir, id)
	if dErr != nil {
		return fmt.Errorf("run or swarm %q not found: %w", id, dErr)
	}
	cli, cerr := builtin.NewSwarmControlClient(dir)
	if cerr != nil {
		return cerr
	}
	res, perr := cli.Pause(context.Background(), builtin.SwarmPauseRequest{Reason: reason})
	if perr != nil {
		return perr
	}
	if format == "json" {
		data, merr := json.MarshalIndent(res, "", "  ")
		if merr != nil {
			return merr
		}
		_, werr := stdout.Write(append(data, '\n'))
		return werr
	}
	fmt.Fprintf(stdout, "SwarmID: %s\nPaused: %t\n", res.SwarmID, res.Paused)
	return nil
}

func signalEusociaProcessForStop(pid int, signalFn func(int) (bool, error)) (bool, error) {
	if pid <= 0 || signalFn == nil {
		return false, nil
	}
	return signalFn(pid)
}

func runEusociaStop(args []string, stdout io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "reason", hasValue: true},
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
		return fmt.Errorf("usage: buckley eusocia stop [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-or-swarm-id>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	id := strings.TrimSpace(pf.positionals[0])
	reason := pf.get("reason")
	workDir := strings.TrimSpace(pf.get("dir"))
	if workDir == "" {
		workDir = "."
	}
	store, err := journal.NewStore(resolveBuckleyRunsDir(pf))
	if err == nil {
		if prev, lerr := store.LoadState(id); lerr == nil {
			state, cerr := store.RecordCancel(id, reason)
			if cerr != nil {
				return cerr
			}
			signaled := false
			if prev.ActivePID > 0 {
				signaled, err = signalEusociaProcessForStop(prev.ActivePID, signalEusociaProcess)
				if err != nil {
					return fmt.Errorf("signal eusocia process %d: %w", prev.ActivePID, err)
				}
			}
			if format == "json" {
				payload := struct {
					journal.RunState
					SignaledPID int `json:"signaled_pid,omitempty"`
				}{RunState: state}
				if signaled {
					payload.SignaledPID = prev.ActivePID
				}
				data, merr := json.MarshalIndent(payload, "", "  ")
				if merr != nil {
					return merr
				}
				_, werr := stdout.Write(append(data, '\n'))
				return werr
			}
			fmt.Fprintf(stdout, "RunID: %s\nStatus: %s\nCanceled: %t\n", state.RunID, state.Status, state.CancelRequested)
			if signaled {
				fmt.Fprintf(stdout, "SignaledPID: %d\n", prev.ActivePID)
			}
			if state.CancelReason != "" {
				fmt.Fprintf(stdout, "Reason: %s\n", state.CancelReason)
			}
			return nil
		}
	}

	dir, dErr := builtin.ResolveSwarmDir(workDir, id)
	if dErr != nil {
		return fmt.Errorf("run or swarm %q not found: %w", id, dErr)
	}
	cli, cerr := builtin.NewSwarmControlClient(dir)
	if cerr != nil {
		return cerr
	}
	res, aerr := cli.Abort(context.Background(), builtin.SwarmAbortRequest{Reason: reason})
	if aerr != nil {
		return aerr
	}
	if format == "json" {
		data, merr := json.MarshalIndent(res, "", "  ")
		if merr != nil {
			return merr
		}
		_, werr := stdout.Write(append(data, '\n'))
		return werr
	}
	fmt.Fprintf(stdout, "SwarmID: %s\nCanceled: %t\n", res.SwarmID, res.Success)
	return nil
}

func recordSwarmEusociaJournal(runsDir, workDir, pipelineID, sourcePath string, ir *eusocia.IR, params map[string]eusocia.Value, result *builtin.Result, execErr error, startedAt, finishedAt time.Time) error {
	if ir == nil {
		return nil
	}
	if strings.TrimSpace(runsDir) == "" {
		return nil
	}
	runID := ""
	if result != nil && result.Data != nil {
		if sid, ok := result.Data["swarm_id"].(string); ok {
			runID = strings.TrimSpace(sid)
		}
	}
	planHash, _ := ir.SemanticHash()
	store, err := journal.NewStore(runsDir)
	if err != nil {
		return fmt.Errorf("open journal store: %w", err)
	}
	runLog, err := store.CreateRun(journal.RunMeta{
		RunID:            runID,
		PipelineID:       pipelineID,
		SourcePath:       sourcePath,
		SemanticPlanHash: planHash,
		Params:           params,
		Now:              startedAt,
		ActivePID:        os.Getpid(),
	})
	if err != nil {
		return fmt.Errorf("create journal run: %w", err)
	}

	totalDur := finishedAt.Sub(startedAt).Milliseconds()
	if totalDur < 0 {
		totalDur = 0
	}
	steps := extractSwarmStepDiagnostics(workDir, result, startedAt, finishedAt, totalDur)
	totalCostMicros := int64(0)
	if result != nil {
		if usd, known := swarmDataCostUSD(result.Data); known || usd > 0 {
			totalCostMicros = eusSwarmUSDToMicros(usd)
		}
	}
	for i, step := range steps {
		nodeID := strings.TrimSpace(step.NodeID)
		if nodeID == "" {
			nodeID = fmt.Sprintf("worker_%d", i)
		}
		nodeStatus := "ok"
		if step.Status != "ok" && step.Status != "completed" {
			nodeStatus = "failed"
		}
		if err := runLog.RecordNodeCompleted(nodeID, nodeStatus, nil, step, step.CostMicrosUSD); err != nil {
			return fmt.Errorf("record journal node %q: %w", nodeID, err)
		}
		if totalCostMicros == 0 {
			totalCostMicros += step.CostMicrosUSD
		}
	}
	runStatus := "ok"
	if execErr != nil || result == nil || !result.Success {
		runStatus = "failed"
	}
	if err := runLog.RecordRunCompleted(runStatus, totalCostMicros); err != nil {
		return fmt.Errorf("record journal completion: %w", err)
	}
	return nil
}

func runEusociaConduct(args []string, stdout, stderr io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "max-waves", aliases: []string{"max_waves"}, hasValue: true},
		{name: "escalation-model", aliases: []string{"escalation_model"}, hasValue: true},
		{name: "tournament-on-retry", aliases: []string{"tournament_on_retry"}, hasValue: false},
		{name: "verify-timeout-seconds", aliases: []string{"verify_timeout_seconds"}, hasValue: true},
		{name: "dry-run", aliases: []string{"dry_run"}, hasValue: false},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return err
	}
	if len(pf.positionals) != 1 {
		return fmt.Errorf("usage: buckley eusocia conduct [--dir DIR] [--max-waves N] [--escalation-model MODEL] [--tournament-on-retry] [--verify-timeout-seconds N] [--dry-run] [--format text|json] <file.eus|@template>")
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	maxWaves := 2
	if raw := strings.TrimSpace(pf.get("max-waves")); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 1 || n > 5 {
			return fmt.Errorf("invalid --max-waves %q: want integer between 1 and 5", raw)
		}
		maxWaves = n
	}
	verifyTimeoutSeconds := 0.0
	if raw := strings.TrimSpace(pf.get("verify-timeout-seconds")); raw != "" {
		f, convErr := strconv.ParseFloat(raw, 64)
		if convErr != nil || f < 0 {
			return fmt.Errorf("invalid --verify-timeout-seconds %q: want non-negative number", raw)
		}
		verifyTimeoutSeconds = f
	}
	cfg := pkgeusocia.ConductorConfig{
		MaxWaves:             maxWaves,
		EscalationModel:      strings.TrimSpace(pf.get("escalation-model")),
		TournamentOnRetry:    pf.bools["tournament-on-retry"],
		VerifyTimeoutSeconds: verifyTimeoutSeconds,
	}
	srcName, srcBytes, _, err := readEusSource(pf.positionals[0])
	if err != nil {
		return err
	}
	compiled, err := pkgeusocia.CompileSwarm(srcName, srcBytes, pkgeusocia.CompileOptions{CheckClaims: true})
	if err != nil {
		return err
	}
	workDir := strings.TrimSpace(pf.get("dir"))
	if workDir == "" {
		workDir = "."
	}
	initialWorkers := 0
	if ws, ok := compiled.Params["workers"].([]any); ok {
		initialWorkers = len(ws)
	}
	if pf.bools["dry-run"] {
		payload := map[string]any{
			"dry_run":                true,
			"source":                 srcName,
			"work_dir":               workDir,
			"max_waves":              cfg.MaxWaves,
			"escalation_model":       cfg.EscalationModel,
			"tournament_on_retry":    cfg.TournamentOnRetry,
			"verify_timeout_seconds": cfg.VerifyTimeoutSeconds,
			"initial_workers":        initialWorkers,
		}
		if format == "json" {
			data, merr := json.MarshalIndent(payload, "", "  ")
			if merr != nil {
				return merr
			}
			_, werr := stdout.Write(append(data, '\n'))
			return werr
		}
		_, werr := fmt.Fprintf(stdout, "Conduct dry-run: %s\n  max_waves=%d initial_workers=%d tournament_on_retry=%t verify_timeout_seconds=%.0f escalation_model=%s\n",
			srcName, cfg.MaxWaves, initialWorkers, cfg.TournamentOnRetry, cfg.VerifyTimeoutSeconds, cfg.EscalationModel)
		return werr
	}

	currentEUS := srcBytes
	totalCost := 0.0
	type waveSummary struct {
		Wave             int      `json:"wave"`
		CostUSD          float64  `json:"cost_usd"`
		Succeeded        int      `json:"succeeded"`
		Failed           int      `json:"failed"`
		RecoveredWorkers []string `json:"recovered_workers,omitempty"`
	}
	var waves []waveSummary
	for wave := 1; wave <= cfg.MaxWaves; wave++ {
		c, cerr := pkgeusocia.CompileSwarm(fmt.Sprintf("wave-%d.eus", wave), currentEUS, pkgeusocia.CompileOptions{})
		if cerr != nil {
			return cerr
		}
		res, execErr := eusociaSwarmRunner(context.Background(), workDir, c.Params)
		if res == nil && execErr != nil {
			return execErr
		}
		var outcomes []pkgeusocia.WaveWorkerOutcome
		waveCost := 0.0
		succCount, failCount := 0, 0
		if res != nil && res.Data != nil {
			var decoded struct {
				Usage struct {
					CostUSD float64 `json:"cost_usd"`
				} `json:"usage"`
				Workers []struct {
					ID           string   `json:"id"`
					State        string   `json:"state"`
					Error        string   `json:"error"`
					Model        string   `json:"model"`
					PartialFiles []string `json:"partial_files"`
				} `json:"workers"`
			}
			if raw, merr := json.Marshal(res.Data); merr == nil {
				if uerr := json.Unmarshal(raw, &decoded); uerr == nil {
					waveCost = decoded.Usage.CostUSD
					totalCost += waveCost
					for _, rw := range decoded.Workers {
						okW := strings.EqualFold(rw.State, "completed")
						if okW {
							succCount++
						} else {
							failCount++
						}
						outcomes = append(outcomes, pkgeusocia.WaveWorkerOutcome{
							WorkerID:     rw.ID,
							Succeeded:    okW,
							Error:        rw.Error,
							PartialFiles: rw.PartialFiles,
							Model:        rw.Model,
						})
					}
				}
			}
		}
		ws := waveSummary{Wave: wave, CostUSD: waveCost, Succeeded: succCount, Failed: failCount}
		waves = append(waves, ws)
		if failCount == 0 || wave == cfg.MaxWaves {
			break
		}
		nextEUS, recSum, rerr := pkgeusocia.BuildRecoveryWaveEUS(currentEUS, outcomes, cfg)
		if rerr != nil {
			return rerr
		}
		if len(recSum.RecoveredWorkers) == 0 {
			break
		}
		waves[len(waves)-1].RecoveredWorkers = recSum.RecoveredWorkers
		currentEUS = nextEUS
	}
	if format == "json" {
		data, merr := json.MarshalIndent(map[string]any{
			"waves":          waves,
			"total_cost_usd": totalCost,
		}, "", "  ")
		if merr != nil {
			return merr
		}
		_, werr := stdout.Write(append(data, '\n'))
		return werr
	}
	for _, ws := range waves {
		fmt.Fprintf(stdout, "Wave %d: succeeded=%d failed=%d cost=$%.4f\n", ws.Wave, ws.Succeeded, ws.Failed, ws.CostUSD)
	}
	fmt.Fprintf(stdout, "Total cost: $%.4f\n", totalCost)
	return nil
}

func runEusociaExec(args []string, stdout, stderr io.Writer) error {
	return runEusociaExecOrResume(args, false, stdout, stderr)
}

func runEusociaResume(args []string, stdout, stderr io.Writer) error {
	return runEusociaExecOrResume(args, true, stdout, stderr)
}

func runEusociaExecOrResume(args []string, resume bool, stdout, stderr io.Writer) error {
	pf, err := parseEusFlags(args, []eusFlagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
		{name: "cache-dir", aliases: []string{"cache_dir"}, hasValue: true},
		{name: "cache-digest", aliases: []string{"cache_digest"}, hasValue: true},
		{name: "workspace-digest", aliases: []string{"workspace_digest"}, hasValue: true},
		{name: "zero-copy-artifacts", aliases: []string{"zero_copy_artifacts"}},
		{name: "allow-patch", aliases: []string{"allow_patch"}},
		{name: "no-cache", aliases: []string{"no_cache"}},
		{name: "refresh-cache", aliases: []string{"refresh_cache"}},
		{name: "lockfile", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "param", hasValue: true},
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
	wsDigestMode := strings.ToLower(strings.TrimSpace(pf.get("workspace-digest")))
	switch wsDigestMode {
	case "", "auto", "git", "stat", "full", "none":
	default:
		return fmt.Errorf("invalid --workspace-digest %q: want auto, git, stat, full, or none", wsDigestMode)
	}
	if wsDigestMode == "" {
		wsDigestMode = "auto"
	}
	cacheDigestMode := strings.ToLower(strings.TrimSpace(pf.get("cache-digest")))
	switch cacheDigestMode {
	case "", "sha256", "stat", "merkle":
	default:
		return fmt.Errorf("invalid --cache-digest %q: want sha256, stat, or merkle", cacheDigestMode)
	}
	var runID, file string
	workDir := pf.get("dir")
	if workDir == "" {
		workDir = "."
	}
	format := pf.get("format")
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid --format %q: want text or json", format)
	}
	params, err := parseEusParams(pf.vals["param"])
	if err != nil {
		return err
	}
	if resume {
		if len(pf.positionals) < 1 || len(pf.positionals) > 2 {
			return fmt.Errorf("usage: buckley eusocia resume [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--cache-dir DIR] [--no-cache] [--refresh-cache] [--lockfile FILE] [--pipeline NAME] [--param K=V]... [--allow-sunset] [--format text|json] <run-or-swarm-id> [file.eus]")
		}
		runID = strings.TrimSpace(pf.positionals[0])
		if len(pf.positionals) == 2 {
			file = pf.positionals[1]
		} else {
			if store, serr := journal.NewStore(resolveBuckleyRunsDir(pf)); serr == nil {
				if st, lerr := store.LoadState(runID); lerr == nil {
					file = strings.TrimSpace(st.SourcePath)
					if file == "" {
						return fmt.Errorf("run %s has no recorded source path; pass <file.eus> explicitly", runID)
					}
					if !filepath.IsAbs(file) {
						if _, stErr := os.Stat(file); stErr != nil {
							cand := filepath.Join(workDir, file)
							if _, cErr := os.Stat(cand); cErr == nil {
								file = cand
							}
						}
					}
					if len(st.Params) > 0 {
						merged := make(map[string]eusocia.Value, len(st.Params)+len(params))
						for k, v := range st.Params {
							merged[k] = v
						}
						for k, v := range params {
							merged[k] = v
						}
						params = merged
					}
				}
			}
			if file == "" {
				if dir, derr := builtin.ResolveSwarmDir(workDir, runID); derr == nil {
					if cli, cerr := builtin.NewSwarmControlClient(dir); cerr == nil {
						if liveRes, rerr := cli.Resume(context.Background()); rerr == nil {
							if format == "json" {
								data, merr := json.MarshalIndent(liveRes, "", "  ")
								if merr != nil {
									return merr
								}
								_, werr := stdout.Write(append(data, '\n'))
								return werr
							}
							fmt.Fprintf(stdout, "SwarmID: %s\nResumed: %t\n", liveRes.SwarmID, liveRes.Success)
							return nil
						} else if !isSwarmSocketUnavailable(rerr) {
							return rerr
						}
					}
					resumeParams, perr := builtin.PrepareResumeParams(workDir, runID, nil)
					if perr != nil {
						return perr
					}
					res, execErr := eusociaSwarmRunner(context.Background(), workDir, resumeParams)
					if format == "json" && res != nil {
						data, merr := json.MarshalIndent(res, "", "  ")
						if merr != nil {
							return merr
						}
						_, _ = stdout.Write(append(data, '\n'))
					} else if res != nil {
						fmt.Fprintf(stdout, "SwarmID: %s\nSucceeded: %t\n", runID, res.Success && execErr == nil)
					}
					if execErr != nil {
						return execErr
					}
					if res == nil || !res.Success {
						return fmt.Errorf("resume swarm %s failed", runID)
					}
					return nil
				}
				return fmt.Errorf("run or swarm %q not found", runID)
			}
		}
	} else {
		if len(pf.positionals) != 1 {
			return fmt.Errorf("usage: buckley eusocia run [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--cache-dir DIR] [--no-cache] [--refresh-cache] [--lockfile FILE] [--pipeline NAME] [--param K=V]... [--allow-sunset] [--format text|json] <file.eus>")
		}
		file = pf.positionals[0]
	}

	if !resume {
		srcName, src, _, rerr := readEusSource(file)
		if rerr != nil {
			return rerr
		}
		compiled, cerr := pkgeusocia.CompileEUS(srcName, src, pkgeusocia.CompileOptions{
			AllowSunset: pf.bools["allow-sunset"],
			CheckClaims: true,
			WorkDir:     workDir,
			Params:      params,
		})
		if cerr != nil {
			writeEusDiags(stderr, compiled.Diagnostics)
			return cerr
		}
		if compiled.HasSwarm && !compiled.HasPipelineNodes {
			writeEusDiags(stderr, compiled.Diagnostics)
			validatedParams, verr := validateSwarmEnvelope(compiled.Params)
			if verr != nil {
				return verr
			}
			stores, closeStores, serr := openGoalStores()
			if serr != nil {
				return fmt.Errorf("swarm storage failure: %w", serr)
			}
			defer closeStores()

			started := time.Now()
			runCtx := context.Background()
			if prog, _ := validatedParams["progress"].(bool); prog && stderr != nil {
				runCtx = builtin.WithSwarmProgressWriter(runCtx, stderr)
			}
			result, execErr := executeLocalSwarmParams(runCtx, workDir, stores, validatedParams)
			finished := time.Now()
			pipelineID := strings.TrimSpace(pf.get("pipeline"))
			if pipelineID == "" {
				pipelineID = pkgeusocia.PipelineName(compiled.IR, srcName)
			}
			if dryRun, _ := validatedParams["dry_run"].(bool); !dryRun && compiled.IR != nil {
				if jErr := recordSwarmEusociaJournal(resolveBuckleyRunsDir(pf), workDir, pipelineID, srcName, compiled.IR, params, result, execErr, started, finished); jErr != nil {
					fmt.Fprintf(stderr, "warning: record eusocia journal: %v\n", jErr)
				}
				if hErr := recordSwarmEusociaHistoryTo(workDir, pf.get("history-dir"), pf.get("backend"), pipelineID, srcName, compiled.IR, result, execErr, started, finished); hErr != nil {
					fmt.Fprintf(stderr, "warning: record eusocia history: %v\n", hErr)
				}
			}
			if format == "json" {
				if result != nil {
					enc := json.NewEncoder(stdout)
					enc.SetIndent("", "  ")
					if encErr := enc.Encode(result); encErr != nil {
						return fmt.Errorf("encode swarm result: %w", encErr)
					}
				}
				if execErr != nil {
					return fmt.Errorf("run swarm: %w", execErr)
				}
				if result == nil {
					return fmt.Errorf("run swarm: empty result")
				}
				if !result.Success {
					if result.Error != "" {
						return fmt.Errorf("run swarm: %s", result.Error)
					}
					return fmt.Errorf("run swarm failed")
				}
				return nil
			}
			workerCount := 0
			if rawWorkers, ok := validatedParams["workers"].([]any); ok {
				workerCount = len(rawWorkers)
			}
			succeeded := result != nil && result.Success && execErr == nil
			if result != nil {
				if usd, known := swarmDataCostUSD(result.Data); known || usd > 0 {
					fmt.Fprintf(stdout, "Cost: $%.6f\n", usd)
				}
			}
			fmt.Fprintf(stdout, "Swarm: %s\nSucceeded: %t\nWorkers: %d\n", pipelineID, succeeded, workerCount)
			if execErr != nil {
				return fmt.Errorf("run swarm: %w", execErr)
			}
			if result == nil {
				return fmt.Errorf("run swarm: empty result")
			}
			if !result.Success {
				if result.Error != "" {
					return fmt.Errorf("run swarm: %s", result.Error)
				}
				return fmt.Errorf("run swarm failed")
			}
			return nil
		}
	}

	srcName, src, _, rerr := readEusSource(file)
	if rerr != nil {
		return rerr
	}
	ir, diags, err := compile.Source(srcName, src, compile.Options{
		Dialects:    []eusocia.Dialect{pkgeusocia.BuckleyDialect()},
		AllowSunset: pf.bools["allow-sunset"],
		TargetName:  local.TargetID,
		Params:      params,
	})
	writeEusDiags(stderr, diags)
	if err != nil {
		return err
	}
	if eusocia.HasErrors(diags) {
		return fmt.Errorf("compile failed")
	}
	plan, ldiags := local.NewTarget().Lower(ir, eusocia.LowerOptions{Params: params})
	writeEusDiags(stderr, ldiags)
	if eusocia.HasErrors(ldiags) {
		return fmt.Errorf("lower failed")
	}
	pipelineID := strings.TrimSpace(pf.get("pipeline"))
	if pipelineID == "" {
		pipelineID = pkgeusocia.PipelineName(ir, srcName)
	}
	cellRT, err := eusociacell.New(cells.WithWorkDir(workDir))
	if err != nil {
		return fmt.Errorf("init cells runtime: %w", err)
	}
	defer cellRT.Close()

	swarmRunner := eusociaSwarmRunner
	if reflect.ValueOf(swarmRunner).Pointer() == reflect.ValueOf(runSwarmParamsWithDefaultStores).Pointer() {
		sess := newEusociaSwarmSession(stderr)
		defer sess.Close()
		swarmRunner = sess.Run
	}
	swarmHandler := newBuckleySwarmNodeHandler(workDir, swarmRunner, pf.bools["allow-sunset"])
	canopyHandler := newBuckleyCanopyPlanNodeHandler(workDir)
	fwExecHandler := newBuckleyFWExecNodeHandler(workDir)
	exec := local.NewExecutor(local.LocalOptions{
		PipelineID:          pipelineID,
		SourcePath:          srcName,
		LockfilePath:        pf.get("lockfile"),
		AllowSunset:         pf.bools["allow-sunset"],
		AllowPlanPatch:      pf.bools["allow-patch"],
		NoCache:             pf.bools["no-cache"],
		RefreshCache:        pf.bools["refresh-cache"],
		CacheDir:            pf.get("cache-dir"),
		CacheDigestMode:     cacheDigestMode,
		WorkspaceDigestMode: wsDigestMode,
		ZeroCopyArtifacts:   pf.bools["zero-copy-artifacts"],
		HistoryBackend:      pf.get("backend"),
		RunsDir:             pf.get("runs-dir"),
		KindHandlers: map[string]local.NodeHandler{
			"swarm":               swarmHandler,
			"buckley.swarm":       swarmHandler,
			"canopy.plan":         canopyHandler,
			"buckley.canopy.plan": canopyHandler,
			"fw.exec":             fwExecHandler,
			"buckley.fw.exec":     fwExecHandler,
		},
	})
	rt := eusocia.Runtime{
		WorkDir:    workDir,
		HistoryDir: pf.get("history-dir"),
		RunsDir:    pf.get("runs-dir"),
		Cells:      cellRT,
		Env:        os.Getenv,
	}
	var receipt eusocia.Receipt
	var execErr error
	if resume {
		receipt, execErr = exec.Resume(context.Background(), runID, plan, rt)
	} else {
		receipt, execErr = exec.Execute(context.Background(), plan, rt)
	}
	return renderBuckleyEusociaReceipt(receipt, execErr, format, stdout)
}

func renderBuckleyEusociaReceipt(receipt eusocia.Receipt, execErr error, format string, stdout io.Writer) error {
	if format == "json" && receipt.RunID != "" {
		data, merr := json.MarshalIndent(receipt, "", "  ")
		if merr == nil {
			_, _ = stdout.Write(append(data, '\n'))
		}
		if execErr != nil {
			return execErr
		}
		if receipt.Status == journal.StatusWaiting {
			return nil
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
	if receipt.Status == journal.StatusWaiting {
		fmt.Fprintf(stdout, "Status: %s\n", receipt.Status)
		if receipt.WaitingNodeID != "" {
			fmt.Fprintf(stdout, "WaitingNode: %s\n", receipt.WaitingNodeID)
		}
		if receipt.WaitKind != "" {
			fmt.Fprintf(stdout, "WaitKind: %s\n", receipt.WaitKind)
		}
		if receipt.WaitSignal != "" {
			fmt.Fprintf(stdout, "WaitSignal: %s\n", receipt.WaitSignal)
		}
		if receipt.WaitUntil != "" {
			fmt.Fprintf(stdout, "WaitUntil: %s\n", receipt.WaitUntil)
		}
		return nil
	}
	if receipt.Diagnostic != nil {
		fmt.Fprintf(stdout, "Pipeline: %s\nStatus: %s\nDuration: %dms\n",
			receipt.Diagnostic.PipelineID, receipt.Diagnostic.Status, receipt.Diagnostic.TotalDurationMS)
	}
	if costMicros := receiptCostMicros(receipt); costMicros > 0 {
		fmt.Fprintf(stdout, "Cost: $%.6f\n", float64(costMicros)/1_000_000)
	}
	if !receipt.Succeeded {
		return fmt.Errorf("run %s failed", receipt.RunID)
	}
	return nil
}

func receiptCostMicros(receipt eusocia.Receipt) int64 {
	if receipt.CostMicrosUSD > 0 {
		return receipt.CostMicrosUSD
	}
	if receipt.CostMicros > 0 {
		return receipt.CostMicros
	}
	if receipt.Diagnostic != nil && receipt.Diagnostic.TotalCostMicrosUSD > 0 {
		return receipt.Diagnostic.TotalCostMicrosUSD
	}
	return 0
}

func isSwarmSocketUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}
