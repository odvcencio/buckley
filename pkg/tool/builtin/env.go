package builtin

import (
	"sort"

	"m31labs.dev/buckley/internal/toolenv"
)

func mergeEnv(base []string, overrides map[string]string) []string {
	return toolenv.Merge(base, envPairs(overrides))
}

func envPairs(env map[string]string) []string {
	env = toolenv.Sanitize(env)
	if len(env) == 0 {
		return nil
	}
	pairs := make([]string, 0, len(env))
	for k, v := range env {
		pairs = append(pairs, k+"="+v)
	}
	sort.Strings(pairs)
	return pairs
}
