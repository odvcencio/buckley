package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"m31labs.dev/buckley/pkg/scratch"
)

func runRecallCommand(args []string) error {
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}
	var (
		query       string
		putGotcha   string
		kind        string
		file        string
		symbol      string
		limit       = 10
		lexicalOnly bool
		jsonOut     bool
	)
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		nextVal := func(flagName string) (string, error) {
			if eq := strings.IndexByte(arg, '='); eq >= 0 {
				return arg[eq+1:], nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", flagName)
			}
			i++
			return args[i], nil
		}
		name := arg
		if eq := strings.IndexByte(arg, '='); eq >= 0 {
			name = arg[:eq]
		}
		switch name {
		case "-h", "--help":
			fmt.Println("Usage: buckley recall [--dir DIR] [--put-gotcha TEXT] [--kind K] [--file F] [--symbol S] [--limit N] [--lexical-only] [--json] [QUERY]")
			return nil
		case "--dir":
			val, verr := nextVal("--dir")
			if verr != nil {
				return verr
			}
			workDir = val
		case "--query", "-q":
			val, verr := nextVal(name)
			if verr != nil {
				return verr
			}
			query = val
		case "--put-gotcha":
			val, verr := nextVal("--put-gotcha")
			if verr != nil {
				return verr
			}
			putGotcha = val
		case "--kind":
			val, verr := nextVal("--kind")
			if verr != nil {
				return verr
			}
			kind = val
		case "--file":
			val, verr := nextVal("--file")
			if verr != nil {
				return verr
			}
			file = val
		case "--symbol":
			val, verr := nextVal("--symbol")
			if verr != nil {
				return verr
			}
			symbol = val
		case "--limit", "-n":
			val, verr := nextVal(name)
			if verr != nil {
				return verr
			}
			var n int
			if _, serr := fmt.Sscanf(val, "%d", &n); serr != nil || n <= 0 {
				return fmt.Errorf("invalid %s value %q", name, val)
			}
			limit = n
		case "--lexical-only":
			lexicalOnly = true
		case "--json":
			jsonOut = true
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("unknown recall flag: %s", arg)
			}
			positional = append(positional, arg)
		}
	}
	if query == "" && len(positional) > 0 {
		query = strings.Join(positional, " ")
	}

	ctx := context.Background()
	if strings.TrimSpace(putGotcha) != "" {
		store, err := scratch.OpenRepoMemory(workDir, scratch.Options{})
		if err != nil {
			return fmt.Errorf("open repo memory: %w", err)
		}
		defer store.Close()

		var entry scratch.Entry
		if strings.TrimSpace(kind) == "" || strings.TrimSpace(kind) == "gotcha" {
			entry, err = scratch.PutGotcha(ctx, store, file, symbol, putGotcha, nil)
		} else {
			entry, err = store.Put(ctx, scratch.Entry{
				Kind:   kind,
				File:   file,
				Symbol: symbol,
				Text:   putGotcha,
			})
		}
		if err != nil {
			return err
		}
		if jsonOut {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]any{"entry": entry, "backend": store.Backend()})
		}
		fmt.Printf("Stored %s (%s) in %s\n", entry.ID, entry.Kind, scratch.RepoMemoryPath(workDir))
		return nil
	}

	if !scratch.RepoMemoryExists(workDir) {
		if jsonOut {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]any{"hits": []scratch.Hit{}, "count": 0, "exists": false})
		}
		fmt.Printf("No persistent repository memory found at %s\n", scratch.RepoMemoryPath(workDir))
		return nil
	}

	store, err := scratch.OpenRepoMemory(workDir, scratch.Options{})
	if err != nil {
		return fmt.Errorf("open repo memory: %w", err)
	}
	defer store.Close()

	if strings.TrimSpace(query) == "" {
		query = strings.TrimSpace(strings.TrimSpace(file) + " " + symbol)
	}
	if strings.TrimSpace(query) == "" {
		query = "gotcha"
	}
	hits, err := store.Query(ctx, scratch.QueryOptions{
		Query:       query,
		Kind:        kind,
		File:        file,
		Symbol:      symbol,
		Limit:       limit,
		LexicalOnly: lexicalOnly,
	})
	if err != nil {
		return err
	}
	if hits == nil {
		hits = []scratch.Hit{}
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"hits": hits, "count": len(hits), "exists": true, "backend": store.Backend()})
	}
	if len(hits) == 0 {
		fmt.Println("No matching repository memories found.")
		return nil
	}
	for _, h := range hits {
		var meta []string
		if h.Entry.Kind != "" {
			meta = append(meta, h.Entry.Kind)
		}
		if h.Entry.File != "" {
			meta = append(meta, h.Entry.File)
		}
		if h.Entry.Symbol != "" {
			meta = append(meta, h.Entry.Symbol)
		}
		prefix := ""
		if len(meta) > 0 {
			prefix = "[" + strings.Join(meta, " | ") + "] "
		}
		fmt.Printf("- %s%s (score=%.3f)\n", prefix, h.Entry.Text, h.Score)
	}
	return nil
}
