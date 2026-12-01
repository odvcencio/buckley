// Package postgres provides the PostgreSQL schema DDL, least-privilege dual-role
// SQL definitions, and stdlib database/sql durable state store for ADR-0014.
package postgres

import (
	_ "embed"
	"strings"
)

//go:embed roles.sql
var rolesDDL string

//go:embed migrations.sql
var migrationsDDL string

// RolesDDL returns the embedded PostgreSQL least-privilege role DDL.
func RolesDDL() string {
	return rolesDDL
}

// MigrationsDDL returns the embedded PostgreSQL ADR-0014 schema migrations DDL.
func MigrationsDDL() string {
	return migrationsDDL
}

// MigrationStatements splits the embedded migrations DDL into executable
// PostgreSQL statements while preserving dollar-quoted blocks and string literals.
func MigrationStatements() []string {
	return SplitSQLStatements(migrationsDDL)
}

// RoleStatements splits the embedded roles DDL into executable statements.
func RoleStatements() []string {
	return SplitSQLStatements(rolesDDL)
}

// SplitSQLStatements splits PostgreSQL SQL text into individual statements,
// respecting single-quoted strings, line/block comments, and $tag$...$tag$
// dollar-quoted blocks.
func SplitSQLStatements(ddl string) []string {
	var stmts []string
	var cur strings.Builder

	n := len(ddl)
	inSingleQuote := false
	inLineComment := false
	blockCommentDepth := 0
	dollarTag := ""

	for i := 0; i < n; {
		ch := ddl[i]

		if inLineComment {
			cur.WriteByte(ch)
			i++
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}

		if blockCommentDepth > 0 {
			if ch == '/' && i+1 < n && ddl[i+1] == '*' {
				blockCommentDepth++
				cur.WriteString("/*")
				i += 2
				continue
			}
			if ch == '*' && i+1 < n && ddl[i+1] == '/' {
				blockCommentDepth--
				cur.WriteString("*/")
				i += 2
				continue
			}
			cur.WriteByte(ch)
			i++
			continue
		}

		if dollarTag != "" {
			if strings.HasPrefix(ddl[i:], dollarTag) {
				cur.WriteString(dollarTag)
				i += len(dollarTag)
				dollarTag = ""
				continue
			}
			cur.WriteByte(ch)
			i++
			continue
		}

		if inSingleQuote {
			cur.WriteByte(ch)
			i++
			if ch == '\'' {
				if i < n && ddl[i] == '\'' {
					cur.WriteByte(ddl[i])
					i++
				} else {
					inSingleQuote = false
				}
			}
			continue
		}

		if ch == '-' && i+1 < n && ddl[i+1] == '-' {
			inLineComment = true
			cur.WriteString("--")
			i += 2
			continue
		}
		if ch == '/' && i+1 < n && ddl[i+1] == '*' {
			blockCommentDepth = 1
			cur.WriteString("/*")
			i += 2
			continue
		}
		if ch == '\'' {
			inSingleQuote = true
			cur.WriteByte(ch)
			i++
			continue
		}
		if ch == '$' {
			if tag, ok := parseDollarTag(ddl[i:]); ok {
				dollarTag = tag
				cur.WriteString(tag)
				i += len(tag)
				continue
			}
		}
		if ch == ';' {
			if stmt := trimSQLStatement(cur.String()); stmt != "" {
				stmts = append(stmts, stmt)
			}
			cur.Reset()
			i++
			continue
		}

		cur.WriteByte(ch)
		i++
	}

	if stmt := trimSQLStatement(cur.String()); stmt != "" {
		stmts = append(stmts, stmt)
	}
	return stmts
}

func parseDollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			return s[:i+1], true
		}
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 1 && !isLetter {
			return "", false
		}
		if !isLetter && !isDigit {
			return "", false
		}
	}
	return "", false
}

// trimSQLStatement removes leading/trailing whitespace and leading line comments,
// returning empty string for comment-only chunks.
func trimSQLStatement(raw string) string {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	start := 0
	for start < len(lines) {
		l := strings.TrimSpace(lines[start])
		if l == "" || strings.HasPrefix(l, "--") {
			start++
			continue
		}
		break
	}
	if start >= len(lines) {
		return ""
	}
	return strings.TrimSpace(strings.Join(lines[start:], "\n"))
}
