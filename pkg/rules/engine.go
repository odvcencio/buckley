package rules

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"m31labs.dev/arbiter"
	"m31labs.dev/arbiter/strategy"
	"m31labs.dev/arbiter/vm"
)

var compiledProgramCache sync.Map // map[[32]byte]*arbiter.Program

func compileArbiterProgram(src []byte) (*arbiter.Program, error) {
	sum := sha256.Sum256(src)
	if cached, ok := compiledProgramCache.Load(sum); ok {
		return cached.(*arbiter.Program), nil
	}
	prog, err := arbiter.Compile(src)
	if err != nil {
		return nil, err
	}
	actual, _ := compiledProgramCache.LoadOrStore(sum, prog)
	return actual.(*arbiter.Program), nil
}

// Engine loads compiled defaults and provides typed evaluation of .arb domains.
type Engine struct {
	compiled map[string]*arbiter.Program
	loader   *Loader
	mu       sync.RWMutex
}

// Option configures engine construction.
type Option func(*engineOpts)

type engineOpts struct {
	overrideDir string
}

// WithUserOverrides sets a directory to check for user .arb overrides.
func WithUserOverrides(dir string) Option {
	return func(o *engineOpts) { o.overrideDir = dir }
}

// NewEngine loads compiled defaults and compiles changed user overrides.
func NewEngine(opts ...Option) (*Engine, error) {
	o := &engineOpts{}
	for _, fn := range opts {
		fn(o)
	}

	loader := NewLoader(o.overrideDir)
	domains, err := loader.Domains()
	if err != nil {
		return nil, fmt.Errorf("listing rule domains: %w", err)
	}

	defaults, err := loadCompiledDefaults()
	if err != nil {
		return nil, fmt.Errorf("loading compiled rule defaults: %w", err)
	}

	compiled := make(map[string]*arbiter.Program, len(domains))
	for _, domain := range domains {
		src, err := loader.Load(domain)
		if err != nil {
			return nil, fmt.Errorf("loading domain %q: %w", domain, err)
		}
		var prog *arbiter.Program
		if cached, ok := defaults[domain]; ok && cached.SourceSHA256 == fmt.Sprintf("%x", sha256.Sum256(src)) {
			prog, err = cached.program()
		} else {
			prog, err = compileArbiterProgram(src)
		}
		if err != nil {
			return nil, fmt.Errorf("compiling domain %q: %w", domain, err)
		}
		compiled[domain] = prog
	}

	return &Engine{
		compiled: compiled,
		loader:   loader,
	}, nil
}

// DomainSources returns the embedded default source and optional user override
// source for a loaded domain.
func (e *Engine) DomainSources(domain string) (embedded, override string, hasOverride bool, err error) {
	if e == nil || e.loader == nil {
		return "", "", false, fmt.Errorf("rules engine unavailable")
	}
	embBytes, eerr := e.loader.LoadEmbedded(domain)
	if eerr != nil {
		return "", "", false, eerr
	}
	ovBytes, ok, oerr := e.loader.LoadOverride(domain)
	if oerr != nil {
		return string(embBytes), "", false, oerr
	}
	return string(embBytes), string(ovBytes), ok, nil
}

// CompileSource validates candidate .arb source without mutating engine state.
func CompileSource(src []byte) (*arbiter.Program, error) {
	return compileArbiterProgram(src)
}

