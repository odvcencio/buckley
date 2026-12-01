package jobrunner

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// DBRole identifies the database privilege tier used by a Buckley process.
type DBRole string

const (
	// DBRoleControlPlane is the control-plane database role with migration
	// and administrative table access.
	DBRoleControlPlane DBRole = "buckley_control"

	// DBRoleRunner is the least-privilege database role for ephemeral job runners.
	DBRoleRunner DBRole = "buckley_runner"
)

// Valid reports whether r is one of the canonical Buckley database roles.
func (r DBRole) Valid() bool {
	return r == DBRoleControlPlane || r == DBRoleRunner
}

// ErrDisallowedDBRole indicates a DSN or session attempts to connect an
// ephemeral runner with a privileged or control-plane database role.
var ErrDisallowedDBRole = errors.New("disallowed runner database role")

// RolePolicy governs which database roles an ephemeral runner is permitted to use.
type RolePolicy struct {
	// DeniedRoles lists roles that are unconditionally rejected for runner DSNs.
	DeniedRoles []string
	// AllowedRoles, when non-empty, restricts Postgres runner DSNs to this allowlist.
	AllowedRoles []string
}

// DefaultRolePolicy returns the standard least-privilege dual-role policy:
// superuser and control-plane roles are rejected for ephemeral runners.
func DefaultRolePolicy() RolePolicy {
	return RolePolicy{
		DeniedRoles: []string{
			"postgres",
			"root",
			"admin",
			"superuser",
			"rdsadmin",
			"cloudsqlsuperuser",
			"azuresu",
			string(DBRoleControlPlane),
			"buckley_admin",
			"buckley_owner",
			"buckley_migrations",
			"control_plane",
		},
	}
}

// StrictRunnerRolePolicy returns a policy that additionally requires Postgres
// runners to connect strictly as buckley_runner.
func StrictRunnerRolePolicy() RolePolicy {
	p := DefaultRolePolicy()
	p.AllowedRoles = []string{string(DBRoleRunner)}
	return p
}

// ValidateRunnerDSN parses a Postgres or SQLite DSN using DefaultRolePolicy
// and rejects runner startup if it connects as a superuser or control-plane role.
func ValidateRunnerDSN(dsn string) error {
	return DefaultRolePolicy().ValidateRunnerDSN(dsn)
}

// ValidateRunnerDSN checks dsn against the configured RolePolicy.
func (p RolePolicy) ValidateRunnerDSN(dsn string) error {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" {
		return fmt.Errorf("%w: empty DSN", ErrDisallowedDBRole)
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return fmt.Errorf("%w: DSN contains control characters", ErrDisallowedDBRole)
	}

	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, "postgres://"), strings.HasPrefix(lower, "postgresql://"):
		return p.validatePostgresURL(trimmed)
	case isSQLiteDSN(trimmed, lower):
		return p.validateSQLiteDSN(trimmed, lower)
	case looksLikeConnInfo(trimmed):
		return p.validatePostgresConnInfo(trimmed)
	default:
		return fmt.Errorf("%w: unrecognized DSN format", ErrDisallowedDBRole)
	}
}

func (p RolePolicy) validatePostgresURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: parse postgres DSN: %v", ErrDisallowedDBRole, err)
	}

	var roles []string
	if u.User != nil {
		if user := strings.TrimSpace(u.User.Username()); user != "" {
			roles = append(roles, user)
		}
	}

	query := u.Query()
	for k, vals := range query {
		key := strings.ToLower(strings.TrimSpace(k))
		switch key {
		case "user", "username":
			for _, v := range vals {
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					roles = append(roles, trimmed)
				}
			}
		case "options":
			for _, v := range vals {
				if err := checkPostgresOptionsForRoleOverride(v); err != nil {
					return err
				}
			}
		}
	}

	if len(roles) == 0 {
		return fmt.Errorf("%w: postgres runner DSN must explicitly specify a non-privileged user", ErrDisallowedDBRole)
	}
	for _, role := range roles {
		if err := p.checkRole(role, true); err != nil {
			return err
		}
	}
	return nil
}

func (p RolePolicy) validatePostgresConnInfo(raw string) error {
	kv, err := parseLibpqConnInfo(raw)
	if err != nil {
		return fmt.Errorf("%w: parse postgres conninfo: %v", ErrDisallowedDBRole, err)
	}
	if opts, ok := kv["options"]; ok {
		if err := checkPostgresOptionsForRoleOverride(opts); err != nil {
			return err
		}
	}
	user := strings.TrimSpace(kv["user"])
	if user == "" {
		return fmt.Errorf("%w: postgres runner DSN must explicitly specify user", ErrDisallowedDBRole)
	}
	return p.checkRole(user, true)
}

