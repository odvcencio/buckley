package tools

import "testing"

func TestDefinitionFormats(t *testing.T) {
	def := Definition{
		Name:        "my_tool",
		Description: "Does something",
		Parameters: ObjectSchema(
			map[string]Property{
				"input": StringProperty("The input"),
			},
			"input",
		),
	}

	openai := def.ToOpenAIFormat()
	if openai["type"] != "function" {
		t.Errorf("expected type 'function', got %v", openai["type"])
	}
	fn := openai["function"].(map[string]any)
	if fn["name"] != "my_tool" {
		t.Errorf("expected name 'my_tool', got %v", fn["name"])
	}

	anthropic := def.ToAnthropicFormat()
	if anthropic["name"] != "my_tool" {
		t.Errorf("expected name 'my_tool', got %v", anthropic["name"])
	}
	if anthropic["input_schema"] == nil {
		t.Error("expected input_schema to be set")
	}
}

func TestToolCallUnmarshal(t *testing.T) {
	tc := ToolCall{
		ID:        "call_123",
		Name:      "test_tool",
		Arguments: []byte(`{"name": "test", "value": 42}`),
	}

	var result struct {
		Name  string `json:"name"`
		Value int    `json:"value"`
	}

	if err := tc.Unmarshal(&result); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	if result.Name != "test" {
		t.Errorf("expected name 'test', got %q", result.Name)
	}
	if result.Value != 42 {
		t.Errorf("expected value 42, got %d", result.Value)
	}
}
