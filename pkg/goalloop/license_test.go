package goalloop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectWorkspaceLicense_MITBindsAndDetectsChange(t *testing.T) {
	root := t.TempDir()
	writeMITLicense(t, root, "2026 Example Contributors")
	inspection, err := InspectWorkspaceLicense(root)
	if err != nil {
		t.Fatalf("InspectWorkspaceLicense: %v", err)
	}
	if inspection.Status != LicenseStatusRecognizedOSS || inspection.Evidence.ID != LicenseIDMIT {
		t.Fatalf("inspection = %+v", inspection)
	}
	if err := inspection.Evidence.Validate(); err != nil {
		t.Fatalf("Validate evidence: %v", err)
	}

	matched, ok, err := MatchWorkspaceLicense(root, inspection.Evidence)
	if err != nil || !ok || matched.Status != LicenseStatusRecognizedOSS {
		t.Fatalf("initial match = %+v, %v, %v", matched, ok, err)
	}
	writeMITLicense(t, root, "2027 Replacement Contributors")
	changed, ok, err := MatchWorkspaceLicense(root, inspection.Evidence)
	if err != nil || ok || changed.Status != LicenseStatusChanged {
		t.Fatalf("changed match = %+v, %v, %v", changed, ok, err)
	}
}

func TestInspectWorkspaceLicense_FailClosedStates(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(*testing.T, string)
		status string
	}{
		{name: "missing", status: LicenseStatusMissing},
		{name: "unsupported", status: LicenseStatusUnsupported, setup: func(t *testing.T, root string) {
			writeLicense(t, root, "LICENSE", "GNU GENERAL PUBLIC LICENSE\n")
		}},
		{name: "proprietary", status: LicenseStatusProprietary, setup: func(t *testing.T, root string) {
			writeLicense(t, root, "LICENSE", "Proprietary and confidential. All rights reserved.\n")
		}},
		{name: "ambiguous", status: LicenseStatusAmbiguous, setup: func(t *testing.T, root string) {
			writeMITLicense(t, root, "2026 Example")
			writeLicense(t, root, "COPYING", "unknown license\n")
		}},
		{name: "license symlink", status: LicenseStatusUnreadable, setup: func(t *testing.T, root string) {
			writeLicense(t, root, "real-license", "MIT License\n")
			if err := os.Symlink("real-license", filepath.Join(root, "LICENSE")); err != nil {
				t.Fatalf("Symlink: %v", err)
			}
		}},
		{name: "oversized", status: LicenseStatusUnreadable, setup: func(t *testing.T, root string) {
			writeLicense(t, root, "LICENSE", strings.Repeat("x", maxLicenseFileSize+1))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			if tt.setup != nil {
				tt.setup(t, root)
			}
			inspection, err := InspectWorkspaceLicense(root)
			if err != nil {
				t.Fatalf("InspectWorkspaceLicense: %v", err)
			}
			if inspection.Status != tt.status || !inspection.Evidence.IsZero() {
				t.Fatalf("inspection = %+v, want status %q and no evidence", inspection, tt.status)
			}
		})
	}
}

func TestInspectWorkspaceLicense_CanonicalRootAlias(t *testing.T) {
	root := t.TempDir()
	writeMITLicense(t, root, "2026 Example")
	alias := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	fromRoot, err := InspectWorkspaceLicense(root)
	if err != nil {
		t.Fatalf("root inspection: %v", err)
	}
	fromAlias, err := InspectWorkspaceLicense(alias)
	if err != nil {
		t.Fatalf("alias inspection: %v", err)
	}
	if fromAlias != fromRoot {
		t.Fatalf("alias inspection = %+v, root = %+v", fromAlias, fromRoot)
	}
}

func writeMITLicense(t *testing.T, root, holder string) {
	t.Helper()
	writeLicense(t, root, "LICENSE", "MIT License\n\nCopyright (c) "+holder+"\n\n"+canonicalMITBody)
}

func writeLicense(t *testing.T, root, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}
