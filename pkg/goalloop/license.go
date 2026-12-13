package goalloop

import "m31labs.dev/buckley/pkg/workspaceevidence"

const (
	LicenseStatusRecognizedOSS = workspaceevidence.LicenseStatusRecognizedOSS
	LicenseStatusMissing       = workspaceevidence.LicenseStatusMissing
	LicenseStatusAmbiguous     = workspaceevidence.LicenseStatusAmbiguous
	LicenseStatusUnsupported   = workspaceevidence.LicenseStatusUnsupported
	LicenseStatusProprietary   = workspaceevidence.LicenseStatusProprietary
	LicenseStatusUnreadable    = workspaceevidence.LicenseStatusUnreadable
	LicenseStatusChanged       = workspaceevidence.LicenseStatusChanged
	LicenseStatusNotRequired   = workspaceevidence.LicenseStatusNotRequired

	LicenseIDMIT      = workspaceevidence.LicenseIDMIT
	LicenseIDApache20 = workspaceevidence.LicenseIDApache20

	maxLicenseFileSize = workspaceevidence.MaxLicenseFileSize
	canonicalMITBody   = workspaceevidence.CanonicalMITBody
)

// WorkspaceLicenseEvidence is retained as a source-compatible alias for the
// dependency-free workspaceevidence contract.
type WorkspaceLicenseEvidence = workspaceevidence.LicenseEvidence

// WorkspaceLicenseInspection is retained as a source-compatible alias for the
// dependency-free workspaceevidence observation.
type WorkspaceLicenseInspection = workspaceevidence.Inspection

// InspectWorkspaceLicense recognizes the bounded root-license catalog. The
// implementation lives in the leaf workspaceevidence package so adapters can
// use it without importing the goal loop.
func InspectWorkspaceLicense(workspaceRoot string) (WorkspaceLicenseInspection, error) {
	return workspaceevidence.InspectWorkspaceLicense(workspaceRoot)
}

// MatchWorkspaceLicense re-inspects the canonical root and compares its exact
// evidence with the intake binding.
func MatchWorkspaceLicense(workspaceRoot string, expected WorkspaceLicenseEvidence) (WorkspaceLicenseInspection, bool, error) {
	return workspaceevidence.MatchWorkspaceLicense(workspaceRoot, expected)
}
