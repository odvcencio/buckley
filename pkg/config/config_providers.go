package config

import "strings"

// ReadyProviders returns identifiers for providers that have usable configuration.
func (p *ProviderConfig) ReadyProviders() []string {
	var providers []string
	for _, providerID := range []string{"openrouter", "openai", "anthropic", "google", "ollama", "openai_compatible", "litellm", "codex", "agy"} {
		if p.ready(providerID) {
			providers = append(providers, providerID)
		}
	}
	return providers
}

// HasReadyProvider returns true when at least one provider can be used.
func (p *ProviderConfig) HasReadyProvider() bool {
	return len(p.ReadyProviders()) > 0
}

func (c *Config) applyConfiguredProviderHints() {
	if c == nil {
		return
	}
	if c.usesCodexProvider() {
		c.Providers.Codex.Enabled = true
	}
	if c.usesAgyProvider() {
		c.Providers.Agy.Enabled = true
	}
}

func (p *ProviderConfig) ready(providerID string) bool {
	switch providerID {
	case "openrouter":
		return p.OpenRouter.Enabled && p.OpenRouter.APIKey != ""
	case "openai":
		return p.OpenAI.Enabled && p.OpenAI.APIKey != ""
	case "anthropic":
		return p.Anthropic.Enabled && p.Anthropic.APIKey != ""
	case "google":
		return p.Google.Enabled && p.Google.APIKey != ""
	case "ollama":
		return p.Ollama.Enabled
	case "openai_compatible":
		return p.OpenAICompatible.Enabled && strings.TrimSpace(p.OpenAICompatible.BaseURL) != ""
	case "litellm":
		return p.LiteLLM.Enabled
	case "codex":
		return p.Codex.Enabled
	case "agy":
		return p.Agy.Enabled
	default:
		return false
	}
}

func (c *Config) alignModelDefaultsWithProviders() {
	if fallbackProvider := strings.ToLower(strings.TrimSpace(c.Models.DefaultProvider)); fallbackProvider != "" &&
		fallbackProvider != "openrouter" &&
		c.Providers.ready(fallbackProvider) {
		c.Models.DefaultProvider = fallbackProvider
		c.applyProviderModelDefaults(fallbackProvider)
		return
	}

	if c.Providers.ready("openrouter") {
		if c.Models.DefaultProvider == "" {
			c.Models.DefaultProvider = "openrouter"
		}
		return
	}

	fallbackProvider := c.preferredReadyProvider()
	if fallbackProvider == "" {
		return
	}

	if c.Models.DefaultProvider == "" || c.Models.DefaultProvider == "openrouter" {
		c.Models.DefaultProvider = fallbackProvider
	}

	c.applyProviderModelDefaults(fallbackProvider)
}

func (c *Config) preferredReadyProvider() string {
	if providerID := strings.ToLower(strings.TrimSpace(c.Models.DefaultProvider)); c.Providers.ready(providerID) {
		return providerID
	}

	for _, providerID := range []string{"openai", "anthropic", "google", "openai_compatible", "litellm", "ollama", "codex", "agy"} {
		if c.Providers.ready(providerID) {
			return providerID
		}
	}

	return ""
}

func (c *Config) replaceModelIfDefault(field *string, fallback string) {
	if *field == "" || isOpenRouterDefaultModel(*field) {
		*field = fallback
	}
}

// openRouterDefaultModels are the current and former built-in OpenRouter
// defaults. A config still holding one follows the selected provider's
// defaults instead.
var openRouterDefaultModels = map[string]bool{
	defaultOpenRouterChatModel:    true,
	defaultOpenRouterUtilityModel: true,
	"z-ai/glm-5.2":                true,
	"qwen/qwen3.6-flash":          true,
	"qwen/qwen3.7-plus":           true,
	"qwen/qwen3.6-max-preview":    true,
	"moonshotai/kimi-k2.5":        true,
}

func isOpenRouterDefaultModel(modelID string) bool {
	return openRouterDefaultModels[strings.TrimSpace(modelID)]
}

func (c *Config) applyProviderModelDefaults(providerID string) {
	defaults, ok := providerDefaultModels[providerID]
	if !ok {
		return
	}
	c.replaceModelIfDefault(&c.Models.Planning, defaults.Planning)
	c.replaceModelIfDefault(&c.Models.Execution, defaults.Execution)
	c.replaceModelIfDefault(&c.Models.Review, defaults.Review)
	c.replaceModelIfDefault(&c.Models.Utility.Commit, defaults.UtilityCommit)
	c.replaceModelIfDefault(&c.Models.Utility.PR, defaults.UtilityPR)
	c.replaceModelIfDefault(&c.Models.Utility.Compaction, defaults.UtilityCompaction)
	c.replaceModelIfDefault(&c.Models.Utility.TodoPlan, defaults.UtilityTodoPlan)
}

func configuredModelUsesProvider(models []string, providerPrefix, exactName string) bool {
	for _, modelID := range models {
		trimmed := strings.TrimSpace(modelID)
		if strings.EqualFold(trimmed, exactName) || strings.HasPrefix(trimmed, providerPrefix) {
			return true
		}
	}
	return false
}

func (c *Config) usesCodexProvider() bool {
	if c == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(c.Models.DefaultProvider), "codex") {
		return true
	}
	return configuredModelUsesProvider([]string{
		c.Models.Planning,
		c.Models.Execution,
		c.Models.Review,
		c.Models.Utility.Commit,
		c.Models.Utility.PR,
		c.Models.Utility.Compaction,
		c.Models.Utility.TodoPlan,
		c.Buckbot.Model,
		c.Buckbot.CriticModel,
	}, "codex/", "codex")
}

func (c *Config) usesAgyProvider() bool {
	if c == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(c.Models.DefaultProvider), "agy") {
		return true
	}
	return configuredModelUsesProvider([]string{
		c.Models.Planning,
		c.Models.Execution,
		c.Models.Review,
		c.Models.Utility.Commit,
		c.Models.Utility.PR,
		c.Models.Utility.Compaction,
		c.Models.Utility.TodoPlan,
		c.Buckbot.Model,
		c.Buckbot.CriticModel,
	}, "agy/", "agy")
}
