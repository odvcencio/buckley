package gts

// Capability describes a gts tool's purpose and when to use it.
type Capability struct {
	Tool        string
	Description string
	UseCases    []string
}
