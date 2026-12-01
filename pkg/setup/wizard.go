package setup

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/term"
)

// Dependency represents a setup prerequisite
type Dependency struct {
	Name        string
	Type        string
	CheckFunc   func() bool
	InstallFunc func() error
	Prompt      string
	DocsLink    string
}

// ProviderOption describes a model provider that can be configured by the setup wizard.
type ProviderOption struct {
	ID              string
	Name            string
	EnvKey          string
	BaseURLEnvKey   string
	DefaultBaseURL  string
	EnableEnvKey    string
	CommandEnvKey   string
	DefaultCommand  string
	RequiresAPIKey  bool
	OptionalAPIKey  bool
	DocsLink        string
	SetupHint       string
}

// SupportedProviders returns the model providers supported by the setup wizard.
func SupportedProviders() []ProviderOption {
	return []ProviderOption{
		{
			ID:             "openrouter",
			Name:           "OpenRouter",
			EnvKey:         "OPENROUTER_API_KEY",
			RequiresAPIKey: true,
			DocsLink:       "https://openrouter.ai/keys",
			SetupHint:      "Visit https://openrouter.ai/keys to create an API key.",
		},
		{
			ID:             "openai",
			Name:           "OpenAI",
			EnvKey:         "OPENAI_API_KEY",
			RequiresAPIKey: true,
			DocsLink:       "https://platform.openai.com/api-keys",
			SetupHint:      "Visit https://platform.openai.com/api-keys to create an API key.",
		},
		{
			ID:             "anthropic",
			Name:           "Anthropic",
			EnvKey:         "ANTHROPIC_API_KEY",
			RequiresAPIKey: true,
			DocsLink:       "https://console.anthropic.com/settings/keys",
			SetupHint:      "Visit https://console.anthropic.com/settings/keys to create an API key.",
		},
		{
			ID:             "google",
			Name:           "Google AI (Gemini)",
			EnvKey:         "GOOGLE_API_KEY",
			RequiresAPIKey: true,
			DocsLink:       "https://aistudio.google.com/app/apikey",
			SetupHint:      "Visit https://aistudio.google.com/app/apikey to create an API key.",
		},
		{
			ID:             "ollama",
			Name:           "Ollama (Local)",
			EnableEnvKey:   "BUCKLEY_OLLAMA_ENABLED",
			BaseURLEnvKey:  "BUCKLEY_OLLAMA_BASE_URL",
			DefaultBaseURL: "http://localhost:11434",
			DocsLink:       "https://ollama.com",
			SetupHint:      "Configure your local or remote Ollama server URL.",
		},
		{
			ID:             "openai-compatible",
			Name:           "OpenAI-Compatible",
			EnableEnvKey:   "BUCKLEY_OPENAI_COMPATIBLE_ENABLED",
			BaseURLEnvKey:  "BUCKLEY_OPENAI_COMPATIBLE_BASE_URL",
			DefaultBaseURL: "http://localhost:8080/v1",
			EnvKey:         "BUCKLEY_OPENAI_COMPATIBLE_API_KEY",
			OptionalAPIKey: true,
			SetupHint:      "Configure an OpenAI-compatible endpoint URL and optional API key.",
		},
		{
			ID:             "codex",
			Name:           "Codex CLI",
			EnableEnvKey:   "BUCKLEY_CODEX_ENABLED",
			CommandEnvKey:  "BUCKLEY_CODEX_COMMAND",
			DefaultCommand: "codex",
			SetupHint:      "Enable the local Codex CLI provider.",
		},
	}
}

// Checker validates that required dependencies are present
type Checker struct {
	required []Dependency
}

// NewChecker constructs a dependency checker with default requirements
func NewChecker() *Checker {
	return &Checker{
		required: []Dependency{
			providerDependency(),
			gitDependency(),
		},
	}
}

// NewCheckerForReadyProvider constructs a dependency checker for a configuration that already has a ready model provider.
func NewCheckerForReadyProvider() *Checker {
	return &Checker{
		required: []Dependency{
			gitDependency(),
		},
	}
}

