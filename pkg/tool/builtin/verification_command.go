package builtin

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// IsVerificationCall uses the shell's own interactive-value parser so a
// terminal launch cannot count as a completed foreground check.
func IsVerificationCall(params map[string]any) bool {
	command, _ := params["command"].(string)
	return !parseBoolParam(params["interactive"], false) && IsVerificationCommand(command)
}

var verificationShellCommandPrefixes = []string{
	"go build", "go vet", "go test", "golangci-lint run", "staticcheck",
	"npm test", "npm run test", "npm run build", "npm run lint", "npm run check", "npm run typecheck",
	"pnpm test", "pnpm run test", "pnpm run build", "pnpm run lint", "pnpm run check", "pnpm run typecheck",
	"yarn test", "yarn build", "yarn lint", "yarn typecheck",
	"bun test", "vitest run", "npx --no-install vitest run",
	"deno test", "deno check",
	"node --test", "tsc", "npx --no-install tsc",
	"cargo build", "cargo test", "cargo check", "cargo clippy",
	"pytest", "python -m pytest", "python3 -m pytest",
	"uv run pytest", "ruff check", "mypy",
	"make test", "make check", "make build", "make vet", "make lint",
	"just test", "just check", "zig build", "zig test",
}

var verificationNoOpCommands = map[string]bool{"true": true, "false": true, "echo": true, "printf": true, ":": true}

// verificationCommandExecFlags are flags that make a build/test tool run an
// arbitrary program or write outside the workspace, so a "verification"
// command carrying one is no longer read-only.
var verificationCommandExecFlags = []string{
	"-exec", "-toolexec", "-vettool", "-overlay", "-modfile", "-o",
	"--config", "--target-dir", "--manifest-path",
	// Flags that load build rules or code from another file or directory:
	// make -f/-C/-I, npm --prefix, pytest -c/--rootdir.
	"-f", "--file", "--makefile", "-c", "--directory", "-i", "--include-dir",
	"--prefix", "--rootdir",
	"--help", "-h", "--version", "--dry-run", "--ignore-scripts",
	"--if-present", "--collect-only", "--no-run", "--list", "--print",
	"--just-print", "--recon", "--question", "--touch",
	"--eval", "--environment-overrides",
}

// VerificationCommandHelp states what a verification command may look like.
// The run_verification description and every rejection message use it, so a
// model learns the contract from the tool instead of by trial and error.
func VerificationCommandHelp() string {
	return "Accepted commands start with " + strings.Join(verificationShellCommandPrefixes, ", ") +
		". GOWORK=off, CGO_ENABLED=0 or 1, LOCAL_HEAVY_CLASS=<name> (with local-heavy), env, nice -n N (0 to 19), and local-heavy may come first, and go commands may start with go -C <dir>. " +
		"GOOS=js or GOOS=wasip1 may be used only for go commands and must be paired with GOARCH=wasm, in either order. " +
		"Give one command in plain words: no double quotes, $, ;, &, |, <, >, backslash, absolute paths, or .. paths. " +
		"Single-quoted test patterns such as 'A|B' are allowed after the accepted command, for example go test ./pkg -run 'TestA|TestB'."
}

// isWorkspaceRelativeArg reports whether arg names only paths inside the
// workspace: no absolute or home-relative path and no parent traversal.
// Syntactically relative args are additionally checked against the cwd
// workspace fence after resolving symlinks in existing ancestors, so a
// symlink inside the workspace cannot smuggle a path outside it.
func isWorkspaceRelativeArg(arg string) bool {
	if strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, "~") {
		return false
	}
	// Compare whole segments: "./..." is Go's package wildcard, not traversal.
	for _, segment := range strings.Split(arg, "/") {
		if segment == ".." {
			return false
		}
	}
	return resolvesWithinWorkspace(arg)
}

