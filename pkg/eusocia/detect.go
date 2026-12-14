package eusocia

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

// InputFormat identifies whether a swarm manifest is JSON or Eusocia (.eus).
type InputFormat string

const (
	FormatJSON InputFormat = "json"
	FormatEUS  InputFormat = "eus"
)

var eusLeadingKeywords = map[string]bool{
	"swarm":     true,
	"pipeline":  true,
	"use":       true,
	"target":    true,
	"param":     true,
	"let":       true,
	"defaults":  true,
	"lifecycle": true,
	"telemetry": true,
}

// DetectFormat determines whether input is JSON or Eusocia (.eus).
// Precedence: explicitFormat > filename extension > content sniff (after BOM and whitespace).
func DetectFormat(filename, explicitFormat string, data []byte) (InputFormat, error) {
	if exp := strings.ToLower(strings.TrimSpace(explicitFormat)); exp != "" && exp != "auto" {
		switch exp {
		case string(FormatJSON):
			return FormatJSON, nil
		case string(FormatEUS):
			return FormatEUS, nil
		default:
			return "", fmt.Errorf("invalid input format %q: expected json, eus, or auto", explicitFormat)
		}
	}

	if ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename))); ext != "" {
		switch ext {
		case ".eus":
			return FormatEUS, nil
		case ".json":
			return FormatJSON, nil
		}
	}

	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimLeftFunc(trimmed, unicode.IsSpace)
	if len(trimmed) == 0 {
		return "", fmt.Errorf("detect format: empty input")
	}

	// JSON objects never fall back to Eusocia, even if the JSON body is invalid.
	if trimmed[0] == '{' {
		return FormatJSON, nil
	}
	if trimmed[0] == '#' || bytes.HasPrefix(trimmed, []byte("//")) {
		return FormatEUS, nil
	}

	wordEnd := 0
	for wordEnd < len(trimmed) && (unicode.IsLetter(rune(trimmed[wordEnd])) || unicode.IsDigit(rune(trimmed[wordEnd])) || trimmed[wordEnd] == '_') {
		wordEnd++
	}
	if wordEnd > 0 {
		word := string(trimmed[:wordEnd])
		if eusLeadingKeywords[word] {
			if wordEnd == len(trimmed) {
				return FormatEUS, nil
			}
			next := rune(trimmed[wordEnd])
			if unicode.IsSpace(next) || next == '"' || next == '{' || next == '(' {
				return FormatEUS, nil
			}
		}
	}

	return "", fmt.Errorf("detect format: unable to determine whether input is json or eus")
}