func (e *Engine) getProgram(domain string) (*arbiter.Program, error) {
	if e == nil {
		return nil, fmt.Errorf("rules engine unavailable")
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	prog, ok := e.compiled[domain]
	if !ok {
		return nil, fmt.Errorf("unknown rule domain: %s", domain)
	}
	return prog, nil
}

// Eval evaluates rule-based domains against a typed struct.
func Eval[T any](e *Engine, domain string, facts T) ([]vm.MatchedRule, error) {
	start := time.Now()
	prog, err := e.getProgram(domain)
	if err != nil {
		slog.Warn("arbiter rule evaluation failed", "domain", domain, "error", err)
		recordAuditEvent(PolicyAuditEvent{
			Domain:     domain,
			Kind:       "rule",
			DurationUS: time.Since(start).Microseconds(),
			Error:      err.Error(),
		})
		return nil, err
	}
	matched, err := arbiter.EvalTyped(prog, facts)
	if err != nil {
		slog.Warn("arbiter rule evaluation failed", "domain", domain, "error", err)
		recordAuditEvent(PolicyAuditEvent{
			Domain:     domain,
			Kind:       "rule",
			DurationUS: time.Since(start).Microseconds(),
			Error:      err.Error(),
		})
		return nil, err
	}
	ev := PolicyAuditEvent{
		Domain:     domain,
		Kind:       "rule",
		MatchCount: len(matched),
		DurationUS: time.Since(start).Microseconds(),
	}
	if len(matched) > 0 {
		ev.Rule = matched[0].Name
		ev.Action = matched[0].Action
		ev.Priority = matched[0].Priority
		ev.Fallback = matched[0].Fallback
	}
	recordAuditEvent(ev)
	return matched, nil
}

// EvalStrategy evaluates strategy-based domains with composed facts.
func (e *Engine) EvalStrategy(domain, name string, facts map[string]any) (strategy.Result, error) {
	start := time.Now()
	prog, err := e.getProgram(domain)
	if err != nil {
		slog.Warn("arbiter strategy evaluation failed", "domain", domain, "strategy", name, "error", err)
		recordAuditEvent(PolicyAuditEvent{
			Domain:     domain,
			Kind:       "strategy",
			Strategy:   name,
			DurationUS: time.Since(start).Microseconds(),
			Error:      err.Error(),
		})
		return strategy.Result{}, err
	}
	if prog.Strategies == nil {
		err := fmt.Errorf("nil compiled strategies")
		slog.Warn("arbiter strategy evaluation failed", "domain", domain, "strategy", name, "error", err)
		recordAuditEvent(PolicyAuditEvent{
			Domain:     domain,
			Kind:       "strategy",
			Strategy:   name,
			DurationUS: time.Since(start).Microseconds(),
			Error:      err.Error(),
		})
		return strategy.Result{}, err
	}
	result, err := prog.Strategies.Evaluate(name, facts)
	if err != nil {
		slog.Warn("arbiter strategy evaluation failed", "domain", domain, "strategy", name, "error", err)
		recordAuditEvent(PolicyAuditEvent{
			Domain:     domain,
			Kind:       "strategy",
			Strategy:   name,
			DurationUS: time.Since(start).Microseconds(),
			Error:      err.Error(),
		})
		return strategy.Result{}, err
	}
	recordAuditEvent(PolicyAuditEvent{
		Domain:     domain,
		Kind:       "strategy",
		Strategy:   firstNonEmptyString(result.Strategy, name),
		Outcome:    result.Outcome,
		Selected:   result.Selected,
		MatchCount: 1,
		DurationUS: time.Since(start).Microseconds(),
	})
	return result, nil
}

func firstNonEmptyString(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Reload recompiles a single domain from disk.
func (e *Engine) Reload(domain string) error {
	src, err := e.loader.Load(domain)
	if err != nil {
		return fmt.Errorf("loading domain %q for reload: %w", domain, err)
	}
	prog, err := compileArbiterProgram(src)
	if err != nil {
		return fmt.Errorf("compiling domain %q for reload: %w", domain, err)
	}
	e.mu.Lock()
	e.compiled[domain] = prog
	e.mu.Unlock()
	return nil
}

// Domains returns the list of loaded domain names.
func (e *Engine) Domains() []string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	domains := make([]string, 0, len(e.compiled))
	for d := range e.compiled {
		domains = append(domains, d)
	}
	return domains
}

// EvalMap evaluates a rule-based domain against a flat map of facts.
// It is intended for CLI tooling where facts come from JSON rather than typed structs.
func EvalMap(e *Engine, domain string, facts map[string]any) ([]vm.MatchedRule, error) {
	start := time.Now()
	prog, err := e.getProgram(domain)
	if err != nil {
		slog.Warn("arbiter map rule evaluation failed", "domain", domain, "error", err)
		recordAuditEvent(PolicyAuditEvent{
			Domain:     domain,
			Kind:       "rule",
			DurationUS: time.Since(start).Microseconds(),
			Error:      err.Error(),
		})
		return nil, err
	}
	dc := arbiter.DataFromMap(facts, prog)
	matched, err := arbiter.Eval(prog, dc)
	if err != nil {
		slog.Warn("arbiter map rule evaluation failed", "domain", domain, "error", err)
		recordAuditEvent(PolicyAuditEvent{
			Domain:     domain,
			Kind:       "rule",
			DurationUS: time.Since(start).Microseconds(),
			Error:      err.Error(),
		})
		return nil, err
	}
	ev := PolicyAuditEvent{
		Domain:     domain,
		Kind:       "rule",
		MatchCount: len(matched),
		DurationUS: time.Since(start).Microseconds(),
	}
	if len(matched) > 0 {
		ev.Rule = matched[0].Name
		ev.Action = matched[0].Action
		ev.Priority = matched[0].Priority
		ev.Fallback = matched[0].Fallback
	}
	recordAuditEvent(ev)
	return matched, nil
}