// resolvesWithinWorkspace reports whether arg, resolved relative to the
// current working directory, stays inside that directory once symlinks in
// the existing ancestors of arg are evaluated. Missing trailing components
// are appended lexically to the resolved existing ancestor, mirroring
// resolveMissingTarget. If the working directory cannot be determined, the
// syntactic check already done by the caller is preserved.
func resolvesWithinWorkspace(arg string) bool {
	wd, err := os.Getwd()
	if err != nil || wd == "" {
		return true
	}
	resolvedWD, err := filepath.EvalSymlinks(wd)
	if err != nil {
		resolvedWD = filepath.Clean(wd)
	}
	candidate := filepath.Join(wd, filepath.FromSlash(arg))
	suffix := []string{}
	for {
		if _, err := os.Lstat(candidate); err == nil {
			resolved, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				return false
			}
			parts := append([]string{resolved}, suffix...)
			return isWithinDir(resolvedWD, filepath.Join(parts...))
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return true
		}
		suffix = append([]string{filepath.Base(candidate)}, suffix...)
		candidate = parent
	}
}

// hasPrivilegedFlag reports whether fields contain a --privileged flag in
// any form: bare (--privileged), with an equals value (--privileged=true),
// single-dash spellings, or different casing.
func hasPrivilegedFlag(fields []string) bool {
	for _, field := range fields {
		lower := strings.ToLower(field)
		if lower == "--privileged" || lower == "-privileged" ||
			strings.HasPrefix(lower, "--privileged=") || strings.HasPrefix(lower, "-privileged=") {
			return true
		}
	}
	return false
}

// isVerificationCommandByte reports whether b may appear in a verification
// command. It is an allowlist: bash -lc treats newline, carriage return,
// backslash, quotes, and every control operator as syntax, so anything
// outside plain words, spaces, and path/flag punctuation is rejected.
func isVerificationCommandByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	return strings.IndexByte(" -_./=:,@+%*", b) >= 0
}

// isVerificationQuotedPatternByte reports whether b may appear inside a
// single-quoted test pattern. It extends the plain-word allowlist with the
// punctuation test names use, but still excludes backslash, backtick, double
// quote, and every shell control operator.
func isVerificationQuotedPatternByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	return strings.IndexByte(" -_./=:,@+%*|()[]?^$", b) >= 0
}

// tokenizeVerificationCommand splits command on ASCII spaces outside
// single quotes, recording the unquoted token bytes and whether each token
// contained a quoted section. Bytes outside quotes must satisfy
// isVerificationCommandByte and bytes inside quotes must satisfy
// isVerificationQuotedPatternByte; the first offender is reported in
// errReason. A shell substitution inside quotes is reported just like any
// other shell syntax, even though its individual bytes are otherwise allowed.
func tokenizeVerificationCommand(command string) (fields []string, hasQuote []bool, errReason string) {
	trimmed := strings.Trim(command, " ")
	var current strings.Builder
	currentHasQuote := false
	currentStarted := false
	finish := func() {
		if !currentStarted {
			return
		}
		fields = append(fields, current.String())
		hasQuote = append(hasQuote, currentHasQuote)
		current.Reset()
		currentHasQuote = false
		currentStarted = false
	}
	inQuote := false
	for i := 0; i < len(trimmed); i++ {
		b := trimmed[i]
		if inQuote {
			if b == '\'' {
				inQuote = false
				continue
			}
			if b == '$' && i+1 < len(trimmed) && trimmed[i+1] == '(' {
				finish()
				return fields, hasQuote, `it contains the character "$", which is shell syntax; use plain words or single-quoted test patterns`
			}
			if !isVerificationQuotedPatternByte(b) {
				finish()
				return fields, hasQuote, fmt.Sprintf("it contains the character %q, which is shell syntax; use plain words or single-quoted test patterns", string(b))
			}
			current.WriteByte(b)
			currentStarted = true
			continue
		}
		if b == '\'' {
			inQuote = true
			currentHasQuote = true
			currentStarted = true
			continue
		}
		if b == ' ' {
			finish()
			continue
		}
		if !isVerificationCommandByte(b) {
			finish()
			return fields, hasQuote, fmt.Sprintf("it contains the character %q, which is shell syntax; use plain words or single-quoted test patterns", string(b))
		}
		current.WriteByte(b)
		currentStarted = true
	}
	if inQuote {
		finish()
		return fields, hasQuote, "it has an unclosed single quote; close the quote or use plain words"
	}
	finish()
	return fields, hasQuote, ""
}

// isLocalHeavyClassAssignment reports whether field is a LOCAL_HEAVY_CLASS
// assignment carrying a short plain class name.
func isLocalHeavyClassAssignment(field string) bool {
	if !strings.HasPrefix(field, "LOCAL_HEAVY_CLASS=") {
		return false
	}
	value := strings.TrimPrefix(field, "LOCAL_HEAVY_CLASS=")
	if len(value) == 0 || len(value) > 32 {
		return false
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9', b == '_', b == '-':
		default:
			return false
		}
	}
	return true
}

