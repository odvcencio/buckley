package overlay

import "os"

const (
	ModeNone    = "none"
	ModeShared  = "shared"
	ModeOverlay = "overlay"
	ModeCell    = "cell"
	ModeVM      = "vm"
)

type BackendKind string

const (
	BackendBwrapDirs   BackendKind = "bwrap_dirs"
	BackendFuseBwrap   BackendKind = "fuse_bwrap"
	BackendSnapshotDir BackendKind = "snapshot_dir"
	BackendCells       BackendKind = "cells"
)

type FileChange struct {
	RelPath    string
	Base       []byte
	BaseExists bool
	BaseMode   os.FileMode
	After      []byte
	AfterMode  os.FileMode
	Deleted    bool
}

type StructuralDelta struct {
	ChangedFiles      []string `json:"changed_files,omitempty"`
	ModifiedSymbols   []string `json:"modified_symbols,omitempty"`
	ChangedSignatures []string `json:"changed_signatures,omitempty"`
	SignatureChanged  bool     `json:"signature_changed,omitempty"`
	ImpactedFiles     []string `json:"impacted_files,omitempty"`
	SuggestedTests    []string `json:"suggested_tests,omitempty"`
	SuggestedRunRegex string   `json:"suggested_run_regex,omitempty"`
}

type OverlayReceipt struct {
	Backend          string   `json:"backend,omitempty"`
	PromotedFiles    []string `json:"promoted_files,omitempty"`
	MergedFiles      []string `json:"merged_files,omitempty"`
	ConflictFiles    []string `json:"conflict_files,omitempty"`
	SignatureChanged bool     `json:"signature_changed,omitempty"`
	ImpactedFiles    []string `json:"impacted_files,omitempty"`
	SuggestedTests   []string `json:"suggested_tests,omitempty"`
	Patch            string   `json:"patch,omitempty"`
}
