package rules

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

//go:generate go test -run=TestCompiledDefaults_MatchSources -update-compiled-rules

//go:embed all:rules
var defaultRules embed.FS

// Loader loads .arb rule files from embedded defaults or user overrides.
type Loader struct {
	overrideDir string
}

// NewLoader creates a loader. If overrideDir is empty, only embedded defaults are used.
func NewLoader(overrideDir string) *Loader {
	return &Loader{overrideDir: overrideDir}
}

// Load returns the .arb source for the given domain.
// Checks user override directory first, falls back to embedded default.
// Domain may be slash-separated (e.g. "permissions/escalation").
func validateRuleDomain(domain string) error {
	if strings.TrimSpace(domain) == "" {
		return fmt.Errorf("rule domain is empty")
	}
	if strings.HasPrefix(domain, "/") || strings.HasSuffix(domain, "/") || strings.Contains(domain, "\\") {
		return fmt.Errorf("invalid rule domain %q", domain)
	}
	for _, r := range domain {
		if r < ' ' || r == 0x7f {
			return fmt.Errorf("invalid rule domain %q: contains control character", domain)
		}
	}
	if filepath.IsAbs(domain) {
		return fmt.Errorf("invalid rule domain %q: absolute paths are not allowed", domain)
	}
	for _, seg := range strings.Split(domain, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("invalid rule domain %q: invalid path segment %q", domain, seg)
		}
	}
	return nil
}

func (l *Loader) Load(domain string) ([]byte, error) {
	if err := validateRuleDomain(domain); err != nil {
		return nil, err
	}
	filename := domain + ".arb"

	// Check user override
	if l.overrideDir != "" {
		baseAbs, err := filepath.Abs(l.overrideDir)
		if err == nil {
			baseEval := baseAbs
			if resolved, rerr := filepath.EvalSymlinks(baseAbs); rerr == nil {
				baseEval = resolved
			}
			path := filepath.Join(baseAbs, filepath.FromSlash(filename))
			targetEval := path
			if resolved, rerr := filepath.EvalSymlinks(path); rerr == nil {
				targetEval = resolved
			} else if !os.IsNotExist(rerr) {
				return nil, fmt.Errorf("resolve override rule %q: %w", domain, rerr)
			}
			rel, rerr := filepath.Rel(baseEval, targetEval)
			if rerr != nil || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil, fmt.Errorf("rule override %q escapes override directory", domain)
			}
			if data, err := os.ReadFile(targetEval); err == nil {
				return data, nil
			}
		}
	}

	// Fall back to embedded default
	data, err := defaultRules.ReadFile("rules/" + filename)
	if err != nil {
		return nil, fmt.Errorf("rule domain %q not found: %w", domain, err)
	}
	return data, nil
}

// LoadEmbedded returns the embedded default .arb source for the domain.
func (l *Loader) LoadEmbedded(domain string) ([]byte, error) {
	if err := validateRuleDomain(domain); err != nil {
		return nil, err
	}
	return defaultRules.ReadFile("rules/" + domain + ".arb")
}

// LoadOverride returns the user override .arb source if one exists.
func (l *Loader) LoadOverride(domain string) ([]byte, bool, error) {
	if err := validateRuleDomain(domain); err != nil {
		return nil, false, err
	}
	if l == nil || strings.TrimSpace(l.overrideDir) == "" {
		return nil, false, nil
	}
	path := filepath.Join(l.overrideDir, filepath.FromSlash(domain+".arb"))
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// Domains returns all available domain names from embedded defaults.
// Subdirectory domains are returned as slash-separated paths (e.g. "permissions/escalation").
func (l *Loader) Domains() ([]string, error) {
	var domains []string
	err := fs.WalkDir(defaultRules, "rules", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if filepath.Ext(d.Name()) != ".arb" {
			return nil
		}
		rel := strings.TrimPrefix(path, "rules/")
		domain := strings.TrimSuffix(rel, ".arb")
		domains = append(domains, domain)
		return nil
	})
	return domains, err
}
