package builtin

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ResourceURI is a parsed, validated resource locator.
type ResourceURI struct {
	Scheme string
	Path   string
}

func (u ResourceURI) String() string { return u.Scheme + "://" + u.Path }

var resourcePart = regexp.MustCompile(`^[[:alnum:]_][[:alnum:]_.-]*$`)

// ParseResourceURI accepts only the supported, hierarchical resource schemes.
func ParseResourceURI(raw string) (ResourceURI, error) {
	if len(raw) == 0 || len(raw) > 4096 || strings.ContainsAny(raw, "\\\x00\r\n") {
		return ResourceURI{}, fmt.Errorf("invalid resource URI")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.ForceQuery || parsed.Opaque != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return ResourceURI{}, fmt.Errorf("invalid resource URI")
	}
	scheme := strings.ToLower(parsed.Scheme)
	allowed := map[string]bool{"agent": true, "artifact": true, "skill": true, "conflict": true, "pr": true, "hypha": true}
	if !allowed[scheme] || parsed.Host == "" {
		return ResourceURI{}, fmt.Errorf("unsupported resource URI")
	}
	p := parsed.Host + parsed.EscapedPath()
	decoded, err := url.PathUnescape(p)
	if err != nil {
		return ResourceURI{}, fmt.Errorf("invalid resource URI path")
	}
	for _, part := range strings.Split(decoded, "/") {
		if !resourcePart.MatchString(part) {
			return ResourceURI{}, fmt.Errorf("resource path traversal is not allowed")
		}
	}
	parts := strings.Split(decoded, "/")
	switch scheme {
	case "agent":
		if len(parts) < 2 {
			return ResourceURI{}, fmt.Errorf("agent URI must be agent://id/path")
		}
	case "artifact":
		if len(parts) != 2 {
			return ResourceURI{}, fmt.Errorf("artifact URI must be artifact://run/id")
		}
	case "skill":
		if strings.Contains(decoded, "/") {
			return ResourceURI{}, fmt.Errorf("skill URI must name one skill")
		}
	case "conflict":
		if n, e := strconv.Atoi(parts[0]); e != nil || n < 1 || len(parts) != 2 || parts[1] != "ours" && parts[1] != "theirs" && parts[1] != "base" {
			return ResourceURI{}, fmt.Errorf("conflict URI must be conflict://N/ours, theirs, or base")
		}
	case "pr":
		if n, e := strconv.Atoi(parts[len(parts)-1]); e != nil || n < 1 || len(parts) != 3 {
			return ResourceURI{}, fmt.Errorf("PR URI must be pr://owner/repo/number")
		}
	case "hypha":
		if len(parts) != 4 || parts[2] != "object" {
			return ResourceURI{}, fmt.Errorf("invalid Hypha URI")
		}
	}
	return ResourceURI{Scheme: scheme, Path: decoded}, nil
}
