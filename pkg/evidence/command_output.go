package evidence

import "context"

// CommandOutputScope associates captured command streams with their owner.
type CommandOutputScope struct {
	Store     Store
	RunID     string
	SessionID string
	TaskID    string
}

type commandOutputScopeKey struct{}

func WithCommandOutputScope(ctx context.Context, scope CommandOutputScope) context.Context {
	return context.WithValue(ctx, commandOutputScopeKey{}, scope)
}

func CommandOutputScopeFromContext(ctx context.Context) CommandOutputScope {
	scope, _ := ctx.Value(commandOutputScopeKey{}).(CommandOutputScope)
	return scope
}
