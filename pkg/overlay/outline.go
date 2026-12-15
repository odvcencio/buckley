package overlay

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"m31labs.dev/canopy/pkg/model"
)

// OutlineBytes builds a format_version=1 Canopy-compatible outline for data
// using the in-process Canopy tree-sitter parser and index builder.
func OutlineBytes(relPath string, data []byte, limit int, cursor string) (map[string]any, error) {
	if strings.TrimSpace(relPath) == "" {
		return nil, fmt.Errorf("outline path is required")
	}
	if limit < 1 {
		limit = 40
	}
	if limit > 100 {
		limit = 100
	}

	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])

	offset := 0
	if cursor != "" {
		parsedOffset, err := parseOutlineCursor(cursor, shaHex[:8])
		if err != nil {
			return nil, err
		}
		offset = parsedOffset
	}

	langName := "text"
	var symbols []model.Symbol
	if builder := sharedIndexBuilder(); builder != nil {
		if parser, ok := builder.ParserForPath(relPath); ok && parser != nil {
			summary, err := parser.Parse(relPath, data)
			if err != nil {
				return nil, fmt.Errorf("parse outline for %q: %w", relPath, err)
			}
			if summary.Language != "" {
				langName = summary.Language
			}
			symbols = append([]model.Symbol(nil), summary.Symbols...)
		}
	}

	slices.SortFunc(symbols, func(a, b model.Symbol) int {
		if a.StartLine != b.StartLine {
			if a.StartLine < b.StartLine {
				return -1
			}
			return 1
		}
		if a.EndLine != b.EndLine {
			if a.EndLine > b.EndLine {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})

	total := len(symbols)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}

	type stackEntry struct {
		index     int
		startLine int
		endLine   int
	}
	stack := make([]stackEntry, 0, 8)
	rows := make([]any, 0, end-offset)
	kindSet := make(map[string]bool)
	for i, sym := range symbols {
		if sym.Kind != "" {
			kindSet[sym.Kind] = true
		}
		for len(stack) > 0 {
			top := stack[len(stack)-1]
			if top.startLine <= sym.StartLine && sym.EndLine <= top.endLine {
				break
			}
			stack = stack[:len(stack)-1]
		}
		parentIdx := -1
		if len(stack) > 0 {
			parentIdx = stack[len(stack)-1].index
		}
		depth := len(stack)
		stack = append(stack, stackEntry{index: i, startLine: sym.StartLine, endLine: sym.EndLine})

		if i < offset || i >= end {
			continue
		}
		row := map[string]any{
			"kind":            sym.Kind,
			"name":            sym.Name,
			"owner":           outlineOwner(sym.Receiver),
			"depth":           depth,
			"parent_index":    parentIdx,
			"start_line":      sym.StartLine,
			"end_line":        sym.EndLine,
			"name_truncated":  false,
			"owner_truncated": false,
		}
		if sym.Signature != "" {
			row["signature"] = sym.Signature
		}
		rows = append(rows, row)
	}

	defKinds := structuralSortedKeys(kindSet)
	if defKinds == nil {
		defKinds = []string{}
	}
	treeHasError := SyntaxDiagnostics(filepath.Base(relPath), data) != ""

	out := map[string]any{
		"format_version": 1,
		"path":           relPath,
		"language":       langName,
		"source_sha256":  shaHex,
		"source_bytes":   len(data),
		"coverage": map[string]any{
			"definition_kinds": defKinds,
			"tree_has_error":   treeHasError,
			"query_truncated":  false,
		},
		"total_symbols": total,
		"offset":        offset,
		"symbols":       rows,
	}
	if end < total {
		out["next_cursor"] = fmt.Sprintf("v1:%d:%s", end, shaHex[:8])
	}
	return out, nil
}

func parseOutlineCursor(cursor, wantSHA8 string) (int, error) {
	parts := strings.Split(cursor, ":")
	if len(parts) != 3 || parts[0] != "v1" {
		return 0, fmt.Errorf("invalid outline cursor")
	}
	offset, err := strconv.Atoi(parts[1])
	if err != nil || offset < 0 {
		return 0, fmt.Errorf("invalid outline cursor")
	}
	if parts[2] != wantSHA8 {
		return 0, fmt.Errorf("outline cursor invalidated by file changes; omit cursor and retry")
	}
	return offset, nil
}

func outlineOwner(receiver string) string {
	fields := strings.Fields(receiver)
	if len(fields) == 0 {
		return ""
	}
	return strings.TrimPrefix(fields[len(fields)-1], "*")
}
