package oneshot

import "m31labs.dev/buckley/pkg/tools"

// Command represents a registered one-shot command.
type Command struct {
	// Name is the command name (e.g., "commit", "pr", "review")
	Name string

	// Description is a short description for help text
	Description string

	// Tool is the tool definition for model invocation
	Tool tools.Definition

	// Builtin indicates this is a core command (vs plugin)
	Builtin bool

	// Source is the path to the plugin file (empty for builtins)
	Source string
}