// CheckAll returns the dependencies that are currently missing
func (c *Checker) CheckAll() ([]Dependency, error) {
	missing := []Dependency{}
	for _, dep := range c.required {
		if dep.CheckFunc == nil {
			continue
		}
		if !dep.CheckFunc() {
			missing = append(missing, dep)
		}
	}
	return missing, nil
}

// RunWizard guides the user through installing missing dependencies
func (c *Checker) RunWizard(missing []Dependency) error {
	if len(missing) == 0 {
		return nil
	}

	fmt.Println("🔧 Buckley Setup Wizard")
	fmt.Println("Some required dependencies are missing.")

	reader := bufio.NewReader(os.Stdin)

	for i, dep := range missing {
		fmt.Printf("[%d/%d] %s (%s)\n", i+1, len(missing), dep.Name, dep.Type)
		if dep.Prompt != "" {
			fmt.Println(dep.Prompt)
		}
		if dep.DocsLink != "" {
			fmt.Printf("Docs: %s\n", dep.DocsLink)
		}

		if dep.InstallFunc == nil {
			fmt.Println("Please install manually and re-run Buckley.")
			continue
		}

		fmt.Print("\nSet this up now? [Y/n]: ")
		choice, _ := reader.ReadString('\n')
		if strings.TrimSpace(strings.ToLower(choice)) == "n" {
			fmt.Println("Skipping. Buckley cannot continue until this is resolved.")
			continue
		}

		if err := dep.InstallFunc(); err != nil {
			return fmt.Errorf("%s setup failed: %w", dep.Name, err)
		}

		fmt.Println("✓ Done!")
	}

	return nil
}

func providerDependency() Dependency {
	return Dependency{
		Name:      "Model Provider",
		Type:      "provider",
		CheckFunc: hasAnyConfiguredProvider,
		InstallFunc: func() error {
			reader := bufio.NewReader(os.Stdin)
			return configureProviderInteractive(reader, readSecretInput, os.Stdout)
		},
		Prompt:   "Buckley needs at least one configured model provider (OpenRouter, OpenAI, Anthropic, Google, Ollama, OpenAI-Compatible, or Codex).",
		DocsLink: "https://openrouter.ai/keys",
	}
}

func openRouterDependency() Dependency {
	return Dependency{
		Name: "OpenRouter API Key",
		Type: "env_var",
		CheckFunc: func() bool {
			// Check environment variable first
			if strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")) != "" {
				return true
			}
			// Check config.env file as fallback
			return checkConfigEnvFile() != ""
		},
		InstallFunc: func() error {
			fmt.Println("1. Visit https://openrouter.ai/keys")
			fmt.Println("2. Create a new API key")
			fmt.Print("\nPaste your API key: ")

			apiKey, err := readSecretInput()
			if err != nil {
				return err
			}
			apiKey = strings.TrimSpace(apiKey)
			if apiKey == "" {
				return errors.New("API key cannot be empty")
			}

			if err := validateAPIKey(apiKey); err != nil {
				return err
			}

			fmt.Print("Save key for future runs? [Y/n]: ")
			if confirmDefaultYes() {
				if err := persistAPIKey(apiKey); err != nil {
					return err
				}
				fmt.Println("Saved to ~/.buckley/config.env. Add 'source ~/.buckley/config.env' to your shell profile.")
			}

			// Make key available for current process
			_ = os.Setenv("OPENROUTER_API_KEY", apiKey)
			return nil
		},
		Prompt:   "Buckley needs your OpenRouter API key to talk to models.",
		DocsLink: "https://openrouter.ai/keys",
	}
}

func hasAnyConfiguredProvider() bool {
	fileEnv := readConfigEnvFile()
	lookup := func(key string) string {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
		return strings.TrimSpace(fileEnv[key])
	}

	for _, provider := range SupportedProviders() {
		if provider.RequiresAPIKey && provider.EnvKey != "" {
			if lookup(provider.EnvKey) != "" {
				return true
			}
		}
		if provider.EnableEnvKey != "" && isTruthyEnv(lookup(provider.EnableEnvKey)) {
			return true
		}
		if provider.BaseURLEnvKey != "" && lookup(provider.BaseURLEnvKey) != "" {
			return true
		}
		if provider.CommandEnvKey != "" && lookup(provider.CommandEnvKey) != "" {
			return true
		}
	}
	return false
}

func isTruthyEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func configureProviderInteractive(reader *bufio.Reader, secretReader func() (string, error), out io.Writer) error {
	providers := SupportedProviders()
	fmt.Fprintln(out, "Choose a model provider:")
	for i, p := range providers {
		fmt.Fprintf(out, "  %d) %s\n", i+1, p.Name)
	}
	fmt.Fprintf(out, "\nSelect provider [1-%d] (default 1): ", len(providers))

	choiceRaw, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read provider selection: %w", err)
	}
	provider, err := resolveProviderSelection(strings.TrimSpace(choiceRaw), providers)
	if err != nil {
		return err
	}

	if provider.SetupHint != "" {
		fmt.Fprintln(out, provider.SetupHint)
	}

	updates := make(map[string]string)

	if provider.EnableEnvKey != "" {
		updates[provider.EnableEnvKey] = "1"
	}

	if provider.BaseURLEnvKey != "" {
		fmt.Fprintf(out, "Base URL [%s]: ", provider.DefaultBaseURL)
		baseURLRaw, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return fmt.Errorf("read base URL: %w", readErr)
		}
		baseURL := strings.TrimSpace(baseURLRaw)
		if baseURL == "" {
			baseURL = provider.DefaultBaseURL
		}
		updates[provider.BaseURLEnvKey] = baseURL
	}

	if provider.CommandEnvKey != "" {
		fmt.Fprintf(out, "Command [%s]: ", provider.DefaultCommand)
		cmdRaw, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return fmt.Errorf("read command: %w", readErr)
		}
		cmd := strings.TrimSpace(cmdRaw)
		if cmd != "" && cmd != provider.DefaultCommand {
			updates[provider.CommandEnvKey] = cmd
		}
	}

	if provider.RequiresAPIKey || provider.OptionalAPIKey {
		if provider.OptionalAPIKey {
			fmt.Fprint(out, "API key (optional, press Enter to skip): ")
		} else {
			fmt.Fprintf(out, "Paste your %s API key: ", provider.Name)
		}
		apiKey, secretErr := secretReader()
		if secretErr != nil {
			return fmt.Errorf("read API key: %w", secretErr)
		}
		apiKey = strings.TrimSpace(apiKey)
		if provider.RequiresAPIKey {
			if apiKey == "" {
				return errors.New("API key cannot be empty")
			}
			if err := validateAPIKey(apiKey); err != nil {
				return err
			}
		}
		if apiKey != "" {
			updates[provider.EnvKey] = apiKey
		}
	}

	fmt.Fprint(out, "Save settings to ~/.buckley/config.env for future runs? [Y/n]: ")
	if confirmDefaultYesFromReader(reader) {
		if err := persistEnvVars(updates); err != nil {
			return err
		}
		fmt.Fprintln(out, "Saved to ~/.buckley/config.env. Add 'source ~/.buckley/config.env' to your shell profile.")
	}

	for k, v := range updates {
		_ = os.Setenv(k, v)
	}
	return nil
}

func resolveProviderSelection(choice string, providers []ProviderOption) (ProviderOption, error) {
	if choice == "" {
		return providers[0], nil
	}
	lower := strings.ToLower(choice)
	for i, p := range providers {
		if lower == fmt.Sprintf("%d", i+1) || lower == p.ID || lower == strings.ToLower(p.Name) {
			return p, nil
		}
	}
	return ProviderOption{}, fmt.Errorf("unknown provider selection %q", choice)
}

func gitDependency() Dependency {
	return Dependency{
		Name: "Git",
		Type: "binary",
		CheckFunc: func() bool {
			_, err := exec.LookPath("git")
			return err == nil
		},
		Prompt:   "Install Git so Buckley can manage repositories and worktrees.",
		DocsLink: "https://git-scm.com/downloads",
	}
}

func readSecretInput() (string, error) {
	bytePassword, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return "", err
	}
	return string(bytePassword), nil
}

func confirmDefaultYes() bool {
	return confirmDefaultYesFromReader(bufio.NewReader(os.Stdin))
}

