package graft

import (
	"sort"
	"strings"

	"github.com/odvcencio/graft/pkg/entity"
)

// changedDeclarations returns the sorted decl identity keys whose bytes
// changed between before and after, provided every changed byte lies
// inside a matched declaration span. It returns nil (file fallback) for
// any condition it cannot safely attribute: oversized input, extraction
// failure, syntax errors, unsupported or duplicate declarations, a
// changed declaration sequence, invalid spans, changed bytes in gaps,
// or no changes at all.
func changedDeclarations(rel, before, after string) []string {
	if len(before) > maxTargetBytes || len(after) > maxTargetBytes {
		return nil
	}
	bl, err := entity.Extract(rel, []byte(before))
	if err != nil {
		return nil
	}
	al, err := entity.Extract(rel, []byte(after))
	if err != nil {
		return nil
	}
	if bl == nil || al == nil || bl.HasSyntaxErrors || al.HasSyntaxErrors {
		return nil
	}
	if len(bl.Entities) != len(al.Entities) || len(bl.Entities) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(bl.Entities))
	bSpans := make([][2]int, 0, len(bl.Entities))
	aSpans := make([][2]int, 0, len(al.Entities))
	keys := make([]string, 0, len(bl.Entities))
	for i := range bl.Entities {
		bk := bl.Entities[i].IdentityKey()
		ak := al.Entities[i].IdentityKey()
		if bk != ak {
			return nil
		}
		if !strings.HasPrefix(bk, "decl:") {
			continue // non-decl text is validated as a gap below
		}
		if seen[bk] {
			return nil
		}
		seen[bk] = true
		bs, be := int(bl.Entities[i].StartByte), int(bl.Entities[i].EndByte)
		as, ae := int(al.Entities[i].StartByte), int(al.Entities[i].EndByte)
		if bs < 0 || be < bs || be > len(before) || as < 0 || ae < as || ae > len(after) {
			return nil
		}
		bSpans = append(bSpans, [2]int{bs, be})
		aSpans = append(aSpans, [2]int{as, ae})
		keys = append(keys, bk)
	}
	bg, err := gaps(before, bSpans)
	if err != nil {
		return nil
	}
	ag, err := gaps(after, aSpans)
	if err != nil {
		return nil
	}
	if len(bg) != len(ag) {
		return nil
	}
	for i := range bg {
		if bg[i] != ag[i] {
			return nil
		}
	}
	var changed []string
	for i, k := range keys {
		bs, be := bSpans[i][0], bSpans[i][1]
		as, ae := aSpans[i][0], aSpans[i][1]
		if before[bs:be] != after[as:ae] {
			changed = append(changed, k)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	sort.Strings(changed)
	return changed
}