// isVerificationEnvAssignment reports whether field is one of the few
// environment assignments a verification command may start with.
func isVerificationEnvAssignment(field string) bool {
	return field == "GOWORK=off" || field == "CGO_ENABLED=0" || field == "CGO_ENABLED=1" ||
		field == "GOOS=js" || field == "GOOS=wasip1" || field == "GOARCH=wasm" ||
		isLocalHeavyClassAssignment(field)
}

// verificationTargetAssignments counts GOOS/GOARCH assignments in the prefix
// already stripped by stripVerificationWrappers.
func verificationTargetAssignments(prefix []string) (goos, goarch int) {
	for _, field := range prefix {
		switch {
		case strings.HasPrefix(field, "GOOS="):
			goos++
		case strings.HasPrefix(field, "GOARCH="):
			goarch++
		}
	}
	return goos, goarch
}

// isNiceLevel reports whether field is a nice level that only lowers priority.
func isNiceLevel(field string) bool {
	level, err := strconv.Atoi(field)
	return err == nil && level >= 0 && level <= 19 && field == strconv.Itoa(level)
}

// stripVerificationWrappers drops the leading words that only shape the
// environment or the scheduling priority of the check that follows them:
// allowed env assignments, an env word that carries them, and nice -n N. It
// follows shell grammar: a bare assignment is valid first, or right after env,
// but not after nice, where the shell would run it as a program name.
func stripVerificationWrappers(fields []string) []string {
	bareAssignment := true
	for len(fields) > 0 {
		switch {
		case bareAssignment && isVerificationEnvAssignment(fields[0]):
			fields = fields[1:]
		case fields[0] == "env" && len(fields) > 1 && isVerificationEnvAssignment(fields[1]):
			fields = fields[1:]
			bareAssignment = true
		case fields[0] == "nice" && len(fields) > 2 && fields[1] == "-n" && isNiceLevel(fields[2]):
			fields = fields[3:]
			bareAssignment = false
		case fields[0] == "local-heavy" && len(fields) > 1 && !strings.HasPrefix(fields[1], "-"):
			fields = fields[1:]
			bareAssignment = false
		default:
			return fields
		}
	}
	return fields
}

// hasLocalHeavyWrapper reports whether the stripped leading wrapper words
// include local-heavy.
func hasLocalHeavyWrapper(wrapperSlice []string) bool {
	for _, field := range wrapperSlice {
		if field == "local-heavy" {
			return true
		}
	}
	return false
}

// IsVerificationCommand reports whether command is a known
// build/vet/test/lint prefix with nothing chained after it. The command may
// hold only allowlisted bytes (see isVerificationCommandByte), so no shell
// separator, escape, quote, or substitution can smuggle a second command
// past the prefix, and it may not carry a flag that executes another
// program (see verificationCommandExecFlags).
func IsVerificationCommand(command string) bool {
	return VerificationCommandRejection(command) == ""
}

