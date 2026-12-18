package builtin

import "context"

// ResourceProvider resolves a single authorized resource into text. Implementations
// must enforce host-specific scope and inherited permissions before returning data.
type ResourceProvider interface {
	ReadResource(ctx context.Context, uri ResourceURI) (string, error)
}

// ResourceReadTool is a read-only, bounded reader for explicitly supported resource URIs.
type ResourceReadTool struct {
	Provider ResourceProvider
}

func (t *ResourceReadTool) Name() string { return "read_resource" }
func (t *ResourceReadTool) Description() string {
	return "Read a page of an authorized agent, artifact, skill, conflict, PR, or Hypha resource."
}
func (t *ResourceReadTool) Parameters() ParameterSchema {
	return ParameterSchema{Type: "object", Properties: map[string]PropertySchema{
		"uri":    {Type: "string", Description: "agent://id/answer, agent://id/findings/0, artifact://run/id, skill://name, conflict://N/ours, pr://owner/repo/N, or hypha://org/space/object/id"},
		"offset": {Type: "integer", Description: "Zero-based character offset", Default: 0},
		"limit":  {Type: "integer", Description: "Maximum characters (1-20000)", Default: 4000},
	}, Required: []string{"uri"}}
}

func (t *ResourceReadTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}
func (t *ResourceReadTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	u, ok := params["uri"].(string)
	if !ok {
		return &Result{Success: false, Error: "uri parameter must be a string"}, nil
	}
	parsed, err := ParseResourceURI(u)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	if t == nil || t.Provider == nil {
		return &Result{Success: false, Error: "resource reader is not configured"}, nil
	}
	raw, err := t.Provider.ReadResource(ctx, parsed)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	if len(raw) > 2<<20 {
		return &Result{Error: "resource exceeds 2 MiB"}, nil
	}
	text := []rune(raw)
	offset := parseInt(params["offset"], 0)
	limit := parseInt(params["limit"], 4000)
	if offset < 0 || offset > len(text) {
		return &Result{Success: false, Error: "offset out of range"}, nil
	}
	if limit < 1 {
		return &Result{Success: false, Error: "limit must be positive"}, nil
	}
	if limit > 20000 {
		limit = 20000
	}
	end := offset + limit
	if end > len(text) {
		end = len(text)
	}
	return &Result{Success: true, Data: map[string]any{"uri": parsed.String(), "content": string(text[offset:end]), "offset": offset, "total": len(text), "has_more": end < len(text)}}, nil
}