func (p RolePolicy) validateSQLiteDSN(raw, lower string) error {
	if lower == ":memory:" {
		return nil
	}

	var pathPart string
	var roles []string

	if strings.HasPrefix(lower, "sqlite://") || strings.HasPrefix(lower, "sqlite3://") || strings.HasPrefix(lower, "file:") {
		u, err := url.Parse(raw)
		if err != nil {
			return fmt.Errorf("%w: parse sqlite DSN: %v", ErrDisallowedDBRole, err)
		}
		if u.User != nil {
			if user := strings.TrimSpace(u.User.Username()); user != "" {
				roles = append(roles, user)
			}
		}
		for k, vals := range u.Query() {
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "user", "username", "role", "_role":
				for _, v := range vals {
					if trimmed := strings.TrimSpace(v); trimmed != "" {
						roles = append(roles, trimmed)
					}
				}
			}
		}
		pathPart = u.Path
		if pathPart == "" {
			pathPart = u.Opaque
		}
	} else {
		pathPart = raw
		if idx := strings.IndexByte(raw, '?'); idx >= 0 {
			pathPart = raw[:idx]
			if q, err := url.ParseQuery(raw[idx+1:]); err == nil {
				for k, vals := range q {
					switch strings.ToLower(strings.TrimSpace(k)) {
					case "user", "username", "role", "_role":
						for _, v := range vals {
							if trimmed := strings.TrimSpace(v); trimmed != "" {
								roles = append(roles, trimmed)
							}
						}
					}
				}
			}
		}
	}

	if containsTraversalSegment(pathPart) {
		return fmt.Errorf("%w: sqlite DSN path contains traversal", ErrDisallowedDBRole)
	}
	for _, role := range roles {
		if err := p.checkRole(role, false); err != nil {
			return err
		}
	}
	return nil
}

func (p RolePolicy) checkRole(role string, enforceAllowList bool) error {
	normalized := strings.ToLower(strings.TrimSpace(role))
	if normalized == "" {
		return fmt.Errorf("%w: empty database role", ErrDisallowedDBRole)
	}
	for _, denied := range p.DeniedRoles {
		if normalized == strings.ToLower(strings.TrimSpace(denied)) {
			return fmt.Errorf("%w: role %q is forbidden for ephemeral runners", ErrDisallowedDBRole, role)
		}
	}
	if enforceAllowList && len(p.AllowedRoles) > 0 {
		for _, allowed := range p.AllowedRoles {
			if normalized == strings.ToLower(strings.TrimSpace(allowed)) {
				return nil
			}
		}
		return fmt.Errorf("%w: role %q is not in runner allowlist", ErrDisallowedDBRole, role)
	}
	return nil
}

// checkPostgresOptionsForRoleOverride blocks attempts to escalate privileges via
// libpq startup options such as `-c role=buckley_control` or `--session_authorization=postgres`.
func checkPostgresOptionsForRoleOverride(options string) error {
	lower := strings.ToLower(options)
	if strings.Contains(lower, "role=") ||
		strings.Contains(lower, "role ") ||
		strings.Contains(lower, "session_authorization") ||
		strings.Contains(lower, "set role") {
		return fmt.Errorf("%w: postgres options must not override role or session_authorization", ErrDisallowedDBRole)
	}
	return nil
}

func isSQLiteDSN(raw, lower string) bool {
	if lower == ":memory:" ||
		strings.HasPrefix(lower, "sqlite://") ||
		strings.HasPrefix(lower, "sqlite3://") ||
		strings.HasPrefix(lower, "file:") {
		return true
	}
	pathOnly := lower
	if idx := strings.IndexByte(pathOnly, '?'); idx >= 0 {
		pathOnly = pathOnly[:idx]
	}
	return strings.HasSuffix(pathOnly, ".db") ||
		strings.HasSuffix(pathOnly, ".sqlite") ||
		strings.HasSuffix(pathOnly, ".sqlite3")
}

func looksLikeConnInfo(raw string) bool {
	return strings.Contains(raw, "=") && !strings.Contains(raw, "://")
}

// parseLibpqConnInfo parses PostgreSQL keyword=value connection strings,
// supporting single-quoted values and backslash escapes.
func parseLibpqConnInfo(s string) (map[string]string, error) {
	result := make(map[string]string)
	i := 0
	n := len(s)
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		keyStart := i
		for i < n && s[i] != '=' && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		key := strings.ToLower(s[keyStart:i])
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if key == "" || i >= n || s[i] != '=' {
			return nil, fmt.Errorf("expected '=' after key %q", key)
		}
		i++ // consume '='
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		var val strings.Builder
		if i < n && s[i] == '\'' {
			i++ // opening quote
			closed := false
			for i < n {
				if s[i] == '\\' && i+1 < n {
					val.WriteByte(s[i+1])
					i += 2
					continue
				}
				if s[i] == '\'' {
					closed = true
					i++
					break
				}
				val.WriteByte(s[i])
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated quoted value for %q", key)
			}
		} else {
			for i < n && s[i] != ' ' && s[i] != '\t' {
				if s[i] == '\\' && i+1 < n {
					val.WriteByte(s[i+1])
					i += 2
					continue
				}
				val.WriteByte(s[i])
				i++
			}
		}
		result[key] = val.String()
	}
	if len(result) == 0 {
		return nil, errors.New("no conninfo parameters parsed")
	}
	return result, nil
}
