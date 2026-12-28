// Package kernel compares child contract admission decisions. It does not
// replace the decoder that supplies a child with its execution settings.
package kernel

import (
	"strings"

	"m31labs.dev/buckley/pkg/subagent"
	"m31labs.dev/buckley/pkg/subagent/kernel/kudacontract"
)

// Decoder selects the Go oracle by default. Selection is local to each caller.
type Decoder struct{ UseKuda bool }

// Result reports the normalized state returned by DecodeChildContract.
// A constrained nil list becomes a present empty list.
type Result struct {
	Present             bool
	Invalid             bool
	Version             int
	AllowedToolsPresent bool
	ToolsConstrained    bool
	AllowedToolsCount   int
	SourceScopePresent  bool
}

// Decode compares by outcome, independent of the two decoders' error wording.
func (d Decoder) Decode(value string) Result {
	if !d.UseKuda {
		c, present, err := subagent.DecodeChildContract(value)
		if err != nil || !present {
			return Result{Present: present, Invalid: err != nil}
		}
		return Result{
			Present:             true,
			Version:             int(c.SchemaVersion[len(c.SchemaVersion)-1] - '0'),
			AllowedToolsPresent: c.AllowedTools != nil,
			ToolsConstrained:    c.ToolsConstrained,
			AllowedToolsCount:   len(c.AllowedTools),
			SourceScopePresent:  c.SourceScope != nil,
		}
	}
	// Bound the Go input copy even when the caller supplies excessive padding.
	if len(value) > 87382 {
		value = strings.TrimSpace(value)
		if len(value) > 87382 {
			return Result{Present: true, Invalid: true}
		}
	}
	var buf [65536]byte
	var table [16384]uint32
	code := kudacontract.Decode([]byte(value), buf[:], table[:])
	if code <= 0 {
		return Result{Present: code < 0, Invalid: code < 0}
	}
	return Result{
		Present:             code&1 != 0,
		AllowedToolsPresent: code&2 != 0,
		ToolsConstrained:    code&4 != 0,
		Version:             int(code >> 3 & 7),
		SourceScopePresent:  code&64 != 0,
		AllowedToolsCount:   int(code >> 7),
	}
}
