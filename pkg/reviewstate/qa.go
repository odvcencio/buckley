package reviewstate

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	DefaultBotHandle = "buckbot"

	CommandQuestion = "question"
	CommandReview   = "review"
	CommandReReview = "re-review"
	CommandExplain  = "explain"
	CommandStatus   = "status"
	CommandDismiss  = "dismiss"
	CommandConfirm  = "confirm"

	replyMarkerPrefix = "<!-- buckbot:qa:"
	replyMarkerSuffix = " -->"
)

// MentionCommand represents a parsed `@buckbot <question>` mention or
// `/buckbot review|re-review|explain|status|dismiss|confirm` command from a PR comment.
type MentionCommand struct {
	Command  string
	Argument string
	Raw      string
}

// ThreadComment represents a single comment in a PR discussion thread.
type ThreadComment struct {
	Author    string
	Body      string
	CreatedAt time.Time
}

// ThreadQARequest supplies grounded review context for answering a PR thread question.
type ThreadQARequest struct {
	Review          *ReviewRecord
	Findings        []Finding
	EvidenceExcerpt string
	ThreadHistory   []ThreadComment
	Question        string
	Command         string
	BotHandle       string
}

// ParseMentionCommand parses `@buckbot <question>` or `/buckbot review|re-review|explain|status|dismiss|confirm`
// case-insensitively while ignoring fenced code blocks and inline code spans. A first-line
// `@buckbot dismiss <id>...` or `@buckbot confirm <id>...` mention is parsed as a triage command.
func ParseMentionCommand(commentBody, botHandle string) (*MentionCommand, bool) {
	handle := normalizeBotHandle(botHandle)
	cleaned := stripMarkdownCode(commentBody)
	if strings.TrimSpace(cleaned) == "" {
		return nil, false
	}

	slashToken := "/" + handle
	mentionToken := "@" + handle

	lines := strings.Split(cleaned, "\n")
	for i, line := range lines {
		// Check slash command first on this line.
		if idx := findTokenBoundary(line, slashToken, true); idx >= 0 {
			after := strings.TrimSpace(line[idx+len(slashToken):])
			if cmd, ok := parseSlashSubcommand(after, line[idx:]); ok {
				return cmd, true
			}
		}

		// Check @mention on this line.
		if idx := findTokenBoundary(line, mentionToken, false); idx >= 0 {
			restFirstLine := strings.TrimSpace(line[idx+len(mentionToken):])
			restFirstLine = strings.TrimLeft(restFirstLine, ":,")
			restFirstLine = strings.TrimSpace(restFirstLine)

			if command, argument, ok := parseMentionTriageCommand(restFirstLine); ok {
				return &MentionCommand{
					Command:  command,
					Argument: argument,
					Raw:      strings.TrimSpace(line[idx:]),
				}, true
			}

			var parts []string
			if restFirstLine != "" {
				parts = append(parts, restFirstLine)
			}
			for j := i + 1; j < len(lines); j++ {
				if trimmed := strings.TrimSpace(lines[j]); trimmed != "" {
					parts = append(parts, trimmed)
				}
			}
			question := strings.TrimSpace(strings.Join(parts, "\n"))
			if question == "" {
				continue
			}
			return &MentionCommand{
				Command:  CommandQuestion,
				Argument: question,
				Raw:      strings.TrimSpace(line[idx:]),
			}, true
		}
	}

	return nil, false
}

// ParseTriageArgument splits a dismiss/confirm argument into its finding ID and
// optional reason text on the first whitespace boundary.
func ParseTriageArgument(arg string) (findingID, reason string) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "", ""
	}
	idx := strings.IndexFunc(arg, unicode.IsSpace)
	if idx < 0 {
		return arg, ""
	}
	return arg[:idx], strings.TrimSpace(arg[idx:])
}