func confirmDefaultYesFromReader(reader *bufio.Reader) bool {
	response, _ := reader.ReadString('\n')
	response = strings.TrimSpace(strings.ToLower(response))
	return response == "" || response == "y" || response == "yes"
}

func validateAPIKey(key string) error {
	if len(key) < 8 {
		return errors.New("API key looks too short")
	}
	// Full validation will occur during client initialization.
	return nil
}

func persistAPIKey(apiKey string) error {
	return persistEnvVar("OPENROUTER_API_KEY", apiKey)
}

func persistEnvVar(key, value string) error {
	return persistEnvVars(map[string]string{key: value})
}

// persistEnvVars safely merge-updates ~/.buckley/config.env, preserving comments
// and unrelated keys, and atomically replaces the file with 0600 permissions.
func persistEnvVars(updates map[string]string) error {
	if len(updates) == 0 {
		return nil
	}
	for k, v := range updates {
		if !isValidEnvKey(k) {
			return fmt.Errorf("invalid environment variable name %q", k)
		}
		if strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("invalid value for %s: control characters not allowed", k)
		}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to locate home directory: %w", err)
	}

	dir := filepath.Join(home, ".buckley")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to create %s: %w", dir, err)
	}

	envPath := filepath.Join(dir, "config.env")
	var existingContent string
	if data, readErr := os.ReadFile(envPath); readErr == nil {
		existingContent = string(data)
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("failed to read %s: %w", envPath, readErr)
	}

	merged := mergeConfigEnvContent(existingContent, updates)
	if err := writeFileAtomic(envPath, []byte(merged), 0o600); err != nil {
		return fmt.Errorf("failed to write %s: %w", envPath, err)
	}

	return nil
}

func mergeConfigEnvContent(existing string, updates map[string]string) string {
	remaining := make(map[string]string, len(updates))
	for k, v := range updates {
		remaining[k] = v
	}

	var outLines []string
	if existing != "" {
		rawLines := strings.Split(strings.TrimSuffix(existing, "\n"), "\n")
		for _, rawLine := range rawLines {
			if key, ok := parseConfigEnvLineKey(rawLine); ok {
				if val, exists := remaining[key]; exists {
					outLines = append(outLines, formatEnvExport(key, val))
					delete(remaining, key)
					continue
				}
			}
			outLines = append(outLines, rawLine)
		}
	}

	if len(remaining) > 0 {
		keys := make([]string, 0, len(remaining))
		for k := range remaining {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			outLines = append(outLines, formatEnvExport(k, remaining[k]))
		}
	}

	if len(outLines) == 0 {
		return ""
	}
	return strings.Join(outLines, "\n") + "\n"
}

func formatEnvExport(key, value string) string {
	escaped := strings.ReplaceAll(value, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return fmt.Sprintf("export %s=\"%s\"", key, escaped)
}

func parseConfigEnvLineKey(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", false
	}
	if strings.HasPrefix(trimmed, "export ") {
		trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "export "))
	}
	idx := strings.IndexByte(trimmed, '=')
	if idx <= 0 {
		return "", false
	}
	key := strings.TrimSpace(trimmed[:idx])
	if !isValidEnvKey(key) {
		return "", false
	}
	return key, true
}

func isValidEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i, r := range key {
		isLetter := (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '_'
		isDigit := r >= '0' && r <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config.env.*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// checkConfigEnvFile reads ~/.buckley/config.env and extracts OPENROUTER_API_KEY
func checkConfigEnvFile() string {
	return readConfigEnvFile()["OPENROUTER_API_KEY"]
}

func readConfigEnvFile() map[string]string {
	values := make(map[string]string)
	home, err := os.UserHomeDir()
	if err != nil {
		return values
	}

	envPath := filepath.Join(home, ".buckley", "config.env")
	data, err := os.ReadFile(envPath)
	if err != nil {
		return values
	}

	// Parse simple KEY=value format (with optional 'export' prefix)
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		line = strings.TrimSpace(line)
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
			val = strings.ReplaceAll(val, `\"`, `"`)
			val = strings.ReplaceAll(val, `\\`, `\`)
		}
		if key != "" {
			values[key] = val
		}
	}

	return values
}
