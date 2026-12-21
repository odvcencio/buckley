package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/odvcencio/cells"
	"m31labs.dev/buckley/pkg/overlay"
)

type initOptions struct {
	project        bool
	force          bool
	nonInteractive bool
	jsonOut        bool
}

type initIsolationSummary struct {
	Backend         string `json:"backend,omitempty"`
	MaxTier         uint8  `json:"max_tier"`
	TrustBoundary   string `json:"trust_boundary,omitempty"`
	MultiTenantSafe bool   `json:"multi_tenant_safe"`
	Error           string `json:"error,omitempty"`
}

type initResult struct {
	ConfigPath        string               `json:"config_path"`
	Scope             string               `json:"scope"`
	Created           bool                 `json:"created"`
	Overwritten       bool                 `json:"overwritten,omitempty"`
	SkippedExisting   bool                 `json:"skipped_existing,omitempty"`
	DetectedProviders []string             `json:"detected_providers,omitempty"`
	DefaultProvider   string               `json:"default_provider,omitempty"`
	Isolation         initIsolationSummary `json:"isolation"`
}

type initProviderProbe struct {
	id     string
	envVar string
	nonEmp func(string) bool
}

var initProviderProbes = []initProviderProbe{
	{id: "openrouter", envVar: "OPENROUTER_API_KEY", nonEmp: isNonEmptyEnv},
	{id: "openai", envVar: "OPENAI_API_KEY", nonEmp: isNonEmptyEnv},
	{id: "anthropic", envVar: "ANTHROPIC_API_KEY", nonEmp: isNonEmptyEnv},
	{id: "google", envVar: "GOOGLE_API_KEY", nonEmp: isNonEmptyEnv},
	{id: "ollama", envVar: "BUCKLEY_OLLAMA_ENABLED", nonEmp: isTruthyEnv},
	{id: "openai_compatible", envVar: "BUCKLEY_OPENAI_COMPATIBLE_BASE_URL", nonEmp: isNonEmptyEnv},
	{id: "codex", envVar: "BUCKLEY_CODEX_ENABLED", nonEmp: isTruthyEnv},
}

func isNonEmptyEnv(v string) bool { return strings.TrimSpace(v) != "" }

func isTruthyEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func detectInitProviders() []string {
	var found []string
	for _, p := range initProviderProbes {
		if p.nonEmp(os.Getenv(p.envVar)) {
			found = append(found, p.id)
		}
	}
	return found
}

func renderStarterConfig(defaultProvider string) string {
	var b strings.Builder
	b.WriteString("# Buckley starter configuration\n")
	if defaultProvider != "" {
		b.WriteString("# Detected provider from environment: ")
		b.WriteString(defaultProvider)
		b.WriteString("\n")
		b.WriteString("models:\n")
		b.WriteString("  default_provider: ")
		b.WriteString(defaultProvider)
		b.WriteString("\n")
	} else {
		b.WriteString("# No provider API key detected in environment yet.\n")
		b.WriteString("# Set OPENROUTER_API_KEY, OPENAI_API_KEY, ANTHROPIC_API_KEY, or GOOGLE_API_KEY,\n")
		b.WriteString("# or enable a local provider (BUCKLEY_OLLAMA_ENABLED=1, BUCKLEY_OPENAI_COMPATIBLE_BASE_URL).\n")
		b.WriteString("# models:\n")
		b.WriteString("#   default_provider: openrouter\n")
	}
	b.WriteString("\n# Add MCP stdio tool servers with:\n")
	b.WriteString("#   buckley mcp add <name> -- <command> [args...]\n")
	return b.String()
}

func runInitCommand(args []string) error {
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("init: getwd: %w", err)
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("init: home dir: %w", err)
	}
	return runInitCommandWithIO(context.Background(), args, workDir, homeDir, os.Stdout, os.Stderr)
}

func runInitCommandWithIO(ctx context.Context, args []string, workDir, homeDir string, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	var opts initOptions
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&opts.project, "project", false, "write ./.buckley/config.yaml instead of ~/.buckley/config.yaml")
	fs.BoolVar(&opts.force, "force", false, "overwrite existing configuration file")
	fs.BoolVar(&opts.nonInteractive, "non-interactive", false, "never prompt on stdin")
	fs.BoolVar(&opts.jsonOut, "json", false, "print machine-readable JSON summary")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("init: unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	scope := "user"
	target := filepath.Join(homeDir, ".buckley", "config.yaml")
	perm := os.FileMode(0o600)
	if opts.project {
		scope = "project"
		target = filepath.Join(workDir, ".buckley", "config.yaml")
		perm = 0o644
	}

	detected := detectInitProviders()
	defaultProvider := ""
	if len(detected) > 0 {
		defaultProvider = detected[0]
	}

	res := initResult{
		ConfigPath:        target,
		Scope:             scope,
		DetectedProviders: detected,
		DefaultProvider:   defaultProvider,
	}

	_, statErr := os.Stat(target)
	exists := statErr == nil
	if exists && !opts.force {
		res.SkippedExisting = true
	} else {
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fmt.Errorf("init: create config dir: %w", err)
		}
		content := renderStarterConfig(defaultProvider)
		if err := os.WriteFile(target, []byte(content), perm); err != nil {
			return fmt.Errorf("init: write config %s: %w", target, err)
		}
		if exists {
			res.Overwritten = true
		} else {
			res.Created = true
		}
	}

	caps, probeErr := overlay.ProbeCellCapabilities(ctx, workDir)
	if probeErr != nil {
		res.Isolation.Error = probeErr.Error()
	} else {
		res.Isolation = initIsolationSummary{
			Backend:         caps.Backend,
			MaxTier:         caps.MaxTier,
			TrustBoundary:   caps.TrustBoundary,
			MultiTenantSafe: caps.MultiTenantSafe,
		}
	}

	if opts.jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}

	switch {
	case res.SkippedExisting:
		fmt.Fprintf(stdout, "Existing %s config preserved: %s (pass --force to overwrite)\n", scope, target)
	case res.Overwritten:
		fmt.Fprintf(stdout, "Overwrote %s config: %s\n", scope, target)
	default:
		fmt.Fprintf(stdout, "Created %s config: %s\n", scope, target)
	}
	if len(detected) > 0 {
		fmt.Fprintf(stdout, "Detected providers: %s\n", strings.Join(detected, ", "))
	} else {
		fmt.Fprintln(stdout, "Detected providers: none (set an API key or local endpoint env var)")
	}
	if res.Isolation.Error != "" {
		fmt.Fprintf(stdout, "Isolation probe: error (%s)\n", res.Isolation.Error)
	} else {
		fmt.Fprintf(stdout, "Isolation: backend=%s max_tier=%d trust_boundary=%s multi_tenant_safe=%t\n",
			res.Isolation.Backend, res.Isolation.MaxTier, res.Isolation.TrustBoundary, res.Isolation.MultiTenantSafe)
		if res.Isolation.MaxTier < uint8(cells.TierDedicatedVM) {
			fmt.Fprintln(stdout, "  (Tier-2 hardware VM unavailable; run 'buckley doctor isolation' for setup hints)")
		}
	}
	fmt.Fprintln(stdout, "\nNext steps:")
	fmt.Fprintln(stdout, "  buckley                   # start interactive session")
	fmt.Fprintln(stdout, "  buckley doctor isolation  # inspect sandbox/VM capabilities")
	fmt.Fprintln(stdout, "  buckley mcp add           # register an MCP stdio server")
	fmt.Fprintln(stdout, "  buckley agent swarm       # run a parallel .eus swarm")
	return nil
}