// VerificationCommandRejection returns "" when command is an accepted
// verification command (see IsVerificationCommand). Otherwise it returns one
// plain sentence that names the first rule the command breaks, so a caller can
// tell the model what to change instead of only that the call failed.
func VerificationCommandRejection(command string) string {
	fields, hasQuote, errReason := tokenizeVerificationCommand(command)
	preliminary := fields
	if errReason != "" || len(preliminary) == 0 {
		preliminary = strings.Fields(strings.TrimSpace(command))
	}
	stripped := stripVerificationWrappers(preliminary)
	if len(stripped) == 0 {
		return "the command is empty"
	}
	wrapperSlice := preliminary[:len(preliminary)-len(stripped)]
	for _, field := range wrapperSlice {
		if isLocalHeavyClassAssignment(field) && !hasLocalHeavyWrapper(wrapperSlice) {
			return "LOCAL_HEAVY_CLASS may be used only with local-heavy"
		}
	}
	if verificationNoOpCommands[stripped[0]] {
		return fmt.Sprintf("%s proves nothing, so it is not a check", stripped[0])
	}
	effectiveStripped := stripped
	extraPrefixWords := 0
	switch {
	case len(stripped) >= 3 && stripped[0] == "go" && stripped[1] == "-C":
		dir := stripped[2]
		if dir == "" || strings.HasPrefix(dir, "-") {
			return "go -C requires a workspace-relative directory"
		}
		if !isWorkspaceRelativeArg(dir) {
			return fmt.Sprintf("the path %s is absolute or leaves the workspace; use a path inside it", dir)
		}
		effectiveStripped = append([]string{"go"}, stripped[3:]...)
		extraPrefixWords = 2
	case len(stripped) >= 2 && stripped[0] == "go" && strings.HasPrefix(stripped[1], "-C="):
		dir := strings.TrimPrefix(stripped[1], "-C=")
		if dir == "" || strings.HasPrefix(dir, "-") {
			return "go -C requires a workspace-relative directory"
		}
		if !isWorkspaceRelativeArg(dir) {
			return fmt.Sprintf("the path %s is absolute or leaves the workspace; use a path inside it", dir)
		}
		effectiveStripped = append([]string{"go"}, stripped[2:]...)
		extraPrefixWords = 1
	}
	trimmed := strings.Join(effectiveStripped, " ")
	knownPrefix := false
	prefixWords := 0
	for _, prefix := range verificationShellCommandPrefixes {
		if trimmed == prefix || strings.HasPrefix(trimmed, prefix+" ") {
			knownPrefix = true
			prefixWords = len(strings.Fields(prefix))
			break
		}
	}
	if !knownPrefix {
		return unacceptedVerificationCommand(effectiveStripped)
	}
	if errReason != "" {
		return errReason
	}
	wrapperWords := len(fields) - len(stripped)
	if wrapperWords < 0 {
		wrapperWords = 0
	}
	quotedLimit := wrapperWords + extraPrefixWords + prefixWords
	if quotedLimit > len(hasQuote) {
		quotedLimit = len(hasQuote)
	}
	for i := 0; i < quotedLimit; i++ {
		if hasQuote[i] {
			return "single quotes are allowed only in arguments after the accepted command prefix"
		}
	}
	if goos, goarch := verificationTargetAssignments(fields[:wrapperWords]); goos > 0 || goarch > 0 {
		if goos != 1 || goarch != 1 {
			return "GOOS=js or GOOS=wasip1 must be paired with exactly one GOARCH=wasm, and neither may be repeated"
		}
		if len(effectiveStripped) == 0 || effectiveStripped[0] != "go" {
			return "GOOS and GOARCH may be used only for go commands"
		}
	}
	for _, field := range effectiveStripped {
		name, value, hasValue := strings.Cut(strings.ToLower(field), "=")
		for _, flag := range verificationCommandExecFlags {
			if name == flag || name == "-"+flag {
				return fmt.Sprintf("the flag %s can run another program, read outside the workspace, or run no check", field)
			}
		}
		if !strings.HasPrefix(field, "-") {
			if !isWorkspaceRelativeArg(field) {
				return fmt.Sprintf("the path %s is absolute or leaves the workspace; use a path inside it", field)
			}
			continue
		}
		// A flag may carry a path only as a relative "=value": an attached
		// short-flag value such as make's -f/tmp/x would dodge the name check.
		if strings.Contains(name, "/") || (hasValue && !isWorkspaceRelativeArg(value)) {
			return fmt.Sprintf("the flag %s carries a path outside the workspace", field)
		}
	}
	if stripped[0] == "tsc" || (stripped[0] == "npx" && len(stripped) >= 3 && stripped[2] == "tsc") {
		hasNoEmit := false
		for _, field := range stripped {
			if field == "--noEmit" {
				hasNoEmit = true
				break
			}
		}
		if !hasNoEmit {
			return "tsc must include --noEmit so verification does not write build output; use tsc --noEmit"
		}
		for _, field := range stripped {
			name, _, _ := strings.Cut(strings.ToLower(field), "=")
			switch name {
			case "-b", "--build", "-w", "--watch", "--outdir", "--outfile", "--declarationdir", "--tsbuildinfofile", "--generatecpuprofile", "--generatetrace", "--init", "--showconfig":
				return fmt.Sprintf("the tsc flag %s can write build output or run no type check; use tsc --noEmit", field)
			}
		}
	}
	if stripped[0] == "node" {
		for _, field := range stripped {
			name, _, _ := strings.Cut(strings.ToLower(field), "=")
			switch name {
			case "-e", "--eval", "-p", "--print", "-r", "--require", "--import", "--loader", "--experimental-loader", "--env-file", "--env-file-if-exists", "--test-reporter-destination", "--watch", "--watch-path":
				return fmt.Sprintf("the node flag %s can run another program or read outside the workspace; node verification is node --test", field)
			}
			if strings.HasPrefix(name, "--inspect") || strings.HasPrefix(name, "--cpu-prof") || strings.HasPrefix(name, "--heap-prof") || strings.HasPrefix(name, "--diagnostic-dir") {
				return fmt.Sprintf("the node flag %s can run another program or read outside the workspace; node verification is node --test", field)
			}
		}
	}
	for _, field := range stripped[1:] {
		if field == "-V" || field == "--co" {
			return fmt.Sprintf("%s only prints information and runs no check", field)
		}
		if (stripped[0] == "go" || stripped[0] == "make") && field == "-n" {
			return "-n is a dry run and runs no check"
		}
		if stripped[0] == "npm" && field == "-v" {
			return "-v only prints the npm version and runs no check"
		}
	}
	if stripped[0] == "make" {
		if len(stripped) < 2 {
			return "make needs a target: test, check, build, vet, or lint"
		}
		for _, field := range stripped[2:] {
			if strings.Contains(field, "=") {
				return fmt.Sprintf("the make variable %s can replace the recipe shell; run the target without variables", field)
			}
			if strings.HasPrefix(field, "-") && !strings.HasPrefix(field, "--") && strings.ContainsAny(field[1:], "nqt") {
				return fmt.Sprintf("the make flag %s is a dry run, a question, or a touch, and runs no check", field)
			}
		}
	}
	return ""
}

