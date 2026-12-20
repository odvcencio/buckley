package worktree

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestComposeTemplateValueEscapesYAMLInjection(t *testing.T) {
	value := "safe-value\n    privileged: true"
	mgr := &Manager{}
	rendered := mgr.renderComposeTemplate("services:\n  dev:\n    environment:\n      CUSTOM_VAR: {{ENV_CUSTOM_VAR}}\n", "/worktree", &ContainerSpec{
		Env: map[string]string{"custom_var": value},
	})

	var compose map[string]any
	if err := yaml.Unmarshal([]byte(rendered), &compose); err != nil {
		t.Fatalf("rendered compose is invalid YAML: %v", err)
	}
	if _, ok := compose["privileged"]; ok {
		t.Fatalf("malicious value injected a top-level privileged key: %s", rendered)
	}

	var services map[string]any
	services, ok := compose["services"].(map[string]any)
	if !ok {
		t.Fatalf("services has unexpected type: %T", compose["services"])
	}
	dev, ok := services["dev"].(map[string]any)
	if !ok {
		t.Fatalf("dev service has unexpected type: %T", services["dev"])
	}
	environment, ok := dev["environment"].(map[string]any)
	if !ok {
		t.Fatalf("environment has unexpected type: %T", dev["environment"])
	}
	if got, ok := environment["CUSTOM_VAR"].(string); !ok || !strings.Contains(got, "privileged: true") {
		t.Fatalf("malicious value was not retained as an environment scalar: %#v", environment["CUSTOM_VAR"])
	}
}

func TestSanitizeComposeTemplateValuePreservesCleanValue(t *testing.T) {
	const value = "custom_value"
	if got := sanitizeComposeTemplateValue(value); got != value {
		t.Errorf("sanitizeComposeTemplateValue(%q) = %q, want unchanged", value, got)
	}
}

func TestSanitizeComposeTemplateValueStripsNUL(t *testing.T) {
	if got := sanitizeComposeTemplateValue("custom\x00_value"); got != "custom_value" {
		t.Errorf("sanitizeComposeTemplateValue did not strip NUL: %q", got)
	}
}

func TestSanitizeComposeTemplateValueQuotesYAMLSyntax(t *testing.T) {
	for _, value := range []string{"value: other", "# comment", "- indicator", "[item]"} {
		if got := sanitizeComposeTemplateValue(value); got == value {
			t.Errorf("sanitizeComposeTemplateValue(%q) did not quote unsafe value", value)
		}
	}
}

// Ensure the plain safe value remains unquoted when substituted into a template.
func TestComposeTemplateSafeValueRemainsUnquoted(t *testing.T) {
	rendered := (&Manager{}).renderComposeTemplate("- CUSTOM_VAR={{ENV_CUSTOM_VAR}}", "/worktree", &ContainerSpec{
		Env: map[string]string{"custom_var": "custom_value"},
	})
	if rendered != "- CUSTOM_VAR=custom_value" {
		t.Errorf("rendered clean value = %q, want unquoted scalar", rendered)
	}
}

