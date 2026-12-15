package eusocia

import (
	"embed"
	"fmt"
	"path"
	"sort"
	"strings"
)

//go:embed templates/*.eus
var embeddedTemplatesFS embed.FS

// TemplateInfo describes a reusable built-in Eusocia swarm template.
type TemplateInfo struct {
	Name        string
	Description string
	Source      []byte
}

var templateDescriptions = map[string]string{
	"provider-adapter": "Implement a provider adapter with tournament selection, adversarial test/impl verification, and fw.exec gate",
	"package-sweep":    "Structural Canopy package fan-out via for_each canopy.plan with context folding and fault escalation",
	"adversarial-fix":  "Blind Red/Blue adversarial bugfix pairing with turn-window context folding and scope escalation",
	"plan-wave":        "Multi-worker recon pass into scratch followed by a *.eus-scoped planner worker and static check gate",
}

// ListTemplates returns metadata and source for all built-in .eus templates,
// sorted by template name.
func ListTemplates() []TemplateInfo {
	entries, err := embeddedTemplatesFS.ReadDir("templates")
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".eus") {
			continue
		}
		names = append(names, strings.TrimSuffix(entry.Name(), ".eus"))
	}
	sort.Strings(names)
	out := make([]TemplateInfo, 0, len(names))
	for _, name := range names {
		src, rerr := embeddedTemplatesFS.ReadFile(path.Join("templates", name+".eus"))
		if rerr != nil {
			continue
		}
		out = append(out, TemplateInfo{
			Name:        name,
			Description: templateDescriptions[name],
			Source:      src,
		})
	}
	return out
}

// ResolveTemplate resolves an "@<name>" (or "@<name>.eus") template reference
// to its virtual filename and embedded .eus source.
func ResolveTemplate(ref string) (string, []byte, bool, error) {
	trimmed := strings.TrimSpace(ref)
	if !strings.HasPrefix(trimmed, "@") {
		return "", nil, false, nil
	}
	name := strings.TrimSpace(strings.TrimPrefix(trimmed, "@"))
	name = strings.TrimSuffix(name, ".eus")
	if name == "" || strings.ContainsAny(name, `/\`) {
		return "", nil, true, fmt.Errorf("invalid template reference %q", ref)
	}
	src, err := embeddedTemplatesFS.ReadFile(path.Join("templates", name+".eus"))
	if err != nil {
		available := make([]string, 0, len(templateDescriptions))
		for _, info := range ListTemplates() {
			available = append(available, "@"+info.Name)
		}
		return "", nil, true, fmt.Errorf("unknown eusocia template %q (available: %s)", ref, strings.Join(available, ", "))
	}
	return "@" + name + ".eus", src, true, nil
}
