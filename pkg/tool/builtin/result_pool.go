package builtin

// Reset clears the Result for reuse.
// It resets all fields while preserving the underlying map capacity
// to reduce future allocations.
func (r *Result) Reset() {
	if r == nil {
		return
	}

	r.Success = false
	r.Error = ""
	r.ShouldAbridge = false
	r.NeedsApproval = false
	r.ApprovalFunc = nil

	// Clear and reuse maps to preserve capacity
	if r.Data != nil {
		for k := range r.Data {
			delete(r.Data, k)
		}
	}
	if r.DisplayData != nil {
		for k := range r.DisplayData {
			delete(r.DisplayData, k)
		}
	}
	r.DiffPreview = nil
}