// unacceptedVerificationCommand explains why a command whose first words are
// not an accepted check is rejected, with a pointer to the right family when
// the first word names one. It never echoes an env-style word, which can
// carry a secret.
func unacceptedVerificationCommand(fields []string) string {
	head := fields[0]
	if name, _, hasValue := strings.Cut(head, "="); hasValue {
		return fmt.Sprintf("%s=... is not accepted here; only GOWORK=off and CGO_ENABLED=0 or 1 are allowed, first or after env, for example GOWORK=off nice -n 10 go test ./...; GOOS=js or GOOS=wasip1 must be paired with GOARCH=wasm for go commands", name)
	}
	switch head {
	case "make":
		return "make needs one of the targets test, check, build, vet, or lint"
	case "go":
		return "go needs one of build, vet, or test"
	case "npm":
		return "npm needs one of test, run test, run build, run lint, run check, or run typecheck"
	case "node":
		return "node needs --test; running scripts or inline code is not an accepted check"
	case "npx":
		return "npx may be used only as npx --no-install tsc --noEmit"
	case "cargo":
		return "cargo needs one of build, test, check, or clippy"
	case "python", "python3":
		return "use pytest or python -m pytest for Python tests; python -c, python -m unittest, and scripts are not accepted checks"
	}
	if !plainVerificationWord(head) {
		return "the command does not start with an accepted check"
	}
	return fmt.Sprintf("%s is not an accepted check; ad hoc commands such as test, grep, diff, and git do not count as verification, so run them with run_shell if you need them", head)
}

// plainVerificationWord reports whether word holds only bytes that are safe to
// echo back in an error message.
func plainVerificationWord(word string) bool {
	if word == "" || len(word) > 40 {
		return false
	}
	for i := 0; i < len(word); i++ {
		if !isVerificationCommandByte(word[i]) || word[i] == '=' {
			return false
		}
	}
	return true
}

// ValidateVerificationWrapper reports whether wrapper is an accepted
// verification wrapper: empty, local-heavy, or a LOCAL_HEAVY_CLASS
// assignment immediately followed by local-heavy with a single space.
func ValidateVerificationWrapper(wrapper string) error {
	trimmed := strings.TrimSpace(wrapper)
	if trimmed == "" || trimmed == "local-heavy" {
		return nil
	}
	parts := strings.Fields(trimmed)
	if len(parts) == 2 && isLocalHeavyClassAssignment(parts[0]) && parts[1] == "local-heavy" && trimmed == parts[0]+" "+parts[1] {
		return nil
	}
	return fmt.Errorf("unsupported verification wrapper %q (use local-heavy or 'LOCAL_HEAVY_CLASS=<name> local-heavy')", wrapper)
}