// parseMentionTriageCommand reports whether restFirstLine starts with a
// dismiss/confirm verb followed by whitespace and a non-empty remainder.
func parseMentionTriageCommand(restFirstLine string) (string, string, bool) {
	fields := strings.Fields(restFirstLine)
	if len(fields) < 2 {
		return "", "", false
	}
	remainder := strings.TrimSpace(restFirstLine[len(fields[0]):])
	if remainder == "" {
		return "", "", false
	}
	switch strings.ToLower(fields[0]) {
	case CommandDismiss:
		return CommandDismiss, remainder, true
	case CommandConfirm:
		return CommandConfirm, remainder, true
	default:
		return "", "", false
	}
}

// BuildThreadQAPrompt builds a grounded prompt anchored strictly in the stored
// ReviewRecord, structured findings, verification evidence excerpt, and thread
// history. It explicitly forbids unverified PASS claims and fabricating file contents.
func BuildThreadQAPrompt(req ThreadQARequest) string {
	handle := normalizeBotHandle(req.BotHandle)
	var sb strings.Builder

	fmt.Fprintf(&sb, "## @%s PR Thread Q&A\n\n", handle)
	sb.WriteString("### Grounding Rules (Mandatory)\n")
	sb.WriteString("1. Ground your answer strictly in the stored review record, structured findings, verification status/evidence excerpt, and thread history below.\n")
	sb.WriteString("2. NEVER claim PASS or state that builds, tests, or CI checks passed unless explicitly confirmed by the stored verification_status and evidence excerpt below.\n")
	sb.WriteString("3. NEVER fabricate, guess, or reconstruct file contents, line numbers, code snippets, or command outputs that are not present in the provided context. If the answer requires unseen files or unrecorded runs, state clearly that the stored review context does not contain that information.\n")
	sb.WriteString("4. Reference exact finding IDs, file paths, and commit SHAs when discussing findings.\n\n")

	sb.WriteString("### Stored Review Record\n")
	if req.Review == nil {
		sb.WriteString("- (none available — do not fabricate review outcomes or verification states)\n\n")
	} else {
		r := req.Review
		fmt.Fprintf(&sb, "- Review ID: `%s`\n", r.ID)
		fmt.Fprintf(&sb, "- Repository: `%s` (PR #%d)\n", r.Repository, r.PRNumber)
		fmt.Fprintf(&sb, "- Head SHA: `%s`", r.HeadSHA)
		if r.Incremental && strings.TrimSpace(r.PreviousHeadSHA) != "" {
			fmt.Fprintf(&sb, " (incremental from `%s`)", r.PreviousHeadSHA)
		}
		sb.WriteString("\n")
		fmt.Fprintf(&sb, "- Verdict: `%s` (confidence: %.2f, depth: `%s`, model: `%s`)\n",
			fallbackText(r.Verdict, "UNKNOWN"),
			r.ConfidenceScore,
			fallbackText(r.Depth, "unspecified"),
			fallbackText(r.Model, "unspecified"),
		)
		fmt.Fprintf(&sb, "- Verification Status: `%s`\n", fallbackText(r.VerificationStatus, "UNKNOWN"))
		if strings.TrimSpace(r.EvidenceDigest) != "" {
			fmt.Fprintf(&sb, "- Evidence Digest: `%s`\n", r.EvidenceDigest)
		}
		if summary := strings.TrimSpace(r.Summary); summary != "" {
			fmt.Fprintf(&sb, "- Summary: %s\n", summary)
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### Stored Findings\n")
	if len(req.Findings) == 0 {
		sb.WriteString("- (none)\n\n")
	} else {
		for _, f := range req.Findings {
			loc := formatFindingLocation(f.Path, f.Line)
			fmt.Fprintf(&sb, "- `%s` [%s | %s | %s] %s — %s",
				f.ID,
				fallbackText(f.Status, FindingStatusOpen),
				fallbackText(f.Severity, "unknown"),
				fallbackText(f.Category, "general"),
				loc,
				f.Title,
			)
			if strings.TrimSpace(f.ResolvedInSHA) != "" {
				fmt.Fprintf(&sb, " (resolved in `%s`)", shortSHA(f.ResolvedInSHA))
			}
			if body := strings.TrimSpace(f.Body); body != "" {
				fmt.Fprintf(&sb, "\n  Body: %s", body)
			}
			sb.WriteString("\n")
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### Verification Evidence Excerpt\n")
	if excerpt := strings.TrimSpace(req.EvidenceExcerpt); excerpt == "" {
		sb.WriteString("(none provided)\n\n")
	} else {
		sb.WriteString(excerpt)
		sb.WriteString("\n\n")
	}

	if len(req.ThreadHistory) > 0 {
		sb.WriteString("### Thread History\n")
		for _, c := range req.ThreadHistory {
			author := fallbackText(c.Author, "unknown")
			body := strings.TrimSpace(c.Body)
			if body == "" {
				continue
			}
			fmt.Fprintf(&sb, "- **%s**: %s\n", author, body)
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### Question\n")
	if cmd := strings.TrimSpace(req.Command); cmd != "" {
		fmt.Fprintf(&sb, "Command: `%s`\n", cmd)
	}
	fmt.Fprintf(&sb, "%s\n", strings.TrimSpace(req.Question))

	return strings.TrimSpace(sb.String())
}

// FormatThreadReply prepends an idempotent HTML marker to a threaded Q&A reply.
func FormatThreadReply(markerKey, answer string) string {
	answer = strings.TrimSpace(answer)
	marker := buildReplyMarker(markerKey)
	if marker == "" {
		return answer
	}
	if answer == "" {
		return marker
	}
	return marker + "\n" + answer
}

// HasReplyMarker reports whether any comment already carries the idempotent marker for markerKey.
func HasReplyMarker(comments []string, markerKey string) bool {
	marker := buildReplyMarker(markerKey)
	if marker == "" {
		return false
	}
	for _, comment := range comments {
		if strings.Contains(comment, marker) {
			return true
		}
	}
	return false
}

func buildReplyMarker(markerKey string) string {
	key := sanitizeMarkerKey(markerKey)
	if key == "" {
		return ""
	}
	return replyMarkerPrefix + key + replyMarkerSuffix
}

func sanitizeMarkerKey(key string) string {
	key = strings.TrimSpace(key)
	key = strings.ReplaceAll(key, "-->", "")
	key = strings.ReplaceAll(key, "<!--", "")
	key = strings.ReplaceAll(key, "\r", "")
	key = strings.ReplaceAll(key, "\n", "")
	return strings.TrimSpace(key)
}

func normalizeBotHandle(handle string) string {
	handle = strings.TrimSpace(handle)
	handle = strings.TrimLeft(handle, "@/")
	handle = strings.ToLower(handle)
	if handle == "" {
		return DefaultBotHandle
	}
	return handle
}

func parseSlashSubcommand(after, raw string) (*MentionCommand, bool) {
	if after == "" {
		return nil, false
	}
	fields := strings.Fields(after)
	if len(fields) == 0 {
		return nil, false
	}
	verb := strings.ToLower(fields[0])
	rest := strings.TrimSpace(after[len(fields[0]):])

	switch verb {
	case CommandReview:
		return &MentionCommand{Command: CommandReview, Argument: rest, Raw: strings.TrimSpace(raw)}, true
	case CommandReReview, "rereview":
		return &MentionCommand{Command: CommandReReview, Argument: rest, Raw: strings.TrimSpace(raw)}, true
	case CommandExplain:
		return &MentionCommand{Command: CommandExplain, Argument: rest, Raw: strings.TrimSpace(raw)}, true
	case CommandStatus:
		return &MentionCommand{Command: CommandStatus, Argument: rest, Raw: strings.TrimSpace(raw)}, true
	case CommandDismiss:
		return &MentionCommand{Command: CommandDismiss, Argument: rest, Raw: strings.TrimSpace(raw)}, true
	case CommandConfirm:
		return &MentionCommand{Command: CommandConfirm, Argument: rest, Raw: strings.TrimSpace(raw)}, true
	default:
		return nil, false
	}
}

// findTokenBoundary locates token (case-insensitive) at a valid word boundary.
// For slash commands, the preceding character (if any) must be whitespace.
// For mentions, the preceding character must not be an identifier/email char.
func findTokenBoundary(line, lowerToken string, requireWhitespaceBefore bool) int {
	lowerLine := asciiToLower(line)
	offset := 0
	for {
		idx := strings.Index(lowerLine[offset:], lowerToken)
		if idx < 0 {
			return -1
		}
		pos := offset + idx
		end := pos + len(lowerToken)

		validBefore := true
		if pos > 0 {
			prev, _ := utf8.DecodeLastRuneInString(line[:pos])
			if requireWhitespaceBefore {
				validBefore = unicode.IsSpace(prev)
			} else {
				validBefore = !isHandleIdentChar(prev) && prev != '.' && prev != '@' && prev != '/'
			}
		}

		validAfter := true
		if end < len(line) {
			next, _ := utf8.DecodeRuneInString(line[end:])
			validAfter = unicode.IsSpace(next) || next == ':' || next == ',' || next == '?' || next == '!'
		}

		if validBefore && validAfter {
			return pos
		}
		offset = pos + 1
		if offset >= len(lowerLine) {
			return -1
		}
	}
}

func asciiToLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func isHandleIdentChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

// stripMarkdownCode removes fenced code blocks (``` or ~~~) and inline code spans (`...`)
// while preserving line structure for command parsing.
func stripMarkdownCode(input string) string {
	lines := strings.Split(strings.ReplaceAll(input, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))

	inFence := false
	var fenceChar byte
	fenceLen := 0

	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if !inFence {
			if ch, n := detectFence(trimmed); n >= 3 {
				inFence = true
				fenceChar = ch
				fenceLen = n
				continue
			}
			out = append(out, stripInlineCode(line))
		} else {
			if isClosingFence(trimmed, fenceChar, fenceLen) {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
		}
	}
	return strings.Join(out, "\n")
}

func detectFence(trimmed string) (byte, int) {
	if len(trimmed) < 3 {
		return 0, 0
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	// Backtick info strings cannot contain backticks per CommonMark.
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return 0, 0
	}
	return ch, n
}

func isClosingFence(trimmed string, fenceChar byte, fenceLen int) bool {
	if len(trimmed) < fenceLen || trimmed[0] != fenceChar {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == fenceChar {
		n++
	}
	if n < fenceLen {
		return false
	}
	return strings.TrimSpace(trimmed[n:]) == ""
}

func stripInlineCode(line string) string {
	if !strings.ContainsRune(line, '`') {
		return line
	}
	var sb strings.Builder
	sb.Grow(len(line))

	i := 0
	for i < len(line) {
		if line[i] != '`' {
			sb.WriteByte(line[i])
			i++
			continue
		}
		tickCount := 0
		for i+tickCount < len(line) && line[i+tickCount] == '`' {
			tickCount++
		}
		// Find matching closing run of exact same length.
		closePos := findMatchingBackticks(line, i+tickCount, tickCount)
		if closePos < 0 {
			// Unmatched backticks: keep verbatim.
			sb.WriteString(line[i : i+tickCount])
			i += tickCount
			continue
		}
		sb.WriteByte(' ')
		i = closePos + tickCount
	}
	return sb.String()
}

func findMatchingBackticks(s string, start, tickCount int) int {
	for i := start; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(s) && s[i+n] == '`' {
			n++
		}
		if n == tickCount {
			return i
		}
		i += n
	}
	return -1
}