// isCoordinatorRelativeScript reports whether p names a script inside the
// workspace under a conventional script directory.
func isCoordinatorRelativeScript(p string) bool {
	return !strings.HasPrefix(p, "-") && isWorkspaceRelativeArg(p) &&
		(strings.HasPrefix(p, "./") || strings.HasPrefix(p, "scripts/") || strings.HasPrefix(p, "bin/") || strings.HasPrefix(p, "tools/")) &&
		p != "./" && p != "scripts/" && p != "bin/" && p != "tools/"
}

// CoordinatorVerificationCommandRejection returns "" when command is an
// accepted verification command or a coordinator-declared workspace script
// command (a relative script, sh/bash running one, or a docker build/compose
// command without --privileged). Otherwise it explains the rejection.
func CoordinatorVerificationCommandRejection(command string) string {
	if VerificationCommandRejection(command) == "" {
		return ""
	}
	fields, hasQuote, errReason := tokenizeVerificationCommand(command)
	if errReason != "" {
		return errReason
	}
	stripped := stripVerificationWrappers(fields)
	if len(stripped) == 0 {
		return "the command is empty"
	}
	wrapperSlice := fields[:len(fields)-len(stripped)]
	for _, field := range wrapperSlice {
		if isLocalHeavyClassAssignment(field) && !hasLocalHeavyWrapper(wrapperSlice) {
			return "LOCAL_HEAVY_CLASS may be used only with local-heavy"
		}
	}
	if verificationNoOpCommands[stripped[0]] {
		return fmt.Sprintf("%s proves nothing, so it is not a check", stripped[0])
	}
	if len(wrapperSlice) < len(hasQuote) && hasQuote[len(wrapperSlice)] {
		return "single quotes are allowed only after the command name"
	}
	for _, field := range stripped {
		name, value, hasValue := strings.Cut(strings.ToLower(field), "=")
		if !strings.HasPrefix(field, "-") {
			if !isWorkspaceRelativeArg(field) {
				return fmt.Sprintf("the path %s is absolute or leaves the workspace; use a path inside it", field)
			}
			continue
		}
		if strings.Contains(name, "/") || (hasValue && !isWorkspaceRelativeArg(value)) {
			return fmt.Sprintf("the flag %s carries a path outside the workspace", field)
		}
	}
	if isCoordinatorRelativeScript(stripped[0]) {
		return ""
	}
	if (stripped[0] == "sh" || stripped[0] == "bash") && len(stripped) >= 2 && isCoordinatorRelativeScript(stripped[1]) && !slices.Contains(stripped, "-c") && !slices.Contains(stripped, "-lc") {
		return ""
	}
	if stripped[0] == "docker" && len(stripped) >= 2 && (stripped[1] == "build" || stripped[1] == "compose") && !hasPrivilegedFlag(stripped) {
		return ""
	}
	if reason, handled := coordinatorEusociaVerificationDecision(stripped); handled {
		return reason
	}
	return VerificationCommandRejection(command)
}

func coordinatorEusociaVerificationDecision(stripped []string) (string, bool) {
	if len(stripped) < 2 || stripped[0] != "buckley" || stripped[1] != "eusocia" {
		return "", false
	}
	if len(stripped) < 3 {
		return "buckley eusocia verification requires check, explain, or fmt --check", true
	}
	switch stripped[2] {
	case "check", "explain":
		return "", true
	case "fmt":
		hasCheck := false
		for _, arg := range stripped[3:] {
			lower := strings.ToLower(arg)
			if lower == "-w" || lower == "--write" || strings.HasPrefix(lower, "-w=") || strings.HasPrefix(lower, "--write=") {
				return "buckley eusocia fmt verification must not pass -w or --write; use --check", true
			}
			if lower == "--check" {
				hasCheck = true
			}
		}
		if !hasCheck {
			return "buckley eusocia fmt verification requires --check", true
		}
		return "", true
	default:
		return fmt.Sprintf("buckley eusocia %s is not a read-only verification subcommand (use check, explain, or fmt --check)", stripped[2]), true
	}
}
